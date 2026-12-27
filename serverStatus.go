package main

import (
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

var ErrNoRangeSupport = errors.New("server does not support range requests")

// returns the file size and whether the server supports range requests
func checkServerSupport(url string) (int64, bool, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return 0, false, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Range", "bytes=0-0")
	req.Header.Set("User-Agent", "Adam/1.0")

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return 0, false, err
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusPartialContent {
		contentRange := resp.Header.Get("Content-Range")
		parts := strings.Split(contentRange, "/")
		if len(parts) != 2 {
			return 0, false, fmt.Errorf("server returned unexpected content range: %s", contentRange)
		}
		size, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || size < 0 {
			return 0, false, fmt.Errorf("server returned unexpected content range: %s", contentRange)
		}
		return size, true, nil
	}

	if resp.StatusCode == http.StatusOK {
		// server ignored the range request, but it still tells us
		// the file size unless it answers with chunked encoding
		if resp.ContentLength < 0 {
			return 0, false, fmt.Errorf("%w and did not return a content length", ErrNoRangeSupport)
		}
		return resp.ContentLength, false, nil
	}
	return 0, false, fmt.Errorf("server returned unexpected status: %s", resp.Status)
}
