package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var ErrNoRangeSupport = errors.New("server does not support range requests")

type serverInfo struct {
	size           int64
	rangeSupported bool
	etag           string
	lastModified   string
	filename       string
}

func checkServerSupport(url string) (serverInfo, error) {
	req, err := http.NewRequest("GET", url, nil)
	if err != nil {
		return serverInfo{}, fmt.Errorf("failed to create request: %w", err)
	}
	req.Header.Set("Range", "bytes=0-0")
	req.Header.Set("User-Agent", "Adam/1.0")

	client := &http.Client{Timeout: 30 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return serverInfo{}, err
	}
	defer resp.Body.Close()

	info := serverInfo{
		etag:           resp.Header.Get("ETag"),
		lastModified:   resp.Header.Get("Last-Modified"),
		filename:       contentDispositionFilename(resp.Header.Get("Content-Disposition")),
		rangeSupported: true,
	}

	if resp.StatusCode == http.StatusPartialContent {
		contentRange := resp.Header.Get("Content-Range")
		parts := strings.Split(contentRange, "/")
		if len(parts) != 2 {
			return serverInfo{}, fmt.Errorf("server returned unexpected content range: %s", contentRange)
		}
		size, err := strconv.ParseInt(parts[1], 10, 64)
		if err != nil || size < 0 {
			return serverInfo{}, fmt.Errorf("server returned unexpected content range: %s", contentRange)
		}
		info.size = size
		return info, nil
	}

	if resp.StatusCode == http.StatusOK {
		// server ignored the range request, but it still tells us
		// the file size unless it answers with chunked encoding
		if resp.ContentLength < 0 {
			return serverInfo{}, fmt.Errorf("%w and did not return a content length", ErrNoRangeSupport)
		}
		info.size = resp.ContentLength
		info.rangeSupported = false
		return info, nil
	}
	return serverInfo{}, fmt.Errorf("server returned unexpected status: %s", resp.Status)
}

func contentDispositionFilename(header string) string {
	parts := strings.Split(header, ";")

	// filename*=UTF-8''name (rfc5987) is preferred over filename=
	for _, part := range parts {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "filename*=") {
			value := strings.TrimPrefix(part, "filename*=")
			if idx := strings.Index(value, "''"); idx >= 0 {
				value = value[idx+2:]
			}
			if unescaped, err := url.PathUnescape(value); err == nil {
				return unescaped
			}
			return value
		}
	}

	for _, part := range parts {
		part = strings.TrimSpace(part)
		if strings.HasPrefix(part, "filename=") {
			value := strings.TrimPrefix(part, "filename=")
			return strings.Trim(value, "\"")
		}
	}

	return ""
}
