package constraints

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// labelTrace points the trace at a fresh directory and returns a reader of
// the check.label records written there.
func labelTrace(t *testing.T) func() []CheckLabel {
	t.Helper()
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	return func() []CheckLabel {
		t.Helper()
		recs, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == trace.StageCheckLabel })
		if err != nil {
			t.Fatalf("read trace: %v", err)
		}
		var out []CheckLabel
		for _, r := range recs {
			l, ok := CheckLabelOf(r)
			if !ok {
				t.Fatalf("undecodable check.label record: %+v", r)
			}
			out = append(out, l)
		}
		return out
	}
}

func labelState() State {
	return State{Tool: "claude-code", SessionID: "sess-label", ProjectRoot: "/work/repo"}
}

func TestLabelForMapsEveryAnswer(t *testing.T) {
	for answer, want := range map[string]string{
		DriftAckWrong: LabelFalse, DriftAckDecline: LabelReal,
		DriftAckOnce: LabelUnclear, DriftAckException: LabelUnclear, DriftAckTask: LabelUnclear,
		AnswerAllowOnce: LabelUnclear, AnswerAllowAlways: LabelUnclear,
		"": "", "maybe": "",
	} {
		if got := LabelFor(answer); got != want {
			t.Errorf("LabelFor(%q) = %q, want %q", answer, got, want)
		}
	}
}

func TestShapePathKeepsNoMachineLocation(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home directory")
	}
	tmp := t.TempDir()
	for _, c := range []struct{ in, root, want string }{
		{"", "/work/repo", ""},
		{"src/api/auth.ts", "/work/repo", "src/api/auth.ts"},
		{"/work/repo/src/api/auth.ts", "/work/repo", "<CHECKOUT>/src/api/auth.ts"},
		{"/work/repo", "/work/repo", "<CHECKOUT>"},
		{filepath.Join(home, "notes", "plan.md"), "", "<HOME>/notes/plan.md"},
		{filepath.Join(tmp, "scratch.txt"), "", "<TMP>/" + filepath.ToSlash(strings.TrimPrefix(filepath.Join(tmp, "scratch.txt"), filepath.Clean(os.TempDir())+string(filepath.Separator)))},
		{"/opt/elsewhere/config.yaml", "/work/repo", "<OTHER>/config.yaml"},
		{"/work/repository/x.go", "/work/repo", "<OTHER>/x.go"},
	} {
		if got := ShapePath(c.in, c.root); got != c.want {
			t.Errorf("ShapePath(%q, %q) = %q, want %q", c.in, c.root, got, c.want)
		}
	}
}

