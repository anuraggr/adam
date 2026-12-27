package main

import (
	"context"
	"errors"
	"fmt"
	"sync"

	//shrinking the victims size should be an atomic operation
	"sync/atomic"
	"time"

	"adam/ui"
	"adam/util"

	tea "github.com/charmbracelet/bubbletea"
)

type DownloadConfig struct {
	numWorkers             int
	maxRetries             int
	speedCheckInterval     time.Duration
	minMeanSpeedForRestart float64
	slowWorkerThreshold    float64
	maxWorkerRestarts      int
	minStealSize           int64
}

func DefaultConfig() DownloadConfig {
	return DownloadConfig{
		numWorkers:             8,
		maxRetries:             3,
		speedCheckInterval:     3 * time.Second,
		minMeanSpeedForRestart: 100 * 1024,
		slowWorkerThreshold:    0.3,
		maxWorkerRestarts:      5,
		minStealSize:           5 * 1024 * 1024,
	}
}

type workerControl struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func RunDownload(config DownloadConfig, state *DownloadState, model *ui.Model, program *tea.Program) error {
	statePath := util.GetStatePath(state.Filename)

	var wg sync.WaitGroup
	var downloadErr error
	var errMu sync.Mutex
	var partsMu sync.Mutex

	workerCtx := make(map[int]*workerControl)
	var ctxMu sync.RWMutex

	done := make(chan struct{})

	// Speed and state routine
	go func() {
		ticker := time.NewTicker(500 * time.Millisecond)
		defer ticker.Stop()

		var lastBytes int64
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				SaveState(statePath, state)
				currentBytes := model.TotalReceived()
				speed := float64(currentBytes-lastBytes) * 2 // bytes per second (500ms * 2)
				lastBytes = currentBytes

				var timeRemaining int64
				if speed > 0 {
					timeRemaining = (state.TotalSize - currentBytes) / int64(speed)
				}
				program.Send(ui.SpeedMsg{BytesPerSec: speed, TimeRemaining: time.Duration(timeRemaining) * time.Second})

				if currentBytes >= state.TotalSize {
					return
				}
			}
		}
	}()

	// worker performance routine
	go func() {
		ticker := time.NewTicker(config.speedCheckInterval)
		defer ticker.Stop()

		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				checkAndRestartSlowWorkers(state, workerCtx, &ctxMu, model, config, &wg, &downloadErr, &errMu, &partsMu, program)
			}
		}
	}()

	// init the workers
	for _, part := range state.Parts {
		if part.IsComplete {
			model.RegisterWorker(part.ID, part.Start, part.End)
			model.UpdateWorkerProgress(part.ID, part.End-part.Start+1)
			continue
		}

		// lastbyte is for speed tracking
		part.LastBytes = part.CurrentOffset

		ctx, cancel := context.WithCancel(context.Background())
		ctxMu.Lock()
		workerCtx[part.ID] = &workerControl{ctx: ctx, cancel: cancel}
		ctxMu.Unlock()

		wg.Add(1)
		go runWorker(ctx, state.URL, part, state, model, config, &wg, &downloadErr, &errMu, &partsMu, workerCtx, &ctxMu, program)
	}

	wg.Wait()
	close(done)
	SaveState(statePath, state)

	if downloadErr != nil {
		program.Send(ui.ErrorMsg{Error: downloadErr})
		return downloadErr
	}

	// merge all parts sorted by byte range
	err := mergeParts(state.Filename, state.Parts, state.TotalSize)
	if err != nil {
		program.Send(ui.ErrorMsg{Error: fmt.Errorf("merge failed: %v", err)})
		return err
	}

	util.CompleteSession(state.Filename, len(state.Parts))

	program.Send(ui.DoneMsg{})
	return nil
}

func runWorker(ctx context.Context, url string, part *Part, state *DownloadState, model *ui.Model, config DownloadConfig, wg *sync.WaitGroup, downloadErr *error, errMu *sync.Mutex, partsMu *sync.Mutex, workerCtx map[int]*workerControl, ctxMu *sync.RWMutex, program *tea.Program) {
	defer wg.Done()

	err := tryDownload(ctx, url, part, state.Filename, model, config.maxRetries)
	if err != nil {
		if errors.Is(err, ErrWorkerCancelled) {
			return
		}
		errMu.Lock()
		if *downloadErr == nil {
			*downloadErr = err
		}
		if errors.Is(err, ErrLinkExpired) {
			*downloadErr = err
		}
		errMu.Unlock()
		return
	}

	part.IsComplete = true

	// work stealing loop: keep stealing until no work is available
	for {
		// check if there's a fatal error, no point stealing more
		errMu.Lock()
		hasErr := *downloadErr != nil
		errMu.Unlock()
		if hasErr {
			return
		}

		stolenPart := stealWork(state, partsMu, program, config)
		if stolenPart == nil {
			return // nothing left to steal
		}

		// register the stolen part with the UI
		model.RegisterWorker(stolenPart.ID, stolenPart.Start, stolenPart.End)

		// create a new context for this stolen work
		newCtx, newCancel := context.WithCancel(context.Background())
		ctxMu.Lock()
		workerCtx[stolenPart.ID] = &workerControl{ctx: newCtx, cancel: newCancel}
		ctxMu.Unlock()

		err := tryDownload(newCtx, url, stolenPart, state.Filename, model, config.maxRetries)
		if err != nil {
			if errors.Is(err, ErrWorkerCancelled) {
				return
			}
			errMu.Lock()
			if *downloadErr == nil {
				*downloadErr = err
			}
			if errors.Is(err, ErrLinkExpired) {
				*downloadErr = err
			}
			errMu.Unlock()
			return
		}

		stolenPart.IsComplete = true
	}
}

