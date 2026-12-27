//go:build darwin || linux

package sysinfo

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/resources/runaway"
)

func find(t *testing.T, pid int) runaway.Proc {
	t.Helper()
	for _, p := range KernelTable() {
		if p.PID == pid {
			return p
		}
	}
	t.Fatalf("process %d is not in the table", pid)
	return runaway.Proc{}
}

// The table agrees with ps about the processes that both saw.
func TestKernelTableAgreesWithPS(t *testing.T) {
	table := KernelTable()
	out, err := exec.Command("ps", "-xo", "pid=,pgid=").Output()
	if err != nil {
		t.Skip("ps:", err)
	}
	groups := map[int]int{}
	for _, l := range strings.Split(string(out), "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			pid, _ := strconv.Atoi(f[0])
			groups[pid], _ = strconv.Atoi(f[1])
		}
	}
	both, differ := 0, 0
	for _, p := range table {
		if g, ok := groups[p.PID]; ok {
			both++
			if g != p.Group {
				differ++
			}
		}
	}
	if both < len(table)*8/10 || differ > 2 {
		t.Errorf("ps has %d of the %d processes, and %d differ in group", both, len(table), differ)
	}
}

// A child names the process that started it, and on macOS still does after that one exits.
func TestKernelTableKeepsTheParent(t *testing.T) {
	cmd := exec.Command("/bin/sleep", "20")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = cmd.Process.Kill(); _ = cmd.Wait() }()
	child, self := find(t, cmd.Process.Pid), find(t, os.Getpid())
	if child.Parent != self.ID || child.ID == self.ID || child.Order < self.Order {
		t.Errorf("child %+v of %+v", child, self)
	}
	if ProcessID(cmd.Process.Pid) != child.ID {
		t.Error("ProcessID and the table disagree")
	}
	if mem, _, ok := Usage(os.Getpid()); !ok || mem < 1 {
		t.Errorf("own memory %v MB, ok=%v", mem, ok)
	}
}

func TestUsageCountsWhatWasWritten(t *testing.T) {
	_, before, _ := Usage(os.Getpid())
	f, err := os.CreateTemp(t.TempDir(), "w")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.Write(make([]byte, 8<<20)); err != nil {
		t.Fatal(err)
	}
	_ = f.Sync()
	if _, after, ok := Usage(os.Getpid()); !ok || after < before+4<<20 {
		t.Errorf("wrote 8 MB; the count went from %d to %d", before, after)
	}
}

func TestProcInfoReadsTheRunMarker(t *testing.T) {
	cmd := exec.Command(os.Args[0], "-test.run=TestHelperSleeps")
	cmd.Env = append(os.Environ(), "OPENBOX_TEST_SLEEP=1", RunEnv+"=s1.42")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { in.Close(); _ = cmd.Wait() }()
	// Linux can show a process with no environment for a moment after it starts its program.
	info, ok := ReadProcInfo(cmd.Process.Pid)
	for end := time.Now().Add(5 * time.Second); info.Run == "" && time.Now().Before(end); time.Sleep(time.Millisecond) {
		info, ok = ReadProcInfo(cmd.Process.Pid)
	}
	if !ok || info.Run != "s1.42" || info.Env[RunEnv] != "" {
		t.Errorf("run %q (kept for a restart: %q), ok=%v", info.Run, info.Env[RunEnv], ok)
	}
}

// TestHelperSleeps is the process TestProcInfoReadsTheRunMarker starts: it waits for its
// standard input to close.
func TestHelperSleeps(t *testing.T) {
	if os.Getenv("OPENBOX_TEST_SLEEP") == "" {
		t.Skip("a helper")
	}
	_, _ = os.Stdin.Read(make([]byte, 1))
}
