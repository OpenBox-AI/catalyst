//go:build !windows

package testrun

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestRealRunnersCancelAndTimeoutTheirWorkers(t *testing.T) {
	for _, runner := range []string{"go", "vitest"} {
		for _, state := range []string{"cancelled", "timed_out"} {
			t.Run(runner+"/"+state, func(t *testing.T) {
				marker := filepath.Join(t.TempDir(), "worker.pid")
				var o Options
				if runner == "go" {
					o = goOptions(t, fmt.Sprintf(`package runfixture
import("testing";"os";"os/exec";"strconv";"time")
func TestWorker(t *testing.T){time.Sleep(time.Hour)}
func TestSpawn(t *testing.T){cmd:=exec.Command(os.Args[0],"-test.run=TestWorker");if err:=cmd.Start();err!=nil{t.Fatal(err)};if err:=os.WriteFile(%q,[]byte(strconv.Itoa(cmd.Process.Pid)),0600);err!=nil{t.Fatal(err)};time.Sleep(time.Hour)}`, marker))
					o.Args = []string{"go", "test", ".", "-run", "TestSpawn"}
				} else {
					o = vitestOptions(t, fmt.Sprintf(`import {spawn} from 'node:child_process';import {writeFileSync} from 'node:fs';test('spawn',async()=>{const child=spawn(process.execPath,['-e','setInterval(()=>{},1000)'],{stdio:'ignore'});writeFileSync(%q,String(child.pid));await new Promise(()=>{})})`, marker))
					o.Timeout = 3 * time.Second
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				type answer struct {
					result Result
					err    error
				}
				done := make(chan answer, 1)
				go func() { got, err := Run(ctx, o); done <- answer{got, err} }()
				deadline := time.NewTimer(o.Timeout + 5*time.Second)
				defer deadline.Stop()
				pid := 0
				for pid == 0 {
					select {
					case got := <-done:
						t.Fatalf("runner ended before worker start: state=%s err=%v", got.result.Process.State, got.err)
					case <-deadline.C:
						t.Fatal("worker did not start")
					case <-time.After(20 * time.Millisecond):
						if raw, err := os.ReadFile(marker); err == nil {
							pid, _ = strconv.Atoi(string(raw))
						}
					}
				}
				defer syscall.Kill(pid, syscall.SIGKILL)
				if state == "cancelled" {
					cancel()
				}
				select {
				case got := <-done:
					if got.err != nil || got.result.Process.State != state || got.result.Tests.State != "unknown" {
						t.Fatalf("state=%s tests=%s err=%v", got.result.Process.State, got.result.Tests.State, got.err)
					}
				case <-deadline.C:
					t.Fatal("supervisor did not finish")
				}
				for until := time.Now().Add(2 * time.Second); ; time.Sleep(20 * time.Millisecond) {
					out, err := exec.Command("/bin/ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
					if err != nil || strings.TrimSpace(string(out)) == "" || strings.HasPrefix(strings.TrimSpace(string(out)), "Z") {
						break
					}
					if time.Now().After(until) {
						t.Fatal("supervised worker remains running")
					}
				}
			})
		}
	}
}

func TestNonregularEvidenceFilesAreRejectedBeforeOpen(t *testing.T) {
	for _, read := range []string{"input", "report", "executable"} {
		t.Run(read, func(t *testing.T) {
			dir, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "pipe")
			if err := syscall.Mkfifo(path, 0600); err != nil {
				t.Fatal(err)
			}
			// A nonblocking read/write descriptor lets a mistakenly blocking open
			// finish eventually, so the regression test cannot orphan a goroutine.
			fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_NONBLOCK, 0600)
			if err != nil {
				t.Fatal(err)
			}
			closed := make(chan struct{})
			go func() { time.Sleep(300 * time.Millisecond); _ = syscall.Close(fd); close(closed) }()
			start := time.Now()
			switch read {
			case "input":
				_, _, err = readInput(context.Background(), dir, "pipe")
			case "report":
				_, err = readBounded(path, MaxReportBytes)
			case "executable":
				_, err = fileIdentity(path, "go")
			}
			elapsed := time.Since(start)
			<-closed
			if err == nil || elapsed >= 250*time.Millisecond {
				t.Fatalf("nonregular %s not refused before open: elapsed=%v err=%v", read, elapsed, err)
			}
		})
	}
}
