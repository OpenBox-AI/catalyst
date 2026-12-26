package hookflow

import (
	"os"
	"syscall"
	"time"
)

// fileTimes are when a file was created and last written.
func fileTimes(_ string, info os.FileInfo) []time.Time {
	times := []time.Time{info.ModTime()}
	if st, ok := info.Sys().(*syscall.Win32FileAttributeData); ok {
		times = append(times, time.Unix(0, st.CreationTime.Nanoseconds()))
	}
	return times
}
