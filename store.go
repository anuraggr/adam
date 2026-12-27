package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
)

type Part struct {
	ID            int   `json:"id"`
	Start         int64 `json:"start"`
	End           int64 `json:"end"`
	CurrentOffset int64 `json:"current_offset"`
	IsComplete    bool  `json:"is_complete"`
	// below fields are non persistent
	Restarts  int   `json:"-"`
	LastBytes int64 `json:"-"`
}

const currentStateVersion = 1

type DownloadState struct {
	Version      int     `json:"version"`
	URL          string  `json:"url"`
	Filename     string  `json:"filename"`
	TotalSize    int64   `json:"total_size"`
	Parts        []*Part `json:"parts"`
	ETag         string  `json:"etag,omitempty"`
	LastModified string  `json:"last_modified,omitempty"`

	// mu guards Parts and Part.IsComplete, workers update the
	// offset and end fields atomically instead
	mu sync.Mutex
}

func SaveState(statePath string, state *DownloadState) error {
	// snapshot the state under mu so marshaling doesn't race with
	// workers updating parts, offsets are read atomically
	state.mu.Lock()
	snapshot := &DownloadState{
		Version:      state.Version,
		URL:          state.URL,
		Filename:     state.Filename,
		TotalSize:    state.TotalSize,
		Parts:        make([]*Part, len(state.Parts)),
		ETag:         state.ETag,
		LastModified: state.LastModified,
	}
	for i, part := range state.Parts {
		snapshot.Parts[i] = &Part{
			ID:            part.ID,
			Start:         part.Start,
			End:           atomic.LoadInt64(&part.End),
			CurrentOffset: atomic.LoadInt64(&part.CurrentOffset),
			IsComplete:    part.IsComplete,
		}
	}
	state.mu.Unlock()

	//convert struct to json format
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return err
	}

	// write to a temp file and rename it over the state file, so a
	// crash mid-write doesn't corrupt the previous state
	tmpFilename := statePath + ".json.tmp"
	// state files can contain signed urls, keep them owner-only
	file, err := os.OpenFile(tmpFilename, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Sync(); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpFilename, statePath+".json"); err != nil {
		return err
	}

	// sync the directory so the rename itself survives a crash
	dir, err := os.Open(filepath.Dir(statePath))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func LoadState(statePath string) (*DownloadState, error) {
	data, err := os.ReadFile(statePath + ".json")
	if err != nil {
		return nil, err
	}

	state := &DownloadState{}

	err = json.Unmarshal(data, state)
	if err != nil {
		return nil, err
	}

	// states saved before versioning existed are version 1
	if state.Version == 0 {
		state.Version = currentStateVersion
	} else if state.Version > currentStateVersion {
		return nil, fmt.Errorf("unsupported state version %d", state.Version)
	}

	return state, nil
}
