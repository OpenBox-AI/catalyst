//go:build !darwin && !linux && !windows

package hookflow

import (
	"os"
	"time"
)

// fileTimes is when a file was last written.
func fileTimes(_ string, info os.FileInfo) []time.Time { return []time.Time{info.ModTime()} }
