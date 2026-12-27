package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"

	// part ends are shrunk atomically by work stealing
	"sync/atomic"
	"time"

	"github.com/anuraggr/adam/ui"
	"github.com/anuraggr/adam/util"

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
	stateInterval          time.Duration
	stallTimeout           time.Duration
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
		stateInterval:          500 * time.Millisecond,
		stallTimeout:           30 * time.Second,
	}
}

type workerControl struct {
	ctx    context.Context
	cancel context.CancelFunc
}

// program is nil in quiet mode, where there's nobody to send messages to
func sendMsg(program *tea.Program, msg tea.Msg) {
	if program != nil {
		program.Send(msg)
	}
}

func RunDownload(ctx context.Context, config DownloadConfig, state *DownloadState, model *ui.Model, program *tea.Program) error {
	statePath := util.GetStatePath(state.Filename)
	allocFilename := state.Filename + ".download"

	if err := prepareDownloadFile(allocFilename, state); err != nil {
		sendMsg(program, ui.ErrorMsg{Error: err})
		return err
	}

	var wg sync.WaitGroup
	var downloadErr error
	var errMu sync.Mutex
	// partsMu is the state's mutex, so saving a snapshot of the
	// state is synchronized with part updates as well
	partsMu := &state.mu

	workerCtx := make(map[int]*workerControl)
	var ctxMu sync.RWMutex

	// launchMu and stopping make sure no replacement workers are
	// added anymore once we start waiting for the current ones
	var launchMu sync.Mutex
	stopping := false

	done := make(chan struct{})

	var helperWg sync.WaitGroup

	// Speed and state routine
	helperWg.Add(1)
	go func() {
		defer helperWg.Done()
		stateInterval := config.stateInterval
		if stateInterval <= 0 {
			stateInterval = 500 * time.Millisecond
		}
		ticker := time.NewTicker(stateInterval)
		defer ticker.Stop()

		var lastBytes int64
		lastTime := time.Now()
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				SaveState(statePath, state)
				now := time.Now()
				currentBytes := model.TotalReceived()
				speed := float64(currentBytes-lastBytes) / now.Sub(lastTime).Seconds()
				if speed < 0 {
					speed = 0
				}
				lastBytes = currentBytes
				lastTime = now

				var timeRemaining int64
				if speed > 0 {
					timeRemaining = (state.TotalSize - currentBytes) / int64(speed)
				}
				if program == nil {
					percent := 0.0
					if state.TotalSize > 0 {
						percent = float64(currentBytes) / float64(state.TotalSize) * 100
					}
					fmt.Printf("\r%s %.1f%% (%s / %s)", state.Filename, percent, util.FormatBytes(currentBytes), util.FormatBytes(state.TotalSize))
				}
				sendMsg(program, ui.SpeedMsg{BytesPerSec: speed, TimeRemaining: time.Duration(timeRemaining) * time.Second})

				if currentBytes >= state.TotalSize {
					return
				}
			}
		}
	}()

	// worker performance routine
	helperWg.Add(1)
	go func() {
		defer helperWg.Done()
		ticker := time.NewTicker(config.speedCheckInterval)
		defer ticker.Stop()

		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				return
			case <-ticker.C:
				checkAndRestartSlowWorkers(ctx, state, workerCtx, &ctxMu, model, config, &wg, &downloadErr, &errMu, partsMu, &launchMu, &stopping, program)
			}
		}
	}()

	// init the workers
	for _, part := range state.Parts {
		partsMu.Lock()
		isComplete := part.IsComplete
		partsMu.Unlock()

		if isComplete {
			partEnd := atomic.LoadInt64(&part.End)
			model.RegisterWorker(part.ID, part.Start, partEnd, partEnd-part.Start+1)
			continue
		}

		// lastbyte is for speed tracking
		atomic.StoreInt64(&part.LastBytes, atomic.LoadInt64(&part.CurrentOffset))

		ctx, cancel := context.WithCancel(ctx)
		ctxMu.Lock()
		workerCtx[part.ID] = &workerControl{ctx: ctx, cancel: cancel}
		ctxMu.Unlock()

		wg.Add(1)
		go runWorker(ctx, state.URL, part, state, model, config, &wg, &downloadErr, &errMu, partsMu, workerCtx, &ctxMu, program)
	}

	launchMu.Lock()
	stopping = true
	launchMu.Unlock()

	wg.Wait()
	close(done)
	helperWg.Wait()
	// flush the downloaded data before saving offsets, so the
	// saved state never claims bytes that aren't on disk yet
	syncDownloadFile(allocFilename)
	SaveState(statePath, state)

	if downloadErr != nil {
		sendMsg(program, ui.ErrorMsg{Error: downloadErr})
		return downloadErr
	}

	// user quit while downloading, don't finish incomplete downloads
	if ctx.Err() != nil {
		return ctx.Err()
	}

	// rename the download file to its final name
	err := finishDownloadFile(allocFilename, state)
	if err != nil {
		sendMsg(program, ui.ErrorMsg{Error: fmt.Errorf("failed to finish download: %v", err)})
		return err
	}

	if err := util.CompleteSession(state.Filename); err != nil {
		sendMsg(program, ui.ErrorMsg{Error: fmt.Errorf("failed to save session: %v", err)})
		return err
	}

	sendMsg(program, ui.DoneMsg{})
	return nil
}

