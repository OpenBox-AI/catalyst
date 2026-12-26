package hookflow

import (
	"os"
	"syscall"
	"time"
)

// fileTimes are when a file was created, last written and last changed in any
// other way, such as its permissions or name.
func fileTimes(_ string, info os.FileInfo) []time.Time {
	times := []time.Time{info.ModTime()}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		times = append(times, time.Unix(st.Birthtimespec.Unix()), time.Unix(st.Ctimespec.Unix()))
	}
	return times
}
