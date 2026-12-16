package main

import (
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/cli/laneservice"
)

func TestScannerStartupReadiness(t *testing.T) {
	for _, tc := range []struct {
		name         string
		after        time.Duration
		report, want string
	}{
		{"slow", 15 * time.Second, "", ""},
		{"crashed", 2 * time.Second, "\truns = 1\n\tlast exit reason = SIGNAL_9\n", "SIGNAL_9"},
		{"crash loop", 2 * time.Second, "\tstate = spawn scheduled\n\truns = 1\n\tlast exit code = 1\n", "exit code 1"},
		{"rejected", 0, "\truns = 1\n\tlast exit reason = OS_REASON_CODESIGNING\n", "code signature"},
		{"stalled", time.Minute, "", "still starting after 1m0s"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newLaneHarness(t)
			a, _, _ := testApp(map[string]string{"HOME": h.home})
			socket := filepath.Join(h.home, "scanner.sock")
			spec := laneservice.Scanner(socket, filepath.Join(h.home, "safety"), false)
			original := laneStartupExit
			t.Cleanup(func() { laneStartupExit = original })
			synctest.Test(t, func(t *testing.T) {
				start := time.Now()
				laneStartupExit = func(id laneIdentity, deadline time.Time) error {
					report := "\tpid = 42\n\truns = 1\n"
					if tc.report != "" && time.Since(start) >= tc.after {
						report = tc.report
					}
					job, err := readLaunchAgentJobWith(func(string, ...string) (string, error) { return "\tpath = unit\n\tprogram = binary\n" + report, nil }, "job")
					if err != nil {
						t.Fatal(err)
					}
					return launchAgentStartupExit(job)
				}
				waitForScannerFn = func(id laneIdentity, socket string, ceiling time.Duration) error {
					if id.unitPath == "" || ceiling != time.Minute {
						t.Fatalf("wait missing unit or budget: %+v %v", id, ceiling)
					}
					return waitForLaneReady(id, func(time.Duration) error {
						if tc.want == "" && time.Since(start) >= tc.after {
							return nil
						}
						return errors.New("socket unavailable")
					}, ceiling)
				}
				_, err := a.installScanner(spec, socket)
				if elapsed := time.Since(start); elapsed < tc.after || elapsed > tc.after+250*time.Millisecond {
					t.Fatalf("wait took %v, expected %v: %v", elapsed, tc.after, err)
				}
				if tc.want == "" {
					if err != nil {
						t.Fatal(err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), tc.want) || !strings.Contains(err.Error(), spec.LogPath(h.home)) {
					t.Fatalf("failure lost reason or log: %v", err)
				}
				if h.units[spec.UnitPath(runtime.GOOS, h.home)] {
					t.Error("failed unit retained")
				}
			})
		})
	}
}

func TestLaunchAgentStillStarting(t *testing.T) {
	for _, job := range []launchAgentJob{{}, {state: "spawn scheduled"}, {state: "starting", runs: 1}, {pid: 42, runs: 2, lastExit: "OS_REASON_CODESIGNING"}} {
		if err := launchAgentStartupExit(job); err != nil {
			t.Errorf("%+v: %v", job, err)
		}
	}
}