func TestDriftAnswerTracesOneLabelPerSignal(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	read := labelTrace(t)
	s := labelState()
	pending := DriftResult{ActionKey: "k1", Signals: []DriftSignal{
		{Kind: SignalOutsideArea, Path: "/work/repo/src/api/auth.ts", Dir: "src/api"},
		{Kind: SignalDependencyManifest, Path: "package.json"},
	}, Unavailable: true}
	driftAck(t, &s, DriftAckWrong, "SENTINEL_PROMPT the api client is part of the task", pending)
	got := read()
	want := []CheckLabel{
		{Provider: "claude-code", SessionID: "sess-label", Check: LabelCheckDrift, Rule: SignalOutsideArea, Answer: DriftAckWrong,
			Label: LabelFalse, Grade: "proven", Shape: LabelShape{Path: "<CHECKOUT>/src/api/auth.ts"}},
		{Provider: "claude-code", SessionID: "sess-label", Check: LabelCheckDrift, Rule: SignalDependencyManifest, Answer: DriftAckWrong,
			Label: LabelFalse, Grade: "proven", Shape: LabelShape{Path: "package.json"}},
		{Provider: "claude-code", SessionID: "sess-label", Check: LabelCheckDrift, Rule: SignalUnavailable, Answer: DriftAckWrong,
			Label: LabelFalse, Grade: "unknown"},
	}
	if len(got) != len(want) {
		t.Fatalf("labels = %+v, want %d", got, len(want))
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("label %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

func TestDriftAnswerFormsMapToLabels(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	for form, want := range map[string]string{
		DriftAckDecline: LabelReal, DriftAckOnce: LabelUnclear, DriftAckException: LabelUnclear, DriftAckTask: LabelUnclear,
	} {
		t.Run(form, func(t *testing.T) {
			read := labelTrace(t)
			s := labelState()
			driftAck(t, &s, form, "rework the login page and its tests", DriftResult{ActionKey: "k", Signals: []DriftSignal{{Kind: SignalTestRemoved, Path: "a_test.go"}}})
			got := read()
			if len(got) != 1 || got[0].Label != want || got[0].Answer != form || got[0].Rule != SignalTestRemoved {
				t.Fatalf("labels = %+v, want one %s label", got, want)
			}
		})
	}
}

func TestRefusedDriftTaskTracesNothing(t *testing.T) {
	read := labelTrace(t)
	s := labelState()
	// A task answer that states no task is refused, never applied.
	line := driftAck(t, &s, DriftAckTask, "", DriftResult{ActionKey: "k",
		Signals: []DriftSignal{{Kind: SignalOutsideArea, Path: "x.go", Dir: "."}}})
	if strings.Contains(line, "segment started") || s.Drift.Segment != 0 {
		t.Fatalf("an empty task answer was applied: %q", line)
	}
	if got := read(); len(got) != 0 {
		t.Fatalf("a refused answer was traced: %+v", got)
	}
}

func TestReuseAnswerTracesItsLabel(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	cases := []struct {
		name, result, kind string
		want               *CheckLabel
	}{
		{"wrong on a match", ResultViolation, ReuseAckWrong, &CheckLabel{Label: LabelFalse, Answer: ReuseAckWrong}},
		{"exception on a match", ResultViolation, ReuseAckException, &CheckLabel{Label: LabelUnclear, Answer: ReuseAckException}},
		{"exception on an unchecked action", ResultUnavailable, ReuseAckException,
			&CheckLabel{Label: LabelUnclear, Answer: ReuseAckException, Grade: "unknown"}},
		{"wrong on an unchecked action is refused", ResultUnavailable, ReuseAckWrong, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			read := labelTrace(t)
			s := labelState()
			s.Judged = &JudgedState{Pending: &PendingFinding{ID: "F-1", ConstraintUID: ReuseUID, Result: c.result, Attempt: "a1",
				Matches: []PendingMatch{{Path: "/work/repo/src/components/NewButton.tsx", Fingerprint: "fp", Match: "SENTINEL_FILE export"}}}}
			reuseAck(t, &s, c.kind, "SENTINEL_PROMPT reason")
			got := read()
			if c.want == nil {
				if len(got) != 0 {
					t.Fatalf("refused answer traced: %+v", got)
				}
				return
			}
			want := *c.want
			want.Provider, want.SessionID, want.Check, want.Rule = "claude-code", "sess-label", LabelCheckJudged, ReuseUID
			want.Shape = LabelShape{Path: "<CHECKOUT>/src/components/NewButton.tsx"}
			if len(got) != 1 || got[0] != want {
				t.Fatalf("labels = %+v, want %+v", got, want)
			}
		})
	}
}

func TestEmitCheckLabelDropsWhatCannotBeCounted(t *testing.T) {
	read := labelTrace(t)
	EmitCheckLabel(CheckLabel{Check: LabelCheckSafety, Rule: "r", Answer: "maybe"})
	EmitCheckLabel(CheckLabel{Check: "", Rule: "r", Answer: AnswerAllowOnce})
	EmitCheckLabel(CheckLabel{Check: LabelCheckSafety, Rule: "", Answer: AnswerAllowOnce})
	if got := read(); len(got) != 0 {
		t.Fatalf("uncountable labels traced: %+v", got)
	}
}

// ack C-n wrong on an authored constraint's denial traces one label per
// constraint answered: a false positive on proven evidence, named by the
// constraint, with no reply text in it.
func TestConstraintAckTracesItsLabel(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	read := labelTrace(t)
	w := newDemoWorkspace(t)
	in, ch := w.backendEdit()
	d := decideAndRecord(t, &w.state, ch, NewAttempt("Edit", in, "", "tu-1"))
	if !d.Deny {
		t.Fatal("the backend edit was not denied")
	}
	ackInMemory(t, &w.state, AckWrong, strings.Split(displayIDs(d.Findings), ",")...)
	got := read()
	if len(got) != len(d.Findings) || len(got) == 0 {
		t.Fatalf("labels = %+v, want one per denied constraint (%d)", got, len(d.Findings))
	}
	for _, l := range got {
		if l.Check != LabelCheckConstraint || l.Answer != AckWrong || l.Label != LabelFalse || l.Grade != "proven" || l.Rule == "" {
			t.Errorf("label = %+v", l)
		}
		if strings.Contains(l.Shape.Path, w.root) || strings.Contains(l.Rule, "reason") {
			t.Errorf("label carries a machine path or reply text: %+v", l)
		}
	}
}
