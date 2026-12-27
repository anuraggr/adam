package util

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

func FormatBytes(bytes int64) string {
	if bytes <= 0 {
		return "0 B"
	}

	units := []string{"B", "KB", "MB", "GB", "TB"}
	unitIndex := 0
	size := float64(bytes)

	for size >= 1024 && unitIndex < len(units)-1 {
		size /= 1024
		unitIndex++
	}

	return fmt.Sprintf("%.1f %s", size, units[unitIndex])
}

func FormatSpeed(bps float64) string {
	if bps <= 0 {
		return "-- B/s"
	}

	units := []string{"B/s", "KB/s", "MB/s", "GB/s"}
	unitIndex := 0

	for bps >= 1024 && unitIndex < len(units)-1 {
		bps /= 1024
		unitIndex++
	}

	return fmt.Sprintf("%.1f %s", bps, units[unitIndex])
}

func GetConfigDir() string {
	configDir, err := os.UserConfigDir()
	if err != nil {
		home, _ := os.UserHomeDir()
		if home != "" {
			configDir = filepath.Join(home, ".config")
		} else {
			configDir = "."
		}
	}

	dir := filepath.Join(configDir, "adam")
	if err := os.MkdirAll(dir, 0700); err != nil {
		// fall back to a temp dir rather than failing every save
		dir = filepath.Join(os.TempDir(), "adam")
		os.MkdirAll(dir, 0700)
	}

	return dir
}

func GetOngoingDir() string {
	dir := filepath.Join(GetConfigDir(), "ongoing")
	os.MkdirAll(dir, 0700)
	return dir
}

func GetCompleteDir() string {
	dir := filepath.Join(GetConfigDir(), "complete")
	os.MkdirAll(dir, 0700)
	return dir
}

func GetStatePath(filename string) string {
	return filepath.Join(GetOngoingDir(), filename)
}

func CleanupTempFiles(baseFilename string) {
	// remove every part file for this download, however many parts
	// (including stolen ones) it ended up having
	dir := filepath.Dir(baseFilename)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}

	prefix := filepath.Base(baseFilename) + ".part_"
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) && strings.HasSuffix(entry.Name(), ".tmp") {
			os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
	os.Remove(baseFilename + ".merge.tmp")
	os.Remove(baseFilename + ".download")
}

// AcquireSessionLock takes an exclusive lockfile for a session so two
// adam processes don't download (and corrupt) the same file at once.
// locks left behind by dead processes are taken over.
func AcquireSessionLock(filename string) (*os.File, error) {
	lockPath := GetStatePath(filename) + ".lock"

	file, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err == nil {
		file.WriteString(strconv.Itoa(os.Getpid()))
		return file, nil
	}

	data, readErr := os.ReadFile(lockPath)
	if readErr != nil {
		return nil, err
	}
	pid, parseErr := strconv.Atoi(strings.TrimSpace(string(data)))
	if parseErr == nil && pid > 0 && processAlive(pid) {
		return nil, fmt.Errorf("another adam process (pid %d) is already working on '%s'", pid, filename)
	}

	// stale lock from a dead process, take it over
	os.Remove(lockPath)
	file, err = os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return nil, err
	}
	file.WriteString(strconv.Itoa(os.Getpid()))
	return file, nil
}

func ReleaseSessionLock(file *os.File, filename string) {
	if file == nil {
		return
	}
	file.Close()
	os.Remove(GetStatePath(filename) + ".lock")
}

func processAlive(pid int) bool {
	process, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = process.Signal(syscall.Signal(0))
	return err == nil || errors.Is(err, os.ErrPermission)
}

func MoveToComplete(filename string) error {
	src := filepath.Join(GetOngoingDir(), filename+".json")
	dst := filepath.Join(GetCompleteDir(), filename+".json")

	return os.Rename(src, dst)
}

func CleanupSession(filename string) {
	os.Remove(GetStatePath(filename) + ".json")
	CleanupTempFiles(filename)
}

func CompleteSession(filename string) error {
	err := MoveToComplete(filename)
	CleanupTempFiles(filename)
	return err
}

func TruncateString(str string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	runes := []rune(str)
	if len(runes) <= maxLen {
		return str
	}
	if maxLen <= 3 {
		return string(runes[:maxLen])
	}
	return string(runes[:maxLen-3]) + "..."
}
