package httpapi

import (
	"os"
	"path/filepath"
	"time"
)

// uploadPattern names the temp files of parseForm.
const uploadPattern = "fsa-upload-*.bin"

// SweepStaleUploads removes uploads a dead process left in dir ("" for the OS temp directory).
// Only plain files untouched for olderThan: another instance may be using the same directory.
func SweepStaleUploads(dir string, olderThan time.Duration) int {
	if dir == "" {
		dir = os.TempDir()
	}
	matches, _ := filepath.Glob(filepath.Join(dir, uploadPattern))
	cutoff, removed := time.Now().Add(-olderThan), 0
	for _, path := range matches {
		info, err := os.Lstat(path)
		if err == nil && info.Mode().IsRegular() && info.ModTime().Before(cutoff) && os.Remove(path) == nil {
			removed++
		}
	}
	return removed
}
