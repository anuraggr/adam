package main

import (
	"encoding/json"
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
	// below fiels are non persistant
	Restarts  int   `json:"-"`
	LastBytes int64 `json:"-"`
}

type DownloadState struct {
	URL       string  `json:"url"`
	Filename  string  `json:"filename"`
	TotalSize int64   `json:"total_size"`
	Parts     []*Part `json:"parts"`

	// mu guards Parts and Part.IsComplete, workers update the
	// offset and end fields atomically instead
	mu sync.Mutex
}

func SaveState(filename string, state *DownloadState) error {
	// snapshot the state under mu so marshaling doesn't race with
	// workers updating parts, offsets are read atomically
	state.mu.Lock()
	snapshot := &DownloadState{
		URL:       state.URL,
		Filename:  state.Filename,
		TotalSize: state.TotalSize,
		Parts:     make([]*Part, len(state.Parts)),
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

	//conv struct to json format
	data, err := json.MarshalIndent(snapshot, "", "  ")
	if err != nil {
		return err
	}

	// write to a temp file and rename it over the state file, so a
	// crash mid-write doesn't corrupt the previous state
	tmpFilename := filename + ".json.tmp"
	file, err := os.OpenFile(tmpFilename, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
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
	if err := os.Rename(tmpFilename, filename+".json"); err != nil {
		return err
	}

	// sync the directory so the rename itself survives a crash
	dir, err := os.Open(filepath.Dir(filename))
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

func LoadState(filename string) (*DownloadState, error) {
	data, err := os.ReadFile(filename + ".json")
	if err != nil {
		return nil, err
	}

	state := &DownloadState{}

	err = json.Unmarshal(data, state)
	if err != nil {
		return nil, err
	}

	return state, nil
}
