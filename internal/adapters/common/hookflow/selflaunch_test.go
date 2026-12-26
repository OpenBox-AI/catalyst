package hookflow

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/selflaunch/selflaunchtest"
)

// A test program that is not named *.test (`go test -c -o suite.bin`) starts
// no helper copy of itself from any hook launch. Each launch is first counted
// with a stand-in program, which shows the call reaches the launch.
func TestARenamedTestProgramStartsNoHookHelper(t *testing.T) {
	if !selflaunchtest.Renamed(t) {
		selflaunchtest.RunRenamed(t)
		return
	}
	goalEnv(t, true)
	repo := componentRepo(t)
	const standIn = "/opt/openbox/bin/openbox"
	var counter selflaunchtest.Counter
	prevExtract, prevExtractSelf := extractStart, extractSelfOverride
	prevIndex, prevIndexSelf := indexStart, indexSelfOverride
	prevDetached := detachedStart
	t.Cleanup(func() {
		extractStart, extractSelfOverride = prevExtract, prevExtractSelf
		indexStart, indexSelfOverride = prevIndex, prevIndexSelf
		detachedStart = prevDetached
	})
	extractStart, indexStart, detachedStart = counter.Start, counter.Start, counter.Start

	scope := constraints.Scope{Provider: "claude-code", AgentID: "agent-test", Checkout: repo, SessionID: "sess-self"}
	notStarted := 0
	for _, launch := range []struct {
		name string
		run  func(t *testing.T, self string)
	}{
		{"realtime flush", func(t *testing.T, self string) {
			RealtimeTrigger{Spool: Spool{Dir: t.TempDir()}, Provider: "claude-code", Self: self,
				Enabled: func() bool { return true }, Start: counter.Start}.Maybe(discard(), "sess-self")
		}},
		{"spool sweep", func(t *testing.T, self string) {
			spool := Spool{Dir: t.TempDir()}
			if err := spool.Append(ev("sess-self", "evt-1")); err != nil {
				t.Fatal(err)
			}
			Sweeper{Spool: spool, Provider: "claude-code", Self: self, Start: counter.Start}.sweepOnce(discard(), time.Minute)
		}},
		{"goal memory", func(_ *testing.T, self string) {
			extractSelfOverride = self
			spawnLMSChild(discard(), scope, "goal memory", func() { notStarted++ }, "extract")
		}},
		{"component index", func(_ *testing.T, self string) {
			indexSelfOverride = self
			WarmIndex(discard(), "claude-code", repo)
		}},
	} {
		t.Run(launch.name, func(t *testing.T) {
			counter.Launches = 0
			launch.run(t, standIn)
			if counter.Launches != 1 {
				t.Fatalf("a stand-in program was launched %d times, want 1", counter.Launches)
			}
			counter.Launches = 0
			launch.run(t, "")
			if counter.Launches != 0 {
				t.Errorf("the test program launched itself %d times, want 0", counter.Launches)
			}
		})
	}
	// Only the stand-in, whose start failed, reports a helper that never ran.
	if notStarted != 1 {
		t.Errorf("reported %d helpers that did not start, want 1", notStarted)
	}

	// SpawnDetached takes no stand-in program.
	counter.Launches = 0
	if SpawnDetached(discard(), "snapshot prune", filepath.Join(t.TempDir(), "lock"), time.Hour, "safety", "snapshots-prune") || counter.Launches != 0 {
		t.Errorf("the test program launched itself detached %d times, want 0", counter.Launches)
	}
}
