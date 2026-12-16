package constraints

import (
	"fmt"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestToolAttemptBudgetCountsReservationsAboveLegacyLimit(t *testing.T) {
	isolate(t)
	root, fe := driftRepo(t)
	const sid = "tool-budget"
	goalState(t, sid, root)
	cfg := DriftConfig{MaxFiles: 502}
	changes := make([]FileChange, 501)
	for i := range changes {
		changes[i] = fedit(fe, fmt.Sprintf("src/file-%03d.txt", i))
	}
	if _, err := Update(sc(sid), func(s *State) error {
		a, err := ProposeToolAttempt(s, "first", "first-owner", "first-input")
		if err != nil {
			return err
		}
		ReserveDriftEffects(s, &a, EvaluateDrift(*s, changes, cfg), false)
		PutToolAttempt(s, "first", a)
		ObserveToolAttempt(s, "first", a.Fingerprint, false, slices.Clone(a.Paths), true, time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := Update(sc(sid), func(s *State) error {
		if n := len(s.Drift.FilesInSegment); n != 501 {
			t.Fatalf("confirmed paths after reload = %d", n)
		}
		a, err := ProposeToolAttempt(s, "second", "second-owner", "second-input")
		if err != nil {
			return err
		}
		atLimit := EvaluateDrift(*s, []FileChange{fedit(fe, "src/last.txt")}, cfg)
		if atLimit.Asks() {
			t.Fatalf("exact budget refused at threshold: %+v", atLimit)
		}
		ReserveDriftEffects(s, &a, atLimit, false)
		PutToolAttempt(s, "second", a)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s, err := Load(sc(sid))
	if err != nil {
		t.Fatal(err)
	}
	change := []FileChange{fedit(fe, "src/over.txt")}
	r := EvaluateDrift(s, change, cfg)
	if r.FileCount != 503 || !slices.Contains(r.Kinds(), SignalFileCount) || r.Unavailable {
		t.Fatalf("reserved path ignored after reload: %+v", r)
	}
	trace := EvaluateDrift(s, change, DriftConfig{})
	if trace.FileCount != 503 || trace.Asks() {
		t.Fatalf("default breadth changed the action: %+v", trace)
	}
}

func TestToolAttemptRefusalReleasesOnlyItsGrantAndProposedPaths(t *testing.T) {
	now := time.Now().UTC()
	s := State{}
	c := signed(t, s, DriftConfirmation{Scope: ScopeOnce, ActionKey: "signed-action", At: now})
	s.Drift.Confirmations = []DriftConfirmation{c}
	a, _ := ProposeToolAttempt(&s, "denied", "owner", "fingerprint")
	// The developer's answer for this exact call is kept for the session:
	// a proposal never claims it.
	if !HasDriftOnce(s, c.ActionKey) {
		t.Fatal("proposal claimed the grant")
	}
	p := filepath.Join(t.TempDir(), "not-executed")
	ReserveDriftEffects(&s, &a, DriftResult{Files: []string{p}, Defer: []string{p}}, false)
	PutToolAttempt(&s, "denied", a)
	b, _ := ProposeToolAttempt(&s, "other", "another-owner", "different-fingerprint")
	b.Paths = []string{filepath.Join(t.TempDir(), "other")}
	PutToolAttempt(&s, "other", b)
	SettleToolResponse(&s, "denied", "different-owner", "fingerprint", AttemptRefused, now)
	if _, ok := s.ToolAttempts["denied"]; !ok {
		t.Fatal("unrelated hook released the reservation")
	}
	SettleToolResponse(&s, "denied", "owner", "fingerprint", AttemptRefused, now)
	if len(s.ToolAttempts) != 1 || s.ToolAttempts["other"].Fingerprint != b.Fingerprint ||
		len(s.Drift.FilesInSegment) != 0 || len(s.Drift.Deferred) != 0 || !HasDriftOnce(s, c.ActionKey) {
		t.Fatalf("refusal discarded another delta or lost its grant: %+v", s)
	}
	ObserveToolAttempt(&s, "denied", a.Fingerprint, false, []string{p}, true, now)
	if len(s.Drift.FilesInSegment) != 0 {
		t.Fatal("late contradictory result changed state after a known refusal")
	}
}

func TestToolAttemptProviderFailureLeavesUnprovedRenameSource(t *testing.T) {
	isolate(t)
	root, fe := driftRepo(t)
	const sid = "tool-terminal"
	goalState(t, sid, root)
	from, to := filepath.Join(fe, "from.txt"), filepath.Join(fe, "to.txt")
	if _, err := Update(sc(sid), func(s *State) error {
		a, err := ProposeToolAttempt(s, "id", "owner", "input")
		if err != nil {
			return err
		}
		c := FileChange{Path: to, CanonicalPath: to, OldCanonicalPath: from, Op: OpRename, Coverage: CoverageFull}
		d := EvaluateDrift(*s, []FileChange{c, c}, DriftConfig{MaxFiles: 2})
		if len(d.Files) != 2 {
			t.Fatalf("rename and alias accounting = %+v", d.Files)
		}
		ReserveDriftEffects(s, &a, d, false)
		PutToolAttempt(s, "id", a)
		now := time.Now()
		ObserveToolAttempt(s, "id", "different-input", false, []string{from, to}, true, now)
		ObserveToolAttempt(s, "id", "input", false, []string{to}, false, now)
		SettleToolResponse(s, "id", "owner", "input", AttemptRefused, now)
		ObserveToolAttempt(s, "id", "input", true, nil, false, now)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	s, err := Load(sc(sid))
	if err != nil {
		t.Fatal(err)
	}
	a := s.ToolAttempts["id"]
	if a.Phase != AttemptUnresolved || !slices.Equal(a.Paths, []string{from}) ||
		!slices.Equal(s.Drift.FilesInSegment, []string{to}) {
		t.Fatalf("partial failure or misordered refusal discarded effects: attempt=%+v files=%v", a, s.Drift.FilesInSegment)
	}
}

func TestToolAttemptConcurrentAdmission(t *testing.T) {
	isolate(t)
	root, fe := driftRepo(t)
	const sid = "tool-concurrent"
	goalState(t, sid, root)
	start := make(chan struct{})
	type result struct {
		admitted bool
		err      error
	}
	got := make(chan result, 2)
	for _, name := range []string{"first", "second"} {
		go func() {
			<-start
			admitted := false
			_, err := Update(sc(sid), func(s *State) error {
				r := EvaluateDrift(*s, []FileChange{fedit(fe, name+".txt")}, DriftConfig{MaxFiles: 1})
				if r.Asks() {
					return nil
				}
				a, err := ProposeToolAttempt(s, name, name+"-owner", name+"-fingerprint")
				if err != nil {
					return err
				}
				ReserveDriftEffects(s, &a, r, r.Unavailable)
				PutToolAttempt(s, name, a)
				admitted = true
				return nil
			})
			got <- result{admitted, err}
		}()
	}
	close(start)
	admitted := 0
	for range 2 {
		r := <-got
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.admitted {
			admitted++
		}
	}
	if admitted != 1 {
		t.Fatalf("%d calls were admitted against a 1-file budget", admitted)
	}
}

func TestToolAttemptHistoryBoundKeepsUnresolvedAcrossGC(t *testing.T) {
	isolate(t)
	root, fe := driftRepo(t)
	const sid = "tool-history"
	s := goalState(t, sid, root)
	path := filepath.Join(fe, "unknown.txt")
	if _, err := Update(sc(sid), func(st *State) error {
		owner, fp := "old-owner", "old-fingerprint"
		pending, err := ProposeToolAttempt(st, "in-flight", owner, fp)
		if err != nil {
			return err
		}
		ReserveDriftEffects(st, &pending, DriftResult{Files: []string{path}}, false)
		PutToolAttempt(st, "in-flight", pending)
		for i := 0; i <= maxTerminalToolAttempts; i++ {
			retireToolAttempt(st, fmt.Sprintf("%064x", i))
		}
		if _, err := ProposeToolAttempt(st, "new", "new-owner", "new-fingerprint"); err == nil {
			t.Error("terminal-history exhaustion allowed an unprovable admission")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	GC(s.Tool, time.Now().Add(8*24*time.Hour))
	st, err := Load(sc(sid))
	if err != nil {
		t.Fatal(err)
	}
	if len(st.TerminalToolAttempts) != maxTerminalToolAttempts || !st.ToolAttemptHistoryGap ||
		!slices.Equal(st.ToolAttempts["in-flight"].Paths, []string{path}) {
		t.Fatal("storage pressure or GC dropped unresolved scope")
	}
}

func TestToolAttemptLateResultKeepsItsOriginalSegment(t *testing.T) {
	now := time.Now()
	path := filepath.Join(t.TempDir(), "old.txt")
	st := State{}
	a, _ := ProposeToolAttempt(&st, "old", "owner", "fingerprint")
	ReserveDriftEffects(&st, &a, DriftResult{Files: []string{path}, Defer: []string{path}}, false)
	PutToolAttempt(&st, "old", a)
	st.Extracted.Goal.Revision++
	OnGoalOp(&st, lms.GoalReplace, a.Revision)
	ObserveToolAttempt(&st, "old", a.Fingerprint, false, []string{path}, true, now)
	if len(st.Drift.FilesInSegment) != 0 || len(st.Drift.Deferred) != 0 {
		t.Fatalf("a late result changed the new goal's segment: %+v", st.Drift)
	}
}