// stealWork finds the worker with the most remaining bytes and steals the
// back half of its range. Returns nil if no worker has enough to steal.
func stealWork(state *DownloadState, partsMu *sync.Mutex, program *tea.Program, config DownloadConfig) *Part {
	partsMu.Lock()
	defer partsMu.Unlock()

	var victim *Part
	var maxRemaining int64

	for _, p := range state.Parts {
		if p.IsComplete {
			continue
		}
		remaining := atomic.LoadInt64(&p.End) - p.Start - p.CurrentOffset + 1
		if remaining > maxRemaining {
			maxRemaining = remaining
			victim = p
		}
	}

	// need at least 2*minStealSize
	if victim == nil || maxRemaining < 2*config.minStealSize {
		return nil
	}

	// the victim has downloaded bytes [start.. start+currentoffset-1]
	// it still needs to download [start+currentoffset..end]
	// we steal the back half: [midpoint .. oldEnd]
	victimCurrentPos := victim.Start + victim.CurrentOffset
	victimEnd := atomic.LoadInt64(&victim.End)
	midpoint := victimCurrentPos + (victimEnd-victimCurrentPos+1)/2

	newPart := &Part{
		ID:    len(state.Parts),
		Start: midpoint,
		End:   victimEnd,
	}

	program.Send(ui.DebugMsg{Message: fmt.Sprintf(
		"Worker stole from part %d: new part %d [%s-%s]",
		victim.ID, newPart.ID,
		formatBytesShort(newPart.Start), formatBytesShort(newPart.End),
	)})

	// shrink the victim's range atomically so the worker sees it
	atomic.StoreInt64(&victim.End, midpoint-1)

	state.Parts = append(state.Parts, newPart)
	return newPart
}

func formatBytesShort(b int64) string {
	const mb = 1024 * 1024
	return fmt.Sprintf("%.1fMB", float64(b)/float64(mb))
}

func checkAndRestartSlowWorkers(state *DownloadState, workerCtx map[int]*workerControl, ctxMu *sync.RWMutex, model *ui.Model, config DownloadConfig, wg *sync.WaitGroup, downloadErr *error, errMu *sync.Mutex, partsMu *sync.Mutex, program *tea.Program) {
	var speeds []float64
	var totalSpeed float64
	var activeWorkers []*Part

	for _, part := range state.Parts {
		if part.IsComplete {
			continue
		}

		speed := float64(part.CurrentOffset-part.LastBytes) / config.speedCheckInterval.Seconds()
		part.LastBytes = part.CurrentOffset

		if speed >= 0 {
			speeds = append(speeds, speed)
			totalSpeed += speed
			activeWorkers = append(activeWorkers, part)
		}
	}

	if len(activeWorkers) == 0 {
		return
	}

	meanSpeed := totalSpeed / float64(len(activeWorkers))

	// we only restart if mean speed is above threshold
	if meanSpeed < config.minMeanSpeedForRestart {
		return
	}

	threshold := meanSpeed * config.slowWorkerThreshold

	program.Send(ui.DebugMsg{Message: fmt.Sprintf("Speed check: mean=%.1f KB/s, threshold=%.1f KB/s", meanSpeed/1024, threshold/1024)})

	for i, part := range activeWorkers {
		if speeds[i] < threshold && part.Restarts < config.maxWorkerRestarts {
			// cancel and restart this worker
			ctxMu.RLock()
			ctrl := workerCtx[part.ID]
			ctxMu.RUnlock()

			if ctrl != nil {
				ctrl.cancel()
			}

			part.Restarts++

			program.Send(ui.DebugMsg{Message: fmt.Sprintf("Restarting worker %d (%.1f KB/s < %.1f KB/s) [restart %d/%d]", part.ID, speeds[i]/1024, threshold/1024, part.Restarts, config.maxWorkerRestarts)})

			// start new worker
			ctx, cancel := context.WithCancel(context.Background())
			ctxMu.Lock()
			workerCtx[part.ID] = &workerControl{ctx: ctx, cancel: cancel}
			ctxMu.Unlock()

			wg.Add(1)
			go runWorker(ctx, state.URL, part, state, model, config, wg, downloadErr, errMu, partsMu, workerCtx, ctxMu, program)
		}
	}
}
