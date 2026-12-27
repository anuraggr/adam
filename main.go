package main

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/anuraggr/adam/ui"
	"github.com/anuraggr/adam/util"

	tea "github.com/charmbracelet/bubbletea"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Println("Usage: adam <url> [-o <name>] | adam resume <filename> | adam ls")
		os.Exit(1)
	}
	command := os.Args[1]
	var url string
	var customName string
	var numWorkersFlag int
	var quiet bool
	var isResume bool

	switch command {
	case "ls", "list":
		filter := "all"
		if len(os.Args) > 3 {
			fmt.Println("Usage: adam ls [-c|--complete|--ongoing]")
			os.Exit(1)
		}
		if len(os.Args) > 2 {
			switch os.Args[2] {
			case "-c", "--complete":
				filter = "complete"
			case "--ongoing":
				filter = "ongoing"
			default:
				fmt.Printf("Error: unknown ls option '%s'\n", os.Args[2])
				fmt.Println("Usage: adam ls [-c|--complete|--ongoing]")
				os.Exit(1)
			}
		}
		listSessions(filter)
		return

	case "update":
		if len(os.Args) != 4 {
			fmt.Println("Usage: adam update <filename> <new_url>")
			os.Exit(1)
		}
		if !updateSessionUrl(os.Args[2], os.Args[3]) {
			os.Exit(1)
		}
		return

	case "rm", "delete":
		if len(os.Args) != 3 {
			fmt.Println("Usage: adam rm <filename>")
			os.Exit(1)
		}
		if !deleteSession(os.Args[2]) {
			os.Exit(1)
		}
		return

	case "resume":
		if len(os.Args) != 3 {
			fmt.Println("Usage: adam resume <filename>")
			os.Exit(1)
		}
		isResume = true

	case "help", "-h", "--help":
		printHelp()
		return

	default:
		url = os.Args[1]
		for i := 2; i < len(os.Args); i++ {
			switch os.Args[i] {
			case "-o":
				if i+1 >= len(os.Args) {
					fmt.Println("Error: -o needs a name")
					os.Exit(1)
				}
				customName = os.Args[i+1]
				i++
			case "-w":
				if i+1 >= len(os.Args) {
					fmt.Println("Error: -w needs a worker count")
					os.Exit(1)
				}
				workers, err := strconv.Atoi(os.Args[i+1])
				if err != nil || workers <= 0 {
					fmt.Printf("Error: invalid worker count '%s'\n", os.Args[i+1])
					os.Exit(1)
				}
				numWorkersFlag = workers
				i++
			case "-q", "--quiet":
				quiet = true
			default:
				fmt.Printf("Error: unexpected argument '%s'\n", os.Args[i])
				fmt.Println("Usage: adam <url> [-o <name>] [-w <workers>] [-q]")
				os.Exit(1)
			}
		}
	}

	config := DefaultConfig()
	if numWorkersFlag > 0 {
		config.numWorkers = numWorkersFlag
	}
	var state *DownloadState
	var totalSize int64
	var rangeSupported bool
	var outFileName string
	var err error
	var sessionLock *os.File
	var lockName string

	if isResume {
		outFileName = os.Args[2]
		statePath := util.GetStatePath(outFileName)

		state, err = LoadState(statePath)
		if err != nil {
			fmt.Printf("Error: No session found for '%s'\n", outFileName)
			os.Exit(1)
		}

		// make sure the file on the server is still the one we started
		// downloading, offsets into a changed file would corrupt the result
		probe, err := checkServerSupport(state.URL)
		if err != nil {
			fmt.Println("Error:", err)
			os.Exit(1)
		}
		if probe.size != state.TotalSize {
			fmt.Printf("Error: file size changed from %d to %d, refusing to resume. Delete the session with 'adam rm %s' and start over\n", state.TotalSize, probe.size, outFileName)
			os.Exit(1)
		}
		if state.ETag != "" && probe.etag != "" && state.ETag != probe.etag {
			fmt.Printf("Error: file changed on the server (etag mismatch), refusing to resume. Delete the session with 'adam rm %s' and start over\n", outFileName)
			os.Exit(1)
		}
		if state.LastModified != "" && probe.lastModified != "" && state.LastModified != probe.lastModified {
			fmt.Printf("Error: file changed on the server (last-modified mismatch), refusing to resume. Delete the session with 'adam rm %s' and start over\n", outFileName)
			os.Exit(1)
		}
		if state.ETag == "" {
			state.ETag = probe.etag
		}
		if state.LastModified == "" {
			state.LastModified = probe.lastModified
		}

		sessionLock, err = util.AcquireSessionLock(outFileName)
		if err != nil {
			fmt.Println("Error:", err)
			os.Exit(1)
		}
		lockName = outFileName
		defer util.ReleaseSessionLock(sessionLock, lockName)

		url = state.URL
		totalSize = state.TotalSize
		config.numWorkers = len(state.Parts)
		fmt.Printf("Resuming download: %s\n", outFileName)
	} else {
		// fresh download
		info, err := checkServerSupport(url)
		if err != nil {
			fmt.Println("Error:", err)
			os.Exit(1)
		}
		totalSize = info.size
		rangeSupported = info.rangeSupported

		// -o wins, then the server's content-disposition, then the url path
		if customName != "" {
			outFileName = customName
		} else if info.filename != "" {
			outFileName = sanitizeFilename(info.filename)
		} else {
			outFileName = downloadFilename(url)
		}
		statePath := util.GetStatePath(outFileName)

		sessionLock, err = util.AcquireSessionLock(outFileName)
		if err != nil {
			fmt.Println("Error:", err)
			os.Exit(1)
		}
		lockName = outFileName
		defer util.ReleaseSessionLock(sessionLock, lockName)

		// remove any existing state and tmp files for this file, only
		// after the server answered, so a failed probe doesn't destroy
		// a resumable download
		util.CleanupSession(outFileName)

		if totalSize == 0 {
			// empty file, nothing to download
			file, err := os.Create(outFileName)
			if err != nil {
				fmt.Println("Error:", err)
				util.ReleaseSessionLock(sessionLock, lockName)
				os.Exit(1)
			}
			file.Close()

			state = &DownloadState{
				Version:      currentStateVersion,
				URL:          url,
				Filename:     outFileName,
				TotalSize:    totalSize,
				Parts:        []*Part{},
				ETag:         info.etag,
				LastModified: info.lastModified,
			}
			if err := SaveState(statePath, state); err != nil {
				fmt.Println("Error saving state:", err)
				util.ReleaseSessionLock(sessionLock, lockName)
				os.Exit(1)
			}
			if err := util.CompleteSession(outFileName); err != nil {
				fmt.Println("Error saving session:", err)
				util.ReleaseSessionLock(sessionLock, lockName)
				os.Exit(1)
			}
			fmt.Println("Download complete.")
			return
		}

		if !rangeSupported {
			fmt.Println("Server does not support range requests. Falling back to a single worker.")
			config.numWorkers = 1
		}

		// don't create workers with empty ranges for small files
		if int64(config.numWorkers) > totalSize {
			config.numWorkers = int(totalSize)
		}

		state = &DownloadState{
			Version:      currentStateVersion,
			URL:          url,
			Filename:     outFileName,
			TotalSize:    totalSize,
			Parts:        make([]*Part, config.numWorkers),
			ETag:         info.etag,
			LastModified: info.lastModified,
		}

		chunkSize := totalSize / int64(config.numWorkers)
		for i := 0; i < config.numWorkers; i++ {
			start := int64(i) * chunkSize
			end := start + chunkSize - 1
			if i == config.numWorkers-1 {
				end = totalSize - 1
			}

			state.Parts[i] = &Part{
				ID:    i,
				Start: start,
				End:   end,
			}
		}
		if err := SaveState(statePath, state); err != nil {
			fmt.Println("Error saving state:", err)
			util.ReleaseSessionLock(sessionLock, lockName)
			os.Exit(1)
		}
	}

	model := ui.New(outFileName, totalSize)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var downloadResult error
	downloadDone := make(chan struct{})
	if quiet {
		downloadResult = RunDownload(ctx, config, state, model, nil)
		close(downloadDone)
	} else {
		program := tea.NewProgram(model, tea.WithAltScreen())
		go func() {
			defer close(downloadDone)
			downloadResult = RunDownload(ctx, config, state, model, program)
		}()

		if _, err := program.Run(); err != nil {
			// stop the workers and wait for them before exiting
			cancel()
			<-downloadDone
			util.ReleaseSessionLock(sessionLock, lockName)
			fmt.Printf("Error running TUI: %v\n", err)
			os.Exit(1)
		}

		// user quit from the TUI (q/s/ctrl+c), stop the workers and wait
		// for them to finish before saving or cleaning up
		if model.GetQuitMode() != ui.QuitModeNone {
			cancel()
		}
		<-downloadDone
	}

	handleQuitMode(model.GetQuitMode(), state)

	if downloadResult == nil && model.GetQuitMode() == ui.QuitModeNone {
		fmt.Printf("Download complete: %s (%s)\n", state.Filename, util.FormatBytes(state.TotalSize))
	}
	if downloadResult != nil && !errors.Is(downloadResult, context.Canceled) {
		if quiet {
			fmt.Printf("\nError: %v\n", downloadResult)
		}
		util.ReleaseSessionLock(sessionLock, lockName)
		os.Exit(1)
	}
}

