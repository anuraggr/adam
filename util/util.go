package util

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func FormatBytes(bytes int64) string {
	if bytes == 0 {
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
	if bps == 0 {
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
		configDir = home
	}

	dir := filepath.Join(configDir, "adam")
	os.MkdirAll(dir, 0755)

	return dir
}

func GetOngoingDir() string {
	dir := filepath.Join(GetConfigDir(), "ongoing")
	os.MkdirAll(dir, 0755)
	return dir
}

func GetCompleteDir() string {
	dir := filepath.Join(GetConfigDir(), "complete")
	os.MkdirAll(dir, 0755)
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

func MoveToComplete(filename string) error {
	src := filepath.Join(GetOngoingDir(), filename+".json")
	dst := filepath.Join(GetCompleteDir(), filename+".json")

	return os.Rename(src, dst)
}

func CleanupSession(filename string) {
	os.Remove(GetStatePath(filename) + ".json")
	CleanupTempFiles(filename)
}

func CompleteSession(filename string) {
	MoveToComplete(filename)
	CleanupTempFiles(filename)
}

func TruncateString(str string, maxLen int) string {
	if len(str) > maxLen {
		return str[0:maxLen-3] + "..."
	}
	return str
}
