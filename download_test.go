package main

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anuraggr/adam/ui"
)

func rangeServer(data []byte) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start, end := 0, len(data)-1
		if header := r.Header.Get("Range"); strings.HasPrefix(header, "bytes=") {
			fmt.Sscanf(strings.TrimPrefix(header, "bytes="), "%d-%d", &start, &end)
		}
		if start < 0 || end >= len(data) || start > end {
			w.WriteHeader(http.StatusRequestedRangeNotSatisfiable)
			return
		}
		chunk := data[start : end+1]
		w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", start, end, len(data)))
		w.Header().Set("Content-Length", fmt.Sprint(len(chunk)))
		w.WriteHeader(http.StatusPartialContent)
		w.Write(chunk)
	}))
}

func TestRunDownloadIntoPreallocatedFile(t *testing.T) {
	data := make([]byte, 100000)
	for i := range data {
		data[i] = byte(i % 251)
	}
	server := rangeServer(data)
	defer server.Close()

	dir := t.TempDir()
	origDir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chdir(origDir) })
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(dir, "config"))

	state := &DownloadState{
		Version:   currentStateVersion,
		URL:       server.URL + "/file.bin",
		Filename:  "out.bin",
		TotalSize: int64(len(data)),
		Parts: []*Part{
			{ID: 0, Start: 0, End: 49999},
			{ID: 1, Start: 50000, End: 99999},
		},
	}
	config := DefaultConfig()
	config.numWorkers = 2

	if err := RunDownload(context.Background(), config, state, ui.New("out.bin", int64(len(data))), nil); err != nil {
		t.Fatal(err)
	}

	got, err := os.ReadFile(filepath.Join(dir, "out.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, data) {
		t.Errorf("downloaded content mismatch: got %d bytes", len(got))
	}
	if _, err := os.Stat(filepath.Join(dir, "out.bin.download")); !os.IsNotExist(err) {
		t.Errorf("download file left behind after completion")
	}
}

func TestDownloadChunkStallTimeout(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Range", "bytes 0-999/1000")
		w.Header().Set("Content-Length", "1000")
		w.WriteHeader(http.StatusPartialContent)
		w.Write(make([]byte, 100))
		if flusher, ok := w.(http.Flusher); ok {
			flusher.Flush()
		}
		// stall mid-body until the client goes away
		<-r.Context().Done()
	}))
	defer server.Close()

	dir := t.TempDir()
	allocPath := filepath.Join(dir, "out.bin.download")
	file, err := os.Create(allocPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(1000); err != nil {
		t.Fatal(err)
	}
	file.Close()

	part := &Part{ID: 0, Start: 0, End: 999}
	start := time.Now()
	err = downloadChunk(context.Background(), server.URL, part, allocPath, ui.New("out.bin", 1000), 300*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "stalled") {
		t.Fatalf("err=%v want stall timeout error", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Errorf("stall took %s, want prompt timeout", elapsed)
	}
}
