package main

import (
	"fmt"
	"io"
	"os"
	"sort"
)

func mergeParts(filename string, parts []*Part, totalSize int64) error {
	if len(parts) == 0 {
		return fmt.Errorf("no parts to merge")
	}
	if totalSize <= 0 {
		return fmt.Errorf("invalid total size: %d", totalSize)
	}

	// sort parts by byte range to merge in correct order
	sorted := make([]*Part, len(parts))
	copy(sorted, parts)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Start < sorted[j].Start
	})

	// check parts cover the whole file without gaps or overlaps and
	// every part file has the expected size, before touching the destination
	var expectedStart int64
	for _, part := range sorted {
		partSize := part.End - part.Start + 1
		if partSize <= 0 {
			return fmt.Errorf("part %d has invalid range %d-%d", part.ID, part.Start, part.End)
		}
		if part.Start != expectedStart {
			return fmt.Errorf("part %d starts at %d, expected %d", part.ID, part.Start, expectedStart)
		}

		partFileName := fmt.Sprintf("%s.part_%d.tmp", filename, part.ID)
		info, err := os.Stat(partFileName)
		if err != nil {
			return err
		}
		if info.Size() != partSize {
			return fmt.Errorf("part %d has size %d, expected %d", part.ID, info.Size(), partSize)
		}
		expectedStart = part.End + 1
	}
	if expectedStart != totalSize {
		return fmt.Errorf("parts cover %d bytes, expected %d", expectedStart, totalSize)
	}

	// merge into a temp file first so a failed merge doesn't destroy
	// the destination file or the downloaded parts
	tmpFilename := filename + ".merge.tmp"
	destFile, err := os.OpenFile(tmpFilename, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}

	for _, part := range sorted {
		partFileName := fmt.Sprintf("%s.part_%d.tmp", filename, part.ID)
		partSize := part.End - part.Start + 1

		partFile, err := os.Open(partFileName)
		if err != nil {
			destFile.Close()
			os.Remove(tmpFilename)
			return err
		}

		copied, err := io.CopyN(destFile, partFile, partSize)
		partFile.Close()

		if err != nil {
			destFile.Close()
			os.Remove(tmpFilename)
			return err
		}
		if copied != partSize {
			destFile.Close()
			os.Remove(tmpFilename)
			return fmt.Errorf("part %d has size %d, expected %d", part.ID, copied, partSize)
		}
	}

	if err := destFile.Close(); err != nil {
		os.Remove(tmpFilename)
		return err
	}

	if err := os.Rename(tmpFilename, filename); err != nil {
		os.Remove(tmpFilename)
		return err
	}

	for _, part := range sorted {
		os.Remove(fmt.Sprintf("%s.part_%d.tmp", filename, part.ID))
	}
	return nil
}
