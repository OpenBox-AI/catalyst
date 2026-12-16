package hookflow

import (
	"bytes"
	"encoding/json"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const subagentGoal = "rework the OpenBox login page"

func subagentScope(sid string) constraints.Scope {
	return constraints.Scope{Provider: "claude-code", AgentID: "agent-test", Checkout: "/work/obx", SessionID: sid}
}

// seedSubagentSession gives the session a goal and one constraint, and
// leaves a re-tell owed to the parent.
func seedSubagentSession(t *testing.T, scope constraints.Scope) constraints.State {
	t.Helper()
	rev, err := constraints.QueuePrompt(scope, "Rework the OpenBox login page. Do not change example-backend.")
	if err != nil {
		t.Fatal(err)
	}
	if !constraints.ApplyExtraction(scope, rev, lms.ExtractResult{
		Revision: rev, Op: lms.GoalReplace, Goal: subagentGoal, NewConstraints: []string{"do not change example-backend"},
	}) {
		t.Fatal("seed extraction not applied")
	}
	st, err := constraints.Update(scope, func(s *constraints.State) error {
		s.InjectionPending = true
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// timelineTrace points the local trace every process writes (always on;
// the opt-in model journal stays off) at a scratch directory and returns a
// reader of what was written there.
func timelineTrace(t *testing.T) func() []trace.Record {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	return func() []trace.Record {
		recs, _, err := trace.Read(dir, nil)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return recs
	}
}

func retoldRecords(recs []trace.Record) []trace.Record {
	var out []trace.Record
	for _, r := range recs {
		if r.Stage == "lms.goal.retold" {
			out = append(out, r)
		}
	}
	return out
}

// A subagent starts with the session's goal and constraints: the same block
// SessionStart re-tells, as the subagent's additional context.
func TestSubagentStartCarriesTheRenderedBlock(t *testing.T) {
	goalEnv(t, true)
	scope := subagentScope("sess-sub")
	st := seedSubagentSession(t, scope)

	var out bytes.Buffer
	if !SubagentGoalHooks(log.New(&bytes.Buffer{}, "", 0), "SubagentStart", GoalEvent{Scope: scope}, &out) {
		t.Fatal("SubagentGoalHooks reported nothing written")
	}
	var want bytes.Buffer
	if err := WriteContext(&want, "SubagentStart", constraints.Render(st), ""); err != nil {
		t.Fatal(err)
	}
	if out.String() != want.String() {
		t.Fatalf("stdout = %q\nwant     %q", out.String(), want.String())
	}
	for _, s := range []string{subagentGoal, "C-1", "do not change example-backend"} {
		if !strings.Contains(out.String(), s) {
			t.Errorf("block lacks %q: %s", s, out.String())
		}
	}
}

// Telling a subagent does not tell the parent: a re-tell the parent is owed
// stays owed, and the parent's delivered revision does not move.
func TestSubagentStartLeavesTheParentsReTellOwed(t *testing.T) {
	goalEnv(t, true)
	scope := subagentScope("sess-sub-owed")
	before := seedSubagentSession(t, scope)

	SubagentGoalHooks(log.New(&bytes.Buffer{}, "", 0), "SubagentStart", GoalEvent{Scope: scope}, &bytes.Buffer{})
	after, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	if !after.InjectionPending || after.InjectedRevision != before.InjectedRevision {
		t.Fatalf("parent bookkeeping changed: pending %v injected %d (was %d)", after.InjectionPending, after.InjectedRevision, before.InjectedRevision)
	}
}

func TestSubagentStartWithoutGoalOrConstraintsWritesNothing(t *testing.T) {
	goalEnv(t, true)
	records := timelineTrace(t)
	var out bytes.Buffer
	if SubagentGoalHooks(log.New(&bytes.Buffer{}, "", 0), "SubagentStart", GoalEvent{Scope: subagentScope("sess-sub-empty")}, &out) || out.Len() != 0 {
		t.Fatalf("wrote %q for a session with no goal or constraints", out.String())
	}
	if got := retoldRecords(records()); len(got) != 0 {
		t.Fatalf("traced a re-tell that never happened: %+v", got)
	}
}

func TestSubagentStartWithLocalConstraintsOffWritesNothing(t *testing.T) {
	goalEnv(t, true)
	scope := subagentScope("sess-sub-off")
	seedSubagentSession(t, scope)
	goalEnv(t, false)
	var out bytes.Buffer
	if SubagentGoalHooks(log.New(&bytes.Buffer{}, "", 0), "SubagentStart", GoalEvent{Scope: scope}, &out) || out.Len() != 0 {
		t.Fatalf("wrote %q with local constraints off", out.String())
	}
}

// The local timeline records that the goal was re-told and on which hook,
// and never the goal or constraint text.
func TestSubagentStartTracesTheReTellByHookOnly(t *testing.T) {
	goalEnv(t, true)
	records := timelineTrace(t)
	scope := subagentScope("sess-sub-trace")
	seedSubagentSession(t, scope)

	SubagentGoalHooks(log.New(&bytes.Buffer{}, "", 0), "SubagentStart", GoalEvent{Scope: scope}, &bytes.Buffer{})
	got := retoldRecords(records())
	if len(got) != 1 {
		t.Fatalf("%d re-told records, want 1: %+v", len(got), got)
	}
	r := got[0]
	if r.Summary != "hook=SubagentStart" || r.SessionID != scope.SessionID || r.Provider != scope.Provider {
		t.Fatalf("record = %+v", r)
	}
	b, _ := json.Marshal(r)
	for _, leak := range []string{subagentGoal, "example-backend"} {
		if strings.Contains(string(b), leak) {
			t.Fatalf("trace carries session text %q: %s", leak, b)
		}
	}
}

// A compaction re-tell is traced with its hook and source and no session
// text; other SessionStart sources, and a compaction with nothing to re-tell,
// add no record.
func TestCompactionReTellIsTracedByHookAndSourceOnly(t *testing.T) {
	goalEnv(t, true)
	records := timelineTrace(t)
	logger := log.New(&bytes.Buffer{}, "", 0)
	scope := subagentScope("sess-compact-trace")
	seedSubagentSession(t, scope)

	LifecycleGoalHooks(logger, "SessionStart", GoalEvent{Scope: scope, Source: "startup"}, time.Now(), &bytes.Buffer{})
	LifecycleGoalHooks(logger, "SessionStart", GoalEvent{Scope: subagentScope("sess-compact-empty"), Source: "compact"}, time.Now(), &bytes.Buffer{})
	if got := retoldRecords(records()); len(got) != 0 {
		t.Fatalf("traced a re-tell for startup or an empty session: %+v", got)
	}

	var out bytes.Buffer
	LifecycleGoalHooks(logger, "SessionStart", GoalEvent{Scope: scope, Source: "compact"}, time.Now(), &out)
	if !strings.Contains(out.String(), subagentGoal) {
		t.Fatalf("compaction did not re-tell the goal: %q", out.String())
	}
	got := retoldRecords(records())
	if len(got) != 1 {
		t.Fatalf("%d re-told records, want 1: %+v", len(got), got)
	}
	r := got[0]
	if r.Summary != "hook=SessionStart source=compact" || r.SessionID != scope.SessionID || r.Provider != scope.Provider {
		t.Fatalf("record = %+v", r)
	}
	b, _ := json.Marshal(r)
	for _, leak := range []string{subagentGoal, "example-backend"} {
		if strings.Contains(string(b), leak) {
			t.Fatalf("trace carries session text %q: %s", leak, b)
		}
	}
}
