package sysinfo

import (
	"os"
	"strconv"
	"strings"
	"syscall"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/runaway"
)

// lastingID joins a PID with its start in clock ticks: together they name one process while the
// computer is up, and grow in the order that processes start.
func lastingID(pid int, f []string) uint64 {
	ticks, _ := strconv.ParseUint(f[19], 10, 64)
	return ticks<<22 | uint64(pid)&(1<<22-1)
}

// KernelTable reads this user's processes from /proc. Parent is read from the live parent, so it
// is lost once that exits; the run marker, which every process here shows, stands in for it.
func KernelTable() []runaway.Proc {
	ents, err := os.ReadDir("/proc")
	if err != nil {
		return nil
	}
	uid := uint32(os.Getuid())
	ids, parents := map[int]uint64{}, map[int]int{}
	var out []runaway.Proc
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 1 {
			continue
		}
		fi, err := e.Info()
		if err != nil {
			continue
		}
		if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Uid != uid {
			continue
		}
		f := statFields(pid)
		if len(f) < 22 || f[0] == "Z" || f[0] == "X" {
			continue
		}
		comm, _ := os.ReadFile("/proc/" + e.Name() + "/comm")
		id := lastingID(pid, f)
		ids[pid] = id
		parents[pid], _ = strconv.Atoi(f[1])
		group, _ := strconv.Atoi(f[2])
		tty, _ := strconv.Atoi(f[4])
		out = append(out, runaway.Proc{ID: id, PID: pid, Group: group, Order: id, TTY: max(0, tty), Name: strings.TrimSpace(string(comm))})
	}
	for i := range out {
		out[i].Parent = ids[parents[out[i].PID]]
	}
	return out
}

// TracesDetached reports whether a detached process can be traced to the one that started it:
// here by its marker, which can always be read.
func TracesDetached() bool { return true }

// ProcessID returns the lasting ID of the process that has this PID now, or 0.
func ProcessID(pid int) uint64 {
	f := statFields(pid)
	if len(f) < 22 {
		return 0
	}
	return lastingID(pid, f)
}

// Usage is what a process holds in memory (MB) and has written to disk (bytes).
func Usage(pid int) (memMB float64, written uint64, ok bool) {
	f := statFields(pid)
	if len(f) < 22 {
		return 0, 0, false
	}
	pages, _ := strconv.ParseFloat(f[21], 64)
	b, _ := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/io")
	for _, l := range strings.Split(string(b), "\n") {
		if v, found := strings.CutPrefix(l, "write_bytes: "); found {
			written, _ = strconv.ParseUint(v, 10, 64)
		}
	}
	return pages * pageMB, written, true
}
