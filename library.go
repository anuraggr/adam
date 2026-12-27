package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/anuraggr/adam/util"
)

func listSessions(filter string) {
	var sessions []*DownloadState
	var statuses []string

	type source struct {
		dir    string
		status string
	}
	var sources []source

	switch filter {
	case "ongoing":
		sources = []source{{util.GetOngoingDir(), "Ongoing"}}
	case "complete":
		sources = []source{{util.GetCompleteDir(), "Complete"}}
	default: // "all"
		sources = []source{{util.GetOngoingDir(), "Ongoing"}, {util.GetCompleteDir(), "Complete"}}
	}

	for _, src := range sources {
		loaded := loadSessionsFromDir(src.dir)
		sessions = append(sessions, loaded...)
		for range loaded {
			statuses = append(statuses, src.status)
		}
	}

	if len(sessions) == 0 {
		fmt.Println("No sessions found.")
		return
	}

	fmt.Printf("%-25s | %-10s | %-8s | %s\n", "File Name", "Size", "Progress", "Status")
	fmt.Println(strings.Repeat("-", 80))

	for i, state := range sessions {
		var downloaded int64 = 0
		for _, p := range state.Parts {
			downloaded += p.CurrentOffset
		}

		percent := 0.0
		if state.TotalSize > 0 {
			percent = float64(downloaded) / float64(state.TotalSize) * 100
		}

		fmt.Printf("%-25s | %-10s | %-8s | %s\n",
			state.Filename,
			util.FormatBytes(state.TotalSize),
			fmt.Sprintf("%.1f%%", percent),
			statuses[i],
		)
	}
}

func loadSessionsFromDir(dir string) []*DownloadState {
	var sessions []*DownloadState

	files, err := os.ReadDir(dir)
	if err != nil {
		return sessions
	}

	for _, file := range files {
		if filepath.Ext(file.Name()) == ".json" {
			baseName := file.Name()[:len(file.Name())-5]
			path := filepath.Join(dir, baseName)
			state, err := LoadState(path)
			if err == nil {
				sessions = append(sessions, state)
			} else {
				fmt.Printf("Warning: could not load session %s: %v\n", file.Name(), err)
			}
		}
	}

	return sessions
}

func updateSessionUrl(targetFile string, newUrl string) bool {
	lockFile, err := util.AcquireSessionLock(targetFile)
	if err != nil {
		fmt.Println("Error:", err)
		return false
	}
	defer util.ReleaseSessionLock(lockFile, targetFile)

	statePath := util.GetStatePath(targetFile)

	if _, err := os.Stat(statePath + ".json"); os.IsNotExist(err) {
		fmt.Printf("Error: Could not find session for '%s'\n", targetFile)
		fmt.Println("Tip: Use the exact filename from 'adam ls'")
		return false
	}

	state, err := LoadState(statePath)
	if err != nil {
		fmt.Println("Error loading state:", err)
		return false
	}

	fmt.Printf("Updating URL for %s...\n", state.Filename)
	fmt.Printf("OLD: %s\n", util.TruncateString(state.URL, 50))
	fmt.Printf("NEW: %s\n", util.TruncateString(newUrl, 50))

	// the new link has to point at the same file, otherwise the
	// already downloaded bytes would end up in the wrong download
	probe, err := checkServerSupport(newUrl)
	if err != nil {
		fmt.Println("Error probing new URL:", err)
		return false
	}
	if probe.size != state.TotalSize {
		fmt.Printf("Error: new URL file size is %d, expected %d. Refusing to update\n", probe.size, state.TotalSize)
		return false
	}
	if state.ETag != "" && probe.etag != "" && state.ETag != probe.etag {
		fmt.Println("Error: new URL points at a changed file (etag mismatch). Refusing to update")
		return false
	}
	if state.LastModified != "" && probe.lastModified != "" && state.LastModified != probe.lastModified {
		fmt.Println("Error: new URL points at a changed file (last-modified mismatch). Refusing to update")
		return false
	}
	if state.ETag == "" {
		state.ETag = probe.etag
	}
	if state.LastModified == "" {
		state.LastModified = probe.lastModified
	}

	state.URL = newUrl
	err = SaveState(statePath, state)
	if err != nil {
		fmt.Println("Error saving state:", err)
		return false
	}
	fmt.Println("Success! Run 'adam resume " + targetFile + "' to continue.")
	return true
}

func deleteSession(targetFile string) bool {
	lockFile, err := util.AcquireSessionLock(targetFile)
	if err != nil {
		fmt.Println("Error:", err)
		return false
	}
	defer util.ReleaseSessionLock(lockFile, targetFile)

	ongoingPath := util.GetStatePath(targetFile) + ".json"
	completePath := filepath.Join(util.GetCompleteDir(), targetFile+".json")

	if _, err := os.Stat(ongoingPath); err == nil {
		os.Remove(ongoingPath)
		util.CleanupTempFiles(targetFile)
		fmt.Printf("Deleted session for '%s'\n", targetFile)
		return true
	}
	if _, err := os.Stat(completePath); err == nil {
		os.Remove(completePath)
		util.CleanupTempFiles(targetFile)
		fmt.Printf("Deleted session for '%s'\n", targetFile)
		return true
	}

	fmt.Printf("Error: Could not find session for '%s'\n", targetFile)
	return false
}
