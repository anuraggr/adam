package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSaveLoadStateRoundtrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session")
	state := &DownloadState{
		Version:      currentStateVersion,
		URL:          "https://example.com/file.bin?token=secret",
		Filename:     "file.bin",
		TotalSize:    100,
		ETag:         `"abc"`,
		LastModified: "Mon, 01 Jan 2024 00:00:00 GMT",
		Parts: []*Part{
			{ID: 0, Start: 0, End: 49, CurrentOffset: 50, IsComplete: true},
			{ID: 1, Start: 50, End: 99, CurrentOffset: 10},
		},
	}

	if err := SaveState(path, state); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(path + ".json.tmp"); !os.IsNotExist(err) {
		t.Errorf("temp state file left behind")
	}
	info, err := os.Stat(path + ".json")
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0600 {
		t.Errorf("state file mode=%o want 600", info.Mode().Perm())
	}

	loaded, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Version != 1 || loaded.ETag != `"abc"` || loaded.LastModified != state.LastModified {
		t.Errorf("loaded identity fields wrong: %+v", loaded)
	}
	if len(loaded.Parts) != 2 || loaded.Parts[1].CurrentOffset != 10 || !loaded.Parts[0].IsComplete {
		t.Errorf("loaded parts wrong: %+v", loaded.Parts)
	}
}

func TestLoadStateLegacyVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "legacy")
	legacy := `{"url":"https://example.com/f","filename":"f","total_size":5,` +
		`"parts":[{"id":0,"start":0,"end":4,"current_offset":0,"is_complete":false}]}`
	if err := os.WriteFile(path+".json", []byte(legacy), 0644); err != nil {
		t.Fatal(err)
	}

	state, err := LoadState(path)
	if err != nil {
		t.Fatal(err)
	}
	if state.Version != currentStateVersion {
		t.Errorf("legacy state version=%d want %d", state.Version, currentStateVersion)
	}
}

func TestLoadStateFutureVersion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "future")
	if err := os.WriteFile(path+".json", []byte(`{"version":99}`), 0644); err != nil {
		t.Fatal(err)
	}

	if _, err := LoadState(path); err == nil || !strings.Contains(err.Error(), "unsupported state version") {
		t.Errorf("LoadState err=%v want unsupported version error", err)
	}
}