// make sure the download file exists with the full file size, workers
// write into their range of it directly so there's nothing to merge later
func prepareDownloadFile(filename string, state *DownloadState) error {
	info, err := os.Stat(filename)
	if err == nil && info.Size() == state.TotalSize {
		return nil
	}

	// file is missing or has the wrong size, saved offsets can't be
	// trusted anymore (this also resets legacy part-file sessions)
	state.mu.Lock()
	for _, part := range state.Parts {
		atomic.StoreInt64(&part.CurrentOffset, 0)
		part.IsComplete = false
	}
	state.mu.Unlock()

	util.CleanupTempFiles(state.Filename)

	file, err := os.OpenFile(filename, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	if err := file.Truncate(state.TotalSize); err != nil {
		file.Close()
		return err
	}
	return file.Close()
}

func syncDownloadFile(filename string) {
	file, err := os.OpenFile(filename, os.O_RDWR, 0644)
	if err != nil {
		return
	}
	file.Sync()
	file.Close()
}

// check that every part downloaded completely and rename the
// download file to its final name
func finishDownloadFile(filename string, state *DownloadState) error {
	state.mu.Lock()
	defer state.mu.Unlock()

	for _, part := range state.Parts {
		if !part.IsComplete {
			return fmt.Errorf("part %d is not complete", part.ID)
		}
		partSize := atomic.LoadInt64(&part.End) - part.Start + 1
		if currentOffset := atomic.LoadInt64(&part.CurrentOffset); currentOffset < partSize {
			return fmt.Errorf("part %d has downloaded %d of %d bytes", part.ID, currentOffset, partSize)
		}
	}

	info, err := os.Stat(filename)
	if err != nil {
		return err
	}
	if info.Size() != state.TotalSize {
		return fmt.Errorf("download file has size %d, expected %d", info.Size(), state.TotalSize)
	}

	return os.Rename(filename, state.Filename)
}

// keep the first error, unless it's a link expiry which takes priority
// because the user has to update the link to continue either way
func recordDownloadError(err error, downloadErr *error, errMu *sync.Mutex) {
	errMu.Lock()
	defer errMu.Unlock()
	if *downloadErr == nil || errors.Is(err, ErrLinkExpired) {
		*downloadErr = err
	}
}

func runWorker(ctx context.Context, url string, part *Part, state *DownloadState, model *ui.Model, config DownloadConfig, wg *sync.WaitGroup, downloadErr *error, errMu *sync.Mutex, partsMu *sync.Mutex, workerCtx map[int]*workerControl, ctxMu *sync.RWMutex, program *tea.Program) {
	defer wg.Done()

	err := tryDownload(ctx, url, part, state.Filename, model, config.maxRetries, config.stallTimeout)
	if err != nil {
		if errors.Is(err, ErrWorkerCancelled) {
			return
		}
		recordDownloadError(err, downloadErr, errMu)
		return
	}

	partsMu.Lock()
	part.IsComplete = true
	partsMu.Unlock()

	// work stealing loop: keep stealing until no work is available
	for {
		// check if there's a fatal error, no point stealing more
		errMu.Lock()
		hasErr := *downloadErr != nil
		errMu.Unlock()
		if hasErr {
			return
		}

		stolenPart := stealWork(state, partsMu, model, program, config)
		if stolenPart == nil {
			return // nothing left to steal
		}

		// register the stolen part with the UI
		model.RegisterWorker(stolenPart.ID, stolenPart.Start, atomic.LoadInt64(&stolenPart.End), atomic.LoadInt64(&stolenPart.CurrentOffset))

		// create a new context for this stolen work
		newCtx, newCancel := context.WithCancel(ctx)
		ctxMu.Lock()
		workerCtx[stolenPart.ID] = &workerControl{ctx: newCtx, cancel: newCancel}
		ctxMu.Unlock()

		err := tryDownload(newCtx, url, stolenPart, state.Filename, model, config.maxRetries, config.stallTimeout)
		if err != nil {
			if errors.Is(err, ErrWorkerCancelled) {
				return
			}
			recordDownloadError(err, downloadErr, errMu)
			return
		}

		partsMu.Lock()
		stolenPart.IsComplete = true
		partsMu.Unlock()
	}
}

// stealWork finds the worker with the most remaining bytes and steals the
// back half of its range. Returns nil if no worker has enough to steal.
func stealWork(state *DownloadState, partsMu *sync.Mutex, model *ui.Model, program *tea.Program, config DownloadConfig) *Part {
	partsMu.Lock()
	defer partsMu.Unlock()

	var victim *Part
	var maxRemaining int64

	for _, p := range state.Parts {
		if p.IsComplete {
			continue
		}
		remaining := atomic.LoadInt64(&p.End) - p.Start - atomic.LoadInt64(&p.CurrentOffset) + 1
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
	victimCurrentPos := victim.Start + atomic.LoadInt64(&victim.CurrentOffset)
	victimEnd := atomic.LoadInt64(&victim.End)
	midpoint := victimCurrentPos + (victimEnd-victimCurrentPos+1)/2

	newPart := &Part{
		ID:    len(state.Parts),
		Start: midpoint,
		End:   victimEnd,
	}

	sendMsg(program, ui.DebugMsg{Message: fmt.Sprintf(
		"Worker stole from part %d: new part %d [%s-%s]",
		victim.ID, newPart.ID,
		util.FormatBytes(newPart.Start), util.FormatBytes(newPart.End),
	)})

	// shrink the victim's range atomically so the worker sees it
	atomic.StoreInt64(&victim.End, midpoint-1)
	model.UpdateWorkerEnd(victim.ID, midpoint-1)

	state.Parts = append(state.Parts, newPart)
	return newPart
}

func checkAndRestartSlowWorkers(ctx context.Context, state *DownloadState, workerCtx map[int]*workerControl, ctxMu *sync.RWMutex, model *ui.Model, config DownloadConfig, wg *sync.WaitGroup, downloadErr *error, errMu *sync.Mutex, partsMu *sync.Mutex, launchMu *sync.Mutex, stopping *bool, program *tea.Program) {
	if ctx.Err() != nil {
		return
	}

	var speeds []float64
	var totalSpeed float64
	var activeWorkers []*Part

	// snapshot the parts so iterating doesn't race with work stealing
	partsMu.Lock()
	partsSnapshot := make([]*Part, len(state.Parts))
	copy(partsSnapshot, state.Parts)
	partsMu.Unlock()

	for _, part := range partsSnapshot {
		partsMu.Lock()
		isComplete := part.IsComplete
		partsMu.Unlock()
		if isComplete {
			continue
		}

		currentOffset := atomic.LoadInt64(&part.CurrentOffset)
		speed := float64(currentOffset-atomic.LoadInt64(&part.LastBytes)) / config.speedCheckInterval.Seconds()
		atomic.StoreInt64(&part.LastBytes, currentOffset)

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

	sendMsg(program, ui.DebugMsg{Message: fmt.Sprintf("Speed check: mean=%.1f KB/s, threshold=%.1f KB/s", meanSpeed/1024, threshold/1024)})

	for i, part := range activeWorkers {
		if speeds[i] < threshold && part.Restarts < config.maxWorkerRestarts {
			// hold launchMu while cancelling and adding the replacement
			// so we never add a worker after waiting has started
			launchMu.Lock()
			if *stopping {
				launchMu.Unlock()
				continue
			}

			// cancel and restart this worker
			ctxMu.RLock()
			ctrl := workerCtx[part.ID]
			ctxMu.RUnlock()

			if ctrl != nil {
				ctrl.cancel()
			}

			part.Restarts++

			// start new worker
			ctx, cancel := context.WithCancel(ctx)
			ctxMu.Lock()
			workerCtx[part.ID] = &workerControl{ctx: ctx, cancel: cancel}
			ctxMu.Unlock()

			wg.Add(1)
			launchMu.Unlock()

			sendMsg(program, ui.DebugMsg{Message: fmt.Sprintf("Restarting worker %d (%.1f KB/s < %.1f KB/s) [restart %d/%d]", part.ID, speeds[i]/1024, threshold/1024, part.Restarts, config.maxWorkerRestarts)})
			go runWorker(ctx, state.URL, part, state, model, config, wg, downloadErr, errMu, partsMu, workerCtx, ctxMu, program)
		}
	}
}
