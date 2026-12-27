package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/anuraggr/adam/ui"
)

var ErrLinkExpired = errors.New("link expired")
var ErrWorkerCancelled = errors.New("worker cancelled")

// shared client with a timeout for slow servers answering headers,
// a stalled connection still gets cancelled by the worker context
var downloadClient = func() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{Transport: transport}
}()

func tryDownload(ctx context.Context, url string, part *Part, baseFilename string, model *ui.Model, maxRetries int, stallTimeout time.Duration) error {
	filename := baseFilename + ".download"

	model.RegisterWorker(part.ID, part.Start, atomic.LoadInt64(&part.End), atomic.LoadInt64(&part.CurrentOffset))

	var lastErr error
	for attempt := 1; attempt <= maxRetries; attempt++ {
		err := downloadChunk(ctx, url, part, filename, model, stallTimeout)
		if err == nil {
			return nil
		}
		lastErr = err

		// don't retry if link expired or context cancelled
		if errors.Is(err, ErrLinkExpired) || errors.Is(err, ErrWorkerCancelled) {
			return err
		}

		if attempt < maxRetries {
			backoff := time.Duration(1<<uint(attempt-1)) * time.Second
			select {
			case <-ctx.Done():
				return ErrWorkerCancelled
			case <-time.After(backoff):
			}
		}
	}

	if lastErr == nil {
		return fmt.Errorf("worker %d failed after %d retries", part.ID, maxRetries)
	}
	return fmt.Errorf("worker %d failed after %d retries: %w", part.ID, maxRetries, lastErr)
}

func downloadChunk(ctx context.Context, url string, part *Part, filename string, model *ui.Model, stallTimeout time.Duration) error {
	// we resume from current offset if we have progress, workers
	// write at their offset in the allocated download file
	startByte := part.Start + atomic.LoadInt64(&part.CurrentOffset)
	if atomic.LoadInt64(&part.CurrentOffset) >= atomic.LoadInt64(&part.End)-part.Start+1 {
		return nil
	}

	reqCtx, cancelReq := context.WithCancel(ctx)
	defer cancelReq()
	req, err := http.NewRequestWithContext(reqCtx, "GET", url, nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	requestedEnd := atomic.LoadInt64(&part.End)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", startByte, requestedEnd))
	req.Header.Set("User-Agent", "Adam/1.0")

	resp, err := downloadClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ErrWorkerCancelled
		}
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("%w: server refused the download (403), update the download link with 'adam update' if it expired", ErrLinkExpired)
	}

	if resp.StatusCode == http.StatusTooManyRequests {
		if retryAfter := resp.Header.Get("Retry-After"); retryAfter != "" {
			return fmt.Errorf("server returned unexpected status: %s (retry after %s)", resp.Status, retryAfter)
		}
		return fmt.Errorf("server returned unexpected status: %s", resp.Status)
	}

	// we asked for a specific byte range, so the server has to answer with
	// exactly that range. a server that ignores range requests answers 200
	// with the whole file, which is only usable for a part starting at 0:
	// writes are clamped to the part boundary anyway
	if resp.StatusCode == http.StatusOK {
		if part.Start != 0 {
			return fmt.Errorf("server returned unexpected status: %s", resp.Status)
		}
		// the body starts at byte 0, so a resumed part has to restart
		atomic.StoreInt64(&part.CurrentOffset, 0)
		startByte = 0
	} else if resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("server returned unexpected status: %s", resp.Status)
	} else {
		if contentRange := resp.Header.Get("Content-Range"); contentRange != "" {
			// expected format: bytes start-end/total
			rangeParts := strings.Split(strings.TrimPrefix(contentRange, "bytes "), "/")
			bounds := strings.Split(rangeParts[0], "-")
			if len(rangeParts) != 2 || len(bounds) != 2 {
				return fmt.Errorf("server returned unexpected content range: %s", contentRange)
			}
			rangeStart, err := strconv.ParseInt(bounds[0], 10, 64)
			if err != nil {
				return fmt.Errorf("server returned unexpected content range: %s", contentRange)
			}
			rangeEnd, err := strconv.ParseInt(bounds[1], 10, 64)
			if err != nil {
				return fmt.Errorf("server returned unexpected content range: %s", contentRange)
			}
			if rangeStart != startByte || rangeEnd != requestedEnd {
				return fmt.Errorf("server returned unexpected content range: %s", contentRange)
			}
		}

		if expectedLength := requestedEnd - startByte + 1; resp.ContentLength >= 0 && resp.ContentLength != expectedLength {
			return fmt.Errorf("server returned unexpected content length: %d (expected %d)", resp.ContentLength, expectedLength)
		}
	}

	file, err := os.OpenFile(filename, os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer file.Close()

	// read in a goroutine so we can give up when the server stalls
	// mid-body instead of blocking on Read forever
	type chunkResult struct {
		data []byte
		err  error
	}
	chunks := make(chan chunkResult, 1)
	go func() {
		for {
			// 128kb buffers to decrease the number of syscalls
			buf := make([]byte, 128*1024)
			n, readErr := resp.Body.Read(buf)
			chunks <- chunkResult{data: buf[:n], err: readErr}
			if readErr != nil {
				return
			}
		}
	}()

readLoop:
	for {
		// check if our range was shrunk by work stealing
		partSize := atomic.LoadInt64(&part.End) - part.Start + 1
		if atomic.LoadInt64(&part.CurrentOffset) >= partSize {
			break
		}

		// we have to check if paused before each read
		if !model.WaitIfPaused(ctx) {
			return ErrWorkerCancelled
		}

		var stallCh <-chan time.Time
		if stallTimeout > 0 {
			stallCh = time.After(stallTimeout)
		}

		select {
		case <-ctx.Done():
			return ErrWorkerCancelled
		case <-stallCh:
			return fmt.Errorf("download stalled: no data received for %s (worker %d)", stallTimeout, part.ID)
		case result := <-chunks:
			if len(result.data) > 0 {
				writeN := int64(len(result.data))
				// clamp write to part boundary (may have shrunk due to work stealing)
				remaining := atomic.LoadInt64(&part.End) - part.Start + 1 - atomic.LoadInt64(&part.CurrentOffset)
				if writeN > remaining {
					writeN = remaining
				}
				if writeN > 0 {
					// claim the range before writing it so work stealing,
					// which reads the offset, never sees a half-written chunk
					currentOffset := atomic.AddInt64(&part.CurrentOffset, writeN)
					writeOffset := part.Start + (currentOffset - writeN)
					if _, writeErr := file.WriteAt(result.data[:writeN], writeOffset); writeErr != nil {
						atomic.AddInt64(&part.CurrentOffset, -writeN)
						return writeErr
					}
					model.UpdateWorkerProgress(part.ID, currentOffset)
				}

				// check again after write
				if atomic.LoadInt64(&part.CurrentOffset) >= atomic.LoadInt64(&part.End)-part.Start+1 {
					break readLoop
				}
			}

			if result.err == io.EOF {
				// only complete if we actually received the whole part,
				// a short body means the connection closed early
				partSize := atomic.LoadInt64(&part.End) - part.Start + 1
				currentOffset := atomic.LoadInt64(&part.CurrentOffset)
				if currentOffset < partSize {
					return fmt.Errorf("connection closed early after %d/%d bytes for worker %d", currentOffset, partSize, part.ID)
				}
				break readLoop
			}
			if result.err != nil {
				if ctx.Err() != nil {
					return ErrWorkerCancelled
				}
				return result.err
			}
		}
	}

	return nil
}