func handleQuitMode(mode ui.QuitMode, state *DownloadState) {
	switch mode {
	case ui.QuitModeClean:
		util.CleanupSession(state.Filename)
		fmt.Println("Download cancelled.")

	case ui.QuitModeSave:
		if err := SaveState(util.GetStatePath(state.Filename), state); err != nil {
			fmt.Println("Error saving state:", err)
		} else {
			fmt.Printf("Download paused. Resume with: adam resume %s\n", state.Filename)
		}
	}
}

// file name from the url path, without query string or percent-encoding
func downloadFilename(rawURL string) string {
	if parsed, err := url.Parse(rawURL); err == nil {
		name := path.Base(parsed.Path)
		if unescaped, err := url.PathUnescape(name); err == nil {
			name = unescaped
		}
		if name != "" && name != "." && name != "/" {
			return sanitizeFilename(name)
		}
		return "download"
	}
	return sanitizeFilename(filepath.Base(rawURL))
}

// server-provided names must not escape into other directories
func sanitizeFilename(name string) string {
	name = strings.ReplaceAll(name, "/", "_")
	name = strings.ReplaceAll(name, "\\", "_")
	if name == "" || name == "." || name == ".." {
		return "download"
	}
	return name
}

func printHelp() {
	fmt.Println(`Adam - A fast download manager with resume support

Usage:
  adam <url>                   Start a new download
  adam <url> -o <name>         Download with custom filename
  adam <url> -w <workers>      Number of workers (default 8)
  adam <url> -q                Quiet mode, no TUI (for scripts)
  adam resume <filename>       Resume a paused download
  adam update <file> <url>     Update the URL for a paused download
  adam rm <filename>           Delete a download session
  adam ls                      List all download sessions
  adam ls --ongoing            List ongoing downloads only
  adam ls -c                   List completed downloads only
  adam help                    Show this help message

Keyboard shortcuts (during download):
  p     Pause download
  r     Resume download
  s     Save progress and quit
  q     Cancel and quit`)
}
