//go:build darwin || linux

package lms

import (
	"context"
	"errors"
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

func compilationProcessPID(t *testing.T, ctx context.Context, path string) int {
	t.Helper()
	for ctx.Err() == nil {
		raw, err := os.ReadFile(path)
		if err == nil {
			pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
			if err == nil && pid > 0 {
				return pid
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("process fixture did not create %s: %v", filepath.Base(path), ctx.Err())
	return 0
}

func compilationProcessStopped(pid int) bool {
	if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
		return true
	}
	// A container's init may defer reaping orphaned grandchildren. A zombie has
	// exited and cannot write; waiting for its PID to disappear would test init.
	raw, err := exec.Command("ps", "-p", strconv.Itoa(pid), "-o", "stat=").Output()
	if err != nil {
		var exit *exec.ExitError
		return errors.As(err, &exit) && exit.ExitCode() == 1
	}
	return strings.HasPrefix(strings.TrimSpace(string(raw)), "Z")
}

func TestCompilationCancellationStopsProviderProcessTree(t *testing.T) {
	for _, provider := range []string{Claude, Codex} {
		t.Run(provider, func(t *testing.T) {
			dir := t.TempDir()
			parentPath, childPath, sleeperPath, latePath := filepath.Join(dir, "parent"), filepath.Join(dir, "child"), filepath.Join(dir, "sleeper"), filepath.Join(dir, "late")
			// The model shell starts a shell which starts a sleeping grandchild. If any
			// part survives cancellation, the child writes late after its wait ends.
			// Quote arguments as separate shell words; paths are all test-owned.
			quote := func(s string) string { return "'" + strings.ReplaceAll(s, "'", "'\\''") + "'" }
			childScript := `sleep 0.35 &
printf '%s\n' "$!" > "$1"
wait
printf 'late\n' > "$2"`
			body := fmt.Sprintf("printf '%%s\\n' \"$$\" > %s\n/bin/sh -c %s fixture %s %s &\nprintf '%%s\\n' \"$!\" > %s\nwait", quote(parentPath), quote(childScript), quote(sleeperPath), quote(latePath), quote(childPath))
			fixtureDir := fixtureCLI(t, provider, body)
			executable, err := binary(provider)
			if err != nil || filepath.Dir(executable) != fixtureDir {
				t.Fatalf("fixture executable: %s, %v", executable, err)
			}
			watchdog, stopWatchdog := context.WithTimeout(t.Context(), 5*time.Second)
			defer stopWatchdog()
			ctx, cancel := BeginCompilation(watchdog)
			defer cancel()
			calls := 0
			started := make(chan int, 1)
			finished := make(chan error, 1)
			go func() {
				finished <- CompilationProposal(ctx, func(attempt context.Context) error {
					calls++
					_, err := executeCLI(attempt, BuiltinPair(provider), &Operation{Name: RuleCompileSchema, Instructions: "Compile the fixture rule", Input: "fixture"}, func(pid int) error { started <- pid; return nil })
					return err
				})
			}()
			var parent int
			select {
			case parent = <-started:
			case err := <-finished:
				t.Fatalf("provider did not launch: %v", err)
			case <-watchdog.Done():
				t.Fatal("provider did not start")
			}
			defer killTree(parent)
			recordedParent := compilationProcessPID(t, watchdog, parentPath)
			child := compilationProcessPID(t, watchdog, childPath)
			sleeper := compilationProcessPID(t, watchdog, sleeperPath)
			if recordedParent != parent {
				t.Fatalf("started PID %d != fixture PID %d", parent, recordedParent)
			}
			if group, err := syscall.Getpgid(parent); err != nil || group != parent {
				t.Fatalf("provider process group %d, pid %d, error %v", group, parent, err)
			}
			cancel()
			select {
			case err := <-finished:
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("cancelled compilation: %v", err)
				}
			case <-watchdog.Done():
				t.Fatal("cancelled provider did not return")
			}
			if calls != 1 {
				t.Fatalf("cancelled provider retried %d times", calls)
			}
			time.Sleep(500 * time.Millisecond)
			for _, pid := range []int{parent, child, sleeper} {
				if !compilationProcessStopped(pid) {
					t.Errorf("provider descendant %d survived cancellation", pid)
				}
			}
			if _, err := os.Stat(latePath); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("descendant performed a late write: %v", err)
			}
		})
	}
}

func TestCompilationProviderUnavailableClassification(t *testing.T) {
	cases := []struct {
		detail, code string
		calls        int
	}{
		{"connection refused", CodeUnavailable, 2},
		{"failed to connect", CodeUnavailable, 2},
		{"network is unreachable", CodeUnavailable, 2},
		{"DNS error", CodeUnavailable, 2},
		{"error sending request", CodeUnavailable, 2},
		{"connection timed out", CodeUnavailable, 2},
		{"service unavailable", CodeUnavailable, 2},
		{"temporarily unavailable", CodeUnavailable, 2},
		{"overloaded_error", CodeUnavailable, 2},
		{"502 bad gateway", CodeUnavailable, 2},
		{"503 service unavailable", CodeUnavailable, 2},
		{"504 gateway timeout", CodeUnavailable, 2},
		{"login required", CodeModelNotReady, 1},
		{"401 unauthorized", CodeModelNotReady, 1},
		{"model_not_found", CodeModelNotReady, 1},
		{"selected model is unavailable", CodeModelNotReady, 1},
		{"unknown option", CodeModelNotReady, 1},
	}
	for _, provider := range []string{Claude, Codex} {
		for _, tc := range cases {
			t.Run(provider+"/"+tc.detail, func(t *testing.T) {
				ctx, _ := fastCompilation(t)
				calls := 0
				err := CompilationProposal(ctx, func(context.Context) error { calls++; return providerError(provider, tc.detail) })
				var failure *Error
				if !errors.As(err, &failure) || failure.Code != tc.code || calls != tc.calls {
					t.Fatalf("classification: error %v, calls %d; want %s, %d", err, calls, tc.code, tc.calls)
				}
			})
		}
	}
}
