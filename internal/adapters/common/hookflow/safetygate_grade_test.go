package hookflow

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/allow"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestRuntimeATRDenialCannotBeOverriddenByAnOldGrant(t *testing.T) {
	_, dir, repo := safetyHome(t, devconfig.ModeStandalone)
	useRuntimeATRCases(t)
	settingstest.LockAtBlock(t, threatChecks...)
	in := toolCall(repo, "Bash", bashInput("echo color-code-violet"))
	grants := allow.Store{Dir: dir}
	attempt := allow.Attempt{RuleID: runtimeDenyRule, Attempt: constraints.NewAttempt(in.Tool, in.Input, in.Cwd, "").Fingerprint,
		Tool: in.Tool, ProjectRoot: repo}
	entry, err := grants.Decide(in.SessionRef, attempt)
	if err != nil || entry.Outcome != allow.OutcomeBlocked {
		t.Fatalf("seed legacy pending grant: %+v, %v", entry, err)
	}
	if _, err := grants.Apply(in.SessionRef, allow.Reply{ID: entry.ID, Kind: allow.KindOnce}); err != nil {
		t.Fatal(err)
	}
	if denied, output := runSafety(t, in); !denied || !strings.Contains(output, runtimeDenyRule) || strings.Contains(output, "allow S-") {
		t.Fatalf("older approval changed current ATR decision: %v %q", denied, output)
	}
	// The runtime must leave historical pending-state semantics intact.
	entry, err = grants.Decide(in.SessionRef, attempt)
	if err != nil || entry.Outcome != allow.OutcomeAllowedOnce {
		t.Fatalf("ATR consumed legacy grant state: %+v, %v", entry, err)
	}
}

func TestRuntimeATRTracesBaselineAndFinalDecision(t *testing.T) {
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	_, _, repo := safetyHome(t, devconfig.ModeStandalone)
	useRuntimeATRCases(t)
	settingstest.LockAtBlock(t, threatChecks...)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir, Proc: "hook"}))
	in := toolCall(repo, "Bash", bashInput("echo color-code-orchid"))
	in.Activity = NewTraceActivity(in.Provider, "PreToolUse")
	var stdout bytes.Buffer
	if res := SafetyGate(context.Background(), discard(), &stdout, in); !res.Denied {
		t.Fatal("ASK without agent decisions went through")
	}
	rows, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == "safety.atr.verdict" })
	if err != nil || len(rows) != 1 {
		t.Fatalf("verdict trace = %+v %v", rows, err)
	}
	if d := rows[0].Detail; d["baseline"] != "ASK" || d["final"] != "DENY" || d["source"] != "checker_unresolved" {
		t.Fatalf("verdict trace = %+v", rows[0])
	}
}

func TestRuntimeATRDenialJournalIsContentFree(t *testing.T) {
	for _, capture := range []string{"true", "false"} {
		t.Run(capture, func(t *testing.T) {
			_, dir, repo := safetyHome(t, devconfig.ModeStandalone)
			useRuntimeATRCases(t)
			settingstest.LockAtBlock(t, threatChecks...)
			t.Setenv(devconfig.EnvContentCapture, capture)
			if denied, _ := runSafety(t, toolCall(repo, "Bash", bashInput("echo color-code-violet"))); !denied {
				t.Fatal("fixture command did not produce an ATR denial")
			}
			recs := findings(t, dir)
			if len(recs) != 1 || recs[0].Command != "" || recs[0].Safety["rule_id"] != runtimeDenyRule {
				t.Fatalf("findings = %+v", recs)
			}
		})
	}
}
