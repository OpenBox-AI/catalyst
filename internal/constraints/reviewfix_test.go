package constraints

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/gofrs/flock"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

func sealWith(t *testing.T, sid, root, reason string, at time.Time) {
	t.Helper()
	if _, err := Update(scopeIn(root, sid), func(s *State) error {
		s.ContinueRequestedAt = at
		SetGoal(s, "goal of "+sid)
		AddConstraint(s, "rule of "+sid, SourceExtracted)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	prev := nowFn
	nowFn = func() time.Time { return at }
	defer func() { nowFn = prev }()
	if err := Seal(sc(sid), reason); err != nil {
		t.Fatal(err)
	}
}

// A /clear adopts only a state that ended because of a clear: a session in
// the same repo that just exited (logout, prompt_input_exit, other) is
// another terminal's work, never this one's.
func TestReviewFix_AdoptTakesOnlyClearSeal(t *testing.T) {
	isolate(t)
	now := time.Now()
	sealWith(t, "other-terminal", "/work/x", "logout", now.Add(-time.Second))
	if got, ok := Adopt(scopeIn("/work/x", "new-1"), now); ok {
		t.Fatalf("adopted a logout seal: %+v", got)
	}
	sealWith(t, "exited", "/work/x", "prompt_input_exit", now.Add(-time.Second))
	sealWith(t, "cleared", "/work/x", SealReasonClear, now.Add(-time.Second))
	got, ok := Adopt(scopeIn("/work/x", "new-2"), now)
	if !ok || got.CarriedFrom != "cleared" {
		t.Fatalf("Adopt with one clear seal among exits = %+v %v, want the clear one", got, ok)
	}
	for _, sid := range []string{"other-terminal", "exited"} {
		if s, _ := Load(sc(sid)); s.AdoptedBy != "" {
			t.Errorf("%s was marked adopted by %s", sid, s.AdoptedBy)
		}
	}
	// A harness that never says why a session ended (Codex sends only
	// "other") adopts any seal, under the same exactly-one rule.
	sealWith(t, "codex-ended", "/work/y", "other", now.Add(-time.Second))
	if got, ok := AdoptAnySeal(scopeIn("/work/y", "new-3"), now); !ok || got.CarriedFrom != "codex-ended" {
		t.Fatalf("AdoptAnySeal = %+v %v", got, ok)
	}
}

// A state file that does not parse is moved aside, bytes intact and 0600,
// before an Update replaces it: the constraints in it can still be
// recovered by hand.
func TestReviewFix_CorruptStateIsPreserved(t *testing.T) {
	isolate(t)
	const sid = "sess-rf-corrupt"
	path := statePath(t, sc(sid))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	corrupt := []byte(`{"session_id":"sess-rf-corrupt","constraints":[{"id":"C-1","text":"do not touch` + "\x00")
	if err := os.WriteFile(path, corrupt, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Update(sc(sid), func(s *State) error { s.PromptRevision = 1; return nil }); err != nil {
		t.Fatal(err)
	}
	moved, _ := filepath.Glob(path + ".corrupt-*")
	if len(moved) != 1 {
		t.Fatalf("corrupt copies = %v, want one", moved)
	}
	b, err := os.ReadFile(moved[0])
	if err != nil || !bytes.Equal(b, corrupt) {
		t.Fatalf("corrupt bytes not preserved: %q %v", b, err)
	}
	if fi, err := os.Stat(moved[0]); err == nil && runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600 {
		t.Errorf("corrupt copy mode %v, want 0600", fi.Mode().Perm())
	}
	s, _ := Load(sc(sid))
	if s.PromptRevision != 1 {
		t.Errorf("the update after the move did not land: %+v", s)
	}
	// Nothing in the unreadable file came back, and the loss is recorded so
	// the gate asks the developer to correct it.
	if len(s.Extracted.Constraints) != 0 || s.Recovery == nil || s.Recovery.QuarantinedAs != filepath.Base(moved[0]) {
		t.Errorf("after quarantine: constraints %v, recovery %+v; want none and a recovery naming %s",
			s.Extracted.Constraints, s.Recovery, filepath.Base(moved[0]))
	}
}

// An adoption whose write into the new session fails gives the old state
// back: it stays adoptable rather than marked taken by nobody.
func TestReviewFix_FailedAdoptionReleasesTheOldState(t *testing.T) {
	isolate(t)
	now := time.Now()
	sealWith(t, "old-rel", "/work/r", SealReasonClear, now.Add(-time.Second))
	lockPath := strings.TrimSuffix(statePath(t, scopeIn("/work/r", "new-rel")), ".json") + ".lock"
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o700); err != nil {
		t.Fatal(err)
	}
	held := flock.New(lockPath)
	if ok, err := held.TryLock(); err != nil || !ok {
		t.Fatalf("hold the new session's lock: %v %v", ok, err)
	}
	if _, ok := Adopt(scopeIn("/work/r", "new-rel"), now); ok {
		t.Fatal("adopted while the new session's state could not be written")
	}
	_ = held.Unlock()
	if s, _ := Load(sc("old-rel")); s.AdoptedBy != "" {
		t.Fatalf("old state left marked adopted by %q after a failed adoption", s.AdoptedBy)
	}
}

// A new direction given with `ack drift task` is in the goal even when the
// old goal already fills the goal's length.
func TestReviewFix_DriftTaskKeepsNewDirection(t *testing.T) {
	approvalsigtest.Confirmed(t, false)
	isolate(t)
	ws, fe := driftRepo(t)
	const sid = "rf-task-long"
	goalState(t, sid, ws, loginArea)
	if _, err := Update(sc(sid), func(s *State) error {
		s.Extracted.Goal.Text = strings.Repeat("make the login page match the design ", MaxGoalRunes)[:MaxGoalRunes]
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	driftAttempt(t, sid, []FileChange{fedit(fe, "src/components/pages/login/x.tsx", "y")})
	if !driftAttempt(t, sid, []FileChange{fedit(fe, "src/api/auth.ts", "x")}) {
		t.Fatal("the out-of-area edit was not asked about")
	}
	ackDrift(t, sid, DriftAckTask, "include example-fe/src/api/ in this task")
	if s, _ := Load(sc(sid)); !strings.Contains(s.EffectiveGoal().Text, "include example-fe/src/api/ in this task") {
		t.Fatalf("goal lost the new direction: %q", s.EffectiveGoal().Text)
	}
}

// rgb() values compare by their components, whatever the separators: two
// different colours never normalise alike, and one colour written two ways
// does.
func TestReviewFix_TokenRGBSeparators(t *testing.T) {
	if NormaliseTokenValue("rgb(25 50 0)") == NormaliseTokenValue("rgb(255 0 0)") {
		t.Error("rgb(25 50 0) and rgb(255 0 0) normalise alike")
	}
	for _, v := range []string{"rgb(255, 0, 0)", "rgb(255 0 0)", "RGB( 255 ,0,0 )"} {
		if got, want := NormaliseTokenValue(v), NormaliseTokenValue("rgb(255,0,0)"); got != want {
			t.Errorf("NormaliseTokenValue(%q) = %q, want %q", v, got, want)
		}
	}
	if NormaliseTokenValue("rgb(0 0 0 / 50%)") == NormaliseTokenValue("rgb(0 0 0)") {
		t.Error("an alpha component was dropped")
	}
	if got := NormaliseTokenValue("#ABC"); got != "#aabbcc" {
		t.Errorf("short hex = %q", got)
	}
}

// Of several records for one tier and OS, the one whose versions match
// this build is the evidence, wherever it sorts.
func TestReviewFix_EligibilityPrefersVersionMatch(t *testing.T) {
	cur := humanEnforce(t)
	old := cur
	old.RetrieverVersion = "lex-0"
	recs := []namedRecord{{"a-old.json", old}, {"b-current.json", cur}}
	if e := lookupIn(recs, RuleFamilyComponentReuse, testSelection, CurrentVersions()); e.Verdict != VerdictEnforce || e.Evidence != "b-current.json" {
		t.Fatalf("lookup = %+v, want the matching b-current.json", e)
	}
	if e := lookupIn(recs[:1], RuleFamilyComponentReuse, testSelection, CurrentVersions()); e.Reason != EligVersionMismatch {
		t.Fatalf("only an old record: %+v, want version_mismatch", e)
	}
}
