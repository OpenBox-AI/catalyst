package hookflow

import (
	"os"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// fileTimes are when a file was created, last written and last changed in any
// other way, such as its permissions or name.
func fileTimes(path string, info os.FileInfo) []time.Time {
	times := []time.Time{info.ModTime()}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		times = append(times, time.Unix(st.Ctim.Unix()))
	}
	var sx unix.Statx_t
	if unix.Statx(unix.AT_FDCWD, path, 0, unix.STATX_BTIME, &sx) == nil && sx.Mask&unix.STATX_BTIME != 0 {
		times = append(times, time.Unix(sx.Btime.Sec, int64(sx.Btime.Nsec)))
	}
	return times
}
