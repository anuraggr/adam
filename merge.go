package main

import (
	"fmt"
	"io"
	"os"
	"sort"
)

func mergeParts(filename string, parts []*Part) error {
	destFile, err := os.OpenFile(filename, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		return err
	}
	defer destFile.Close()

	// sort parts by byte range to merge in correct order
	sorted := make([]*Part, len(parts))
	copy(sorted, parts)
	sort.Slice(sorted, func(i, j int) bool {
		return sorted[i].Start < sorted[j].Start
	})

	for _, part := range sorted {
		partFileName := fmt.Sprintf("%s.part_%d.tmp", filename, part.ID)

		partFile, err := os.Open(partFileName)
		if err != nil {
			return err
		}

		fmt.Printf("Merging %s...\n", partFileName)
		_, err = io.Copy(destFile, partFile)
		partFile.Close()

		if err != nil {
			return err
		}
		os.Remove(partFileName)
	}
	return nil
}
