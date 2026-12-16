package hookflow

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/earned"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// A safety check's block or question is one interruption in its check's
// tally, counted once; a note, another check's outcome and a rule the
// catalogue does not name are not.
func TestMeasureInterruptionCountsABlockOnceAndNotANote(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".openbox")
	t.Setenv(devconfig.EnvHome, home)
	cat, err := builtin.Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	rule := cat.Rules[0]
	now := time.Now()
	occ := func(id, check, ruleID, action string) constraints.CheckOccurrence {
		return constraints.CheckOccurrence{ID: id, Check: check, Rule: ruleID, Action: action, Stage: "pre_tool"}
	}
	MeasureInterruption(occ("b1", constraints.LabelCheckSafety, rule.ID, "block"), now)
	MeasureInterruption(occ("b1", constraints.LabelCheckSafety, rule.ID, "block"), now) // a retry
	MeasureInterruption(occ("a1", constraints.LabelCheckSafety, rule.ID, "ask"), now)
	MeasureInterruption(occ("n1", constraints.LabelCheckSafety, rule.ID, "note"), now)
	MeasureInterruption(occ("d1", constraints.LabelCheckDrift, "outside_area", "block"), now)
	MeasureInterruption(occ("x1", constraints.LabelCheckSafety, "openbox.no/such-rule", "block"), now)
	st, err := earned.Load(store.Dir(home))
	if err != nil {
		t.Fatal(err)
	}
	if got := st.Tally(rule.Check, now, false); got.Answers() != 2 {
		t.Fatalf("tally = %+v, want the block once and the question", got)
	}
	if len(st.Events) != 1 {
		t.Fatalf("other checks were measured: %v", st.Checks())
	}
}

// An interruption that could not be counted (the measurement's directory
// cannot be used) leaves a content-free trace record saying so, with a reason
// that names no path, so a check's tally is never short in silence.
func TestAnInterruptionThatCannotBeCountedIsTraced(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".openbox")
	t.Setenv(devconfig.EnvHome, home)
	cat, err := builtin.Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	rule := cat.Rules[0]
	// A file where the safety directory should be.
	if err := os.MkdirAll(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(store.Dir(home), []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir, Proc: "hook"}))
	MeasureInterruption(constraints.CheckOccurrence{ID: "b1", Check: constraints.LabelCheckSafety, Rule: rule.ID, Action: "block", Stage: "pre_tool", Provider: "claude-code", SessionID: "s1"}, time.Now())
	recs, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == trace.StageCheckMode })
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || recs[0].Outcome != "not_measured" {
		t.Fatalf("trace records = %+v, want one not_measured", recs)
	}
	if strings.Contains(recs[0].Summary, home) || recs[0].Detail["rule"] != rule.ID {
		t.Fatalf("the record leaks a path or lacks the rule: %+v", recs[0])
	}
}

// failingAdvance is a generation store that reads and cannot be written.
type failingAdvance struct{ inner weakening.Store }

func (f failingAdvance) Read() (weakening.Doc, error) { return f.inner.Read() }
func (f failingAdvance) Advance(string, []string) (weakening.Doc, error) {
	return nil, errors.New("the store refused the step")
}

// A step-back that ended but whose lift the generation store refused is said in
// the trace, once, as lift_pending: the check is not left stepped back, or an
// earlier copy of earned.json left unrefused, without anything saying so.
func TestARefusedLiftIsTraced(t *testing.T) {
	home := filepath.Join(t.TempDir(), ".openbox")
	t.Setenv(devconfig.EnvHome, home)
	t.Cleanup(approvalsigtest.Use())
	cat, err := builtin.Catalogue()
	if err != nil {
		t.Fatal(err)
	}
	rule := cat.Rules[0]
	dir := store.Dir(home)
	path := filepath.Join(t.TempDir(), "gens.json")
	good := weakening.FileStore{Path: func() (string, error) { return path, nil }}
	restore := weakening.SetStore(good)
	defer func() { restore() }()

	start := time.Now().Add(-10 * 24 * time.Hour)
	base := func(string) string { return "enforce" }
	for i := range 12 {
		if _, err := earned.Interrupted(dir, rule.Check, fmt.Sprintf("a-%d", i), start, start, base); err != nil {
			t.Fatal(err)
		}
	}
	approvalsigtest.Confirmed(t, false)
	for i := range 6 {
		if _, err := earned.Mark(dir, rule.Check, fmt.Sprintf("a-%d", i), start, start, base); err != nil {
			t.Fatal(err)
		}
	}
	if st, _ := earned.Load(dir); !st.DemotionHolds(rule.Check, start) {
		t.Fatal("setup: the demotion does not hold")
	}

	restore()
	restore = weakening.SetStore(failingAdvance{inner: good})
	tr := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: tr, Proc: "hook"}))
	now := time.Now()
	for i := range 40 {
		MeasureInterruption(constraints.CheckOccurrence{ID: fmt.Sprintf("n-%d", i), Check: constraints.LabelCheckSafety, Rule: rule.ID, Action: "block", Stage: "pre_tool", Provider: "claude-code", SessionID: "s1"}, now)
	}
	recs, _, err := trace.Read(tr, func(r trace.Record) bool { return r.Stage == trace.StageCheckMode && r.Outcome == earned.LiftPending })
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 1 || !strings.Contains(recs[0].Summary, rule.Check) {
		t.Fatalf("trace records of a refused lift = %+v, want exactly one naming %s", recs, rule.Check)
	}
}
