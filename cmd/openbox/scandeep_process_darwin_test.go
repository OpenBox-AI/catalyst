package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/systemscan"
)

func TestScanSemgrepCancelsChildProcessGroup(t *testing.T) {
	dir := t.TempDir()
	binary := filepath.Join(dir, "scanner")
	writeScanFile(t, binary, "#!/bin/sh\n/bin/sleep 20 &\nprintf '%s' \"$!\" > \"${0%/*}/child.pid\"\nwait\n", 0o700)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan bool, 1)
	go func() {
		_, complete := runLocalSemgrep(ctx, binary, nil, nil,
			[]systemscan.SourceFile{{RelativePath: "fixture.py", Content: []byte("pass\n")}})
		done <- complete
	}()
	waitUntil := func(ready func() bool) bool {
		for until := time.Now().Add(5 * time.Second); time.Now().Before(until); time.Sleep(10 * time.Millisecond) {
			if ready() {
				return true
			}
		}
		return false
	}
	var pid int
	if !waitUntil(func() bool {
		raw, err := os.ReadFile(filepath.Join(dir, "child.pid"))
		if err != nil {
			return false
		}
		pid, _ = strconv.Atoi(strings.TrimSpace(string(raw)))
		return pid > 0
	}) {
		t.Fatal("the scanner fixture did not create a child process")
	}
	cancel()
	select {
	case complete := <-done:
		if complete {
			t.Fatal("the canceled process reported complete structural coverage")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceling the scan did not end the process wait")
	}
	if !waitUntil(func() bool { return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) }) {
		t.Fatal("the scanner child process survived cancellation")
	}
}
