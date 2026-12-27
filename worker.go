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

	"adam/ui"
)

var ErrLinkExpired = errors.New("link expired")
var ErrWorkerCancelled = errors.New("worker cancelled")

func tryDownload(ctx context.Context, url string, part *Part, baseFilename string, model *ui.Model, maxRetries int) error {
	filename := fmt.Sprintf("%s.part_%d.tmp", baseFilename, part.ID)

	model.RegisterWorker(part.ID, part.Start, part.End)

	for attempt := 1; attempt <= maxRetries; attempt++ {
		err := downloadChunk(ctx, url, part, filename, model)
		if err == nil {
			return nil
		}

		// don't retry if link expired or context cancelled
		if errors.Is(err, ErrLinkExpired) || errors.Is(err, ErrWorkerCancelled) {
			return err
		}

		if attempt < maxRetries {
			time.Sleep(1 * time.Second) // backoff
		}
	}

	return fmt.Errorf("worker %d failed after %d retries", part.ID, maxRetries)
}

func downloadChunk(ctx context.Context, url string, part *Part, filename string, model *ui.Model) error {
	mode := os.O_CREATE | os.O_WRONLY
	startByte := part.Start

	// we resume from current offset if we have progress
	if part.CurrentOffset > 0 {
		expectedSize := part.CurrentOffset
		info, err := os.Stat(filename)

		// check if temp matches expected progress
		if err == nil && info.Size() >= expectedSize {
			if part.CurrentOffset >= (part.End - part.Start + 1) {
				part.IsComplete = true
				return nil
			}

			if info.Size() > expectedSize {
				if truncErr := os.Truncate(filename, expectedSize); truncErr != nil {
					part.CurrentOffset = 0
					mode = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
				} else {
					startByte = part.Start + part.CurrentOffset
					mode = os.O_APPEND | os.O_WRONLY
				}
			} else {
				startByte = part.Start + part.CurrentOffset
				mode = os.O_APPEND | os.O_WRONLY
			}
		} else {
			// start fresh, temp doesn't match expected progress
			part.CurrentOffset = 0
			mode = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
		}
	}

	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return fmt.Errorf("failed to create request: %w", err)
	}
	requestedEnd := atomic.LoadInt64(&part.End)
	req.Header.Set("Range", fmt.Sprintf("bytes=%d-%d", startByte, requestedEnd))
	req.Header.Set("User-Agent", "Adam/1.0")

	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return ErrWorkerCancelled
		}
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusForbidden {
		return fmt.Errorf("%w: update download link with 'adam update'", ErrLinkExpired)
	}

	// we asked for a specific byte range, so the server has to answer with
	// exactly that range. a 200 response contains the file from byte 0 and
	// would corrupt this part
	if resp.StatusCode != http.StatusPartialContent {
		return fmt.Errorf("server returned unexpected status: %s", resp.Status)
	}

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

	file, err := os.OpenFile(filename, mode, 0644)
	if err != nil {
		return err
	}
	defer file.Close()

	//Increased buffer size from 32kb to 128kb to
	//decrease the number of syscalls
	buf := make([]byte, 128*1024) // 128kb buffer

	for {
		// check if cancelled
		select {
		case <-ctx.Done():
			return ErrWorkerCancelled
		default:
		}

		// check if our range was shrunk by work stealing
		partSize := atomic.LoadInt64(&part.End) - part.Start + 1
		if part.CurrentOffset >= partSize {
			part.IsComplete = true
			break
		}

		// we have to check if paused before each read
		model.WaitIfPaused()

		n, readErr := resp.Body.Read(buf)
		if n > 0 {
			writeN := int64(n)
			// clamp write to part boundary (may have shrunk due to work stealing)
			remaining := atomic.LoadInt64(&part.End) - part.Start + 1 - part.CurrentOffset
			if writeN > remaining {
				writeN = remaining
			}
			if writeN > 0 {
				_, writeErr := file.Write(buf[:writeN])
				if writeErr != nil {
					return writeErr
				}
				part.CurrentOffset += writeN
				model.UpdateWorkerProgress(part.ID, part.CurrentOffset)
			}

			// check again after write
			if part.CurrentOffset >= atomic.LoadInt64(&part.End)-part.Start+1 {
				part.IsComplete = true
				break
			}
		}

		if readErr == io.EOF {
			// only complete if we actually received the whole part,
			// a short body means the connection closed early
			partSize := atomic.LoadInt64(&part.End) - part.Start + 1
			if part.CurrentOffset < partSize {
				return fmt.Errorf("connection closed early after %d/%d bytes for worker %d", part.CurrentOffset, partSize, part.ID)
			}
			part.IsComplete = true
			break
		}
		if readErr != nil {
			return readErr
		}
	}

	return nil
}
