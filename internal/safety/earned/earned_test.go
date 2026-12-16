package earned

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
)

func TestMain(m *testing.M) { approvalsigtest.Main(m) }

var day0 = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func baseOf(mode string) Base { return func(string) string { return mode } }

// interruptions records n interruptions of check issued at at.
func interruptions(t *testing.T, dir, check, prefix string, n int, at, now time.Time, base Base) {
	t.Helper()
	for i := range n {
		if _, err := Interrupted(dir, check, fmt.Sprintf("%s-%d", prefix, i), at, now, base); err != nil {
			t.Fatal(err)
		}
	}
}

// marks marks n of the check's interruptions wrong.
func marks(t *testing.T, dir, check, prefix string, n int, at, now time.Time, base Base, confirmed bool) MarkResult {
	t.Helper()
	if confirmed {
		// The developer's confirmation of the step-back, as a CLI verb holds
		// it after its own out-of-band prompt.
		approvalsigtest.Confirmed(t, false)
	}
	var last MarkResult
	for i := range n {
		res, err := Mark(dir, check, fmt.Sprintf("%s-%d", prefix, i), at, now, base)
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Changes) > 0 {
			last = res
		}
	}
	return last
}

// The demotion bar: at least five interruptions marked wrong, and more than a
// fifth of all.
func TestDemotedNeedsFiveWrongAndOverAFifth(t *testing.T) {
	for _, tc := range []struct {
		name string
		t    Tally
		want bool
	}{
		{"four wrong is too few", Tally{Wrong: 4}, false},
		{"five wrong of five", Tally{Wrong: 5}, true},
		{"exactly a fifth is not over", Tally{Wrong: 5, Real: 20}, false},
		{"just over a fifth", Tally{Wrong: 5, Real: 19}, true},
		{"pending interruptions are in the total", Tally{Wrong: 5, Pending: 21}, false},
		{"nothing", Tally{}, false},
	} {
		if got := Demoted(tc.t); got != tc.want {
			t.Errorf("%s: Demoted(%+v) = %v, want %v", tc.name, tc.t, got, tc.want)
		}
	}
}

// An interruption not marked wrong within a week is real; before that it is
// pending, and it counts once however often it is recorded.
func TestAnUnmarkedInterruptionBecomesRealAfterAWeek(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "uploads", "a", 3, day0, day0, baseOf("enforce"))
	interruptions(t, dir, "uploads", "a", 3, day0, day0, baseOf("enforce")) // the same ids again
	s, _ := Load(dir)
	if got := s.Tally("uploads", day0, false); got != (Tally{Pending: 3}) {
		t.Fatalf("a fresh tally = %+v", got)
	}
	if got := s.Tally("uploads", day0.Add(AcceptAfter), false); got != (Tally{Real: 3}) {
		t.Fatalf("a week later = %+v", got)
	}
	if got := s.Tally("uploads", day0.AddDate(0, 0, WindowDays+1), false); got != (Tally{}) {
		t.Fatalf("outside the window = %+v", got)
	}
}

// Five marks demote an enforce check only once the developer confirmed; an
// unconfirmed mark counts and demotes nothing; the demotion is signed.
func TestFiveConfirmedMarksDemoteAndAnUnconfirmedOneDoesNot(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "dangerous_commands", "b", 12, day0, day0, baseOf("enforce"))
	// Marks nobody confirmed count nothing: each is a lasting answer.
	res := marks(t, dir, "dangerous_commands", "b", 5, day0, day0, baseOf("enforce"), false)
	if len(res.Changes) != 0 {
		t.Fatalf("demoted without confirmation: %+v", res.Changes)
	}
	s, _ := Load(dir)
	if s.Tally("dangerous_commands", day0, true).Wrong != 0 || s.DemotionHolds("dangerous_commands", day0) {
		t.Fatalf("5 unconfirmed marks counted: %+v", s.Tally("dangerous_commands", day0, true))
	}
	if r, err := Mark(dir, "dangerous_commands", "b-0", day0, day0, baseOf("enforce")); err != nil || r.Counted || !r.NeedsConfirmation {
		t.Fatalf("an unconfirmed mark = %+v, %v; want not counted and a confirmation needed", r, err)
	}
	// Confirmed, the same marks count and the sixth demotes.
	approvalsigtest.Confirmed(t, false)
	var last MarkResult
	for i := range 6 {
		r, err := Mark(dir, "dangerous_commands", fmt.Sprintf("b-%d", i), day0, day0, baseOf("enforce"))
		if err != nil {
			t.Fatal(err)
		}
		if len(r.Changes) > 0 {
			last = r
		}
	}
	if len(last.Changes) != 1 || last.Changes[0].Kind != Demotion || last.Changes[0].Wrong != 5 || last.Changes[0].Answers != 12 {
		t.Fatalf("confirmed marks: %+v", last)
	}
	s, _ = Load(dir)
	if !s.DemotionHolds("dangerous_commands", day0) || s.Kind("dangerous_commands", "enforce", day0) != Demotion {
		t.Fatalf("the signed demotion does not hold: %+v", s)
	}
}

// Only a valid signature creates a demotion: an edited or unsigned record,
// one for another check, and one with the key unavailable all fall back to the
// preset.
func TestAnUnsignedOrForgedDemotionIsIgnored(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "uploads", "c", 6, day0, day0, baseOf("enforce"))
	marks(t, dir, "uploads", "c", 6, day0, day0, baseOf("enforce"), true)
	s, _ := Load(dir)
	if !s.DemotionHolds("uploads", day0) {
		t.Fatal("setup: no demotion")
	}
	forged := s
	d := forged.Demotions["uploads"]
	d.Wrong = 60
	forged.Demotions = map[string]DemotionRecord{"uploads": d}
	if forged.DemotionHolds("uploads", day0) {
		t.Fatal("an edited demotion still holds")
	}
	unsigned := s
	unsigned.Demotions = map[string]DemotionRecord{"uploads": {At: day0, Wrong: 6, Answers: 6}}
	if unsigned.DemotionHolds("uploads", day0) {
		t.Fatal("an unsigned demotion holds")
	}
	moved := s
	moved.Demotions = map[string]DemotionRecord{"privilege": s.Demotions["uploads"]}
	moved.Events = map[string][]Event{"privilege": s.Events["uploads"]}
	if moved.DemotionHolds("privilege", day0) {
		t.Fatal("a demotion copied to another check holds")
	}
	defer approvalsigtest.Unavailable()()
	if s.DemotionHolds("uploads", day0) {
		t.Fatal("a demotion holds with no key to verify it")
	}
}

// With no signing key, a mark is not counted and demotes nothing.
func TestAMarkWithNoKeyIsNotCounted(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "uploads", "d", 6, day0, day0, baseOf("enforce"))
	restore := approvalsigtest.Unavailable()
	res := marks(t, dir, "uploads", "d", 6, day0, day0, baseOf("enforce"), true)
	restore()
	s, _ := Load(dir)
	if res.Counted || s.Tally("uploads", day0, false).Wrong != 0 || len(s.Demotions) != 0 {
		t.Fatalf("an unsigned mark counted: %+v %+v", res, s)
	}
}

// A mark whose signature does not check counts as pending when marks are
// verified, so a hand-edited "wrong" cannot make a demotion.
func TestAnEditedWrongMarkDoesNotCountWhenVerified(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "uploads", "e", 6, day0, day0, baseOf("enforce"))
	s, _ := Load(dir)
	for i := range s.Events["uploads"] {
		s.Events["uploads"][i].Wrong, s.Events["uploads"][i].Sig = true, "v1.forged"
	}
	if got := s.Tally("uploads", day0, true); got.Wrong != 0 || got.Pending != 6 {
		t.Fatalf("verified tally = %+v", got)
	}
	if got := s.Tally("uploads", day0, false); got.Wrong != 6 {
		t.Fatalf("the unverified tally is what the file says: %+v", got)
	}
}

// A demotion is lifted when the window no longer meets the bar, the lift is
// recorded as a change, the old record is gone, and a later run of wrong marks
// needs a new confirmation.
func TestADemotionIsLiftedWhenTheWindowNoLongerMeetsTheBar(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "uploads", "f", 6, day0, day0, baseOf("enforce"))
	marks(t, dir, "uploads", "f", 6, day0, day0, baseOf("enforce"), true)
	later := day0.AddDate(0, 0, WindowDays+1)
	s, _ := Load(dir)
	if s.DemotionHolds("uploads", later) {
		t.Fatal("the demotion still holds outside the window")
	}
	changes, err := Sync(dir, later, baseOf("enforce"))
	if err != nil || len(changes) != 1 || changes[0].Kind != Lift || changes[0].Check != "uploads" {
		t.Fatalf("sync = %+v %v", changes, err)
	}
	s, _ = Load(dir)
	if len(s.Demotions) != 0 || s.Applied["uploads"] != "" {
		t.Fatalf("the lifted demotion is still there: %+v", s)
	}
	if again, _ := Sync(dir, later, baseOf("enforce")); len(again) != 0 {
		t.Fatalf("a lift recorded twice: %+v", again)
	}
	// A fresh run of marks is a new decision: the earlier confirmation is gone
	// with its process, and this one has none.
	t.Cleanup(approvalsig.SetConfirmer(nil))
	interruptions(t, dir, "uploads", "g", 6, later, later, baseOf("enforce"))
	if res := marks(t, dir, "uploads", "g", 6, later, later, baseOf("enforce"), false); len(res.Changes) != 0 {
		t.Fatalf("the old confirmation revived: %+v", res.Changes)
	}
}

// Dilution also lifts: marks that fall under a fifth once more interruptions
// are accepted.
func TestADemotionIsLiftedWhenAcceptedInterruptionsDiluteTheMarks(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "uploads", "h", 6, day0, day0, baseOf("enforce"))
	marks(t, dir, "uploads", "h", 6, day0, day0, baseOf("enforce"), true)
	later := day0.Add(10 * 24 * time.Hour)
	interruptions(t, dir, "uploads", "i", 30, later, later, baseOf("enforce"))
	s, _ := Load(dir)
	if s.DemotionHolds("uploads", later) {
		t.Fatal("6 wrong of 36 still holds a demotion")
	}
	if len(s.Changes) < 2 || s.Changes[len(s.Changes)-1].Kind != Lift {
		t.Fatalf("the lift was not recorded: %+v", s.Changes)
	}
}

// Measurement never raises a check: a check at monitor stays at monitor
// however many interruptions the developer let stand, and a mark on one asks
// for no step-back.
func TestAMonitorCheckIsNeverPromoted(t *testing.T) {
	dir := t.TempDir()
	issued := day0.AddDate(0, 0, -10)
	interruptions(t, dir, "packages", "j", 300, issued, issued, baseOf("monitor"))
	changes, err := Sync(dir, day0, baseOf("monitor"))
	if err != nil || len(changes) != 0 {
		t.Fatalf("300 accepted interruptions changed the mode: %+v %v", changes, err)
	}
	s, _ := Load(dir)
	if got := s.Tally("packages", day0, true); got.Real != 300 {
		t.Fatalf("setup: tally %+v", got)
	}
	if got := s.Kind("packages", "monitor", day0); got != "" {
		t.Fatalf("a monitor check reads %q", got)
	}
	if would, err := WouldDemote(dir, "packages", "j-0", issued, day0, "monitor"); err != nil || would {
		t.Fatalf("a mark on a monitor check asks for a step-back: %v %v", would, err)
	}
}

// A check an earlier release promoted is back at its own mode after the
// upgrade, and the change is recorded rather than silent.
func TestAPromotionFromAnEarlierReleaseIsWithdrawn(t *testing.T) {
	dir := t.TempDir()
	putFile(t, dir, []byte(`{"version":2,"applied":{"packages":"promoted"},"promotions":{"packages":{"nonce":"n","sig":"s"}}}`))
	changes, err := Sync(dir, day0, baseOf("monitor"))
	if err != nil || len(changes) != 1 || changes[0].Kind != Withdrawal || changes[0].Check != "packages" {
		t.Fatalf("legacy promotion: %+v %v", changes, err)
	}
	s, _ := Load(dir)
	if s.Kind("packages", "monitor", day0) != "" || s.Applied["packages"] != "" {
		t.Fatalf("the legacy promotion still applies: %+v", s.Applied)
	}
	if changes, _ := Sync(dir, day0, baseOf("monitor")); len(changes) != 0 {
		t.Fatalf("the withdrawal was recorded twice: %+v", changes)
	}
}

// A check pinned elsewhere (empty base) is counted but never moved, and the
// answer that is marked twice counts once.
func TestPinnedCheckIsCountedNotMovedAndAMarkCountsOnce(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "sensitive_files", "l", 9, day0, day0, baseOf(""))
	marks(t, dir, "sensitive_files", "l", 9, day0, day0, baseOf(""), true)
	again, err := Mark(dir, "sensitive_files", "l-0", day0, day0, baseOf(""))
	if err != nil || !again.Already {
		t.Fatalf("a second mark: %+v %v", again, err)
	}
	s, _ := Load(dir)
	if got := s.Tally("sensitive_files", day0, true); got.Wrong != 9 || len(s.Demotions) != 0 || len(s.Changes) != 0 {
		t.Fatalf("state = %+v", s)
	}
}

// A change is found by comparing, not by counting the list, so the cap on the
// recorded changes cannot hide one.
func TestAChangeIsReportedEvenWhenTheListIsFull(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "uploads", "m", 6, day0, day0, baseOf("enforce"))
	s, _ := Load(dir)
	for range maxChanges {
		s.Changes = append(s.Changes, Change{Check: "old", Kind: Demotion})
	}
	if err := save(dir, s); err != nil {
		t.Fatal(err)
	}
	res := marks(t, dir, "uploads", "m", 6, day0, day0, baseOf("enforce"), true)
	if len(res.Changes) != 1 || res.Changes[0].Kind != Demotion {
		t.Fatalf("the change was not reported: %+v", res.Changes)
	}
	if s, _ = Load(dir); len(s.Changes) != maxChanges {
		t.Fatalf("the list is %d long", len(s.Changes))
	}
}

// Parallel hooks never lose an interruption: the file is locked.
func TestParallelInterruptionsAreAllKept(t *testing.T) {
	dir := t.TempDir()
	var wg sync.WaitGroup
	for i := range 24 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := Interrupted(dir, "uploads", fmt.Sprintf("p-%d", i), day0, day0, baseOf("enforce")); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if s, _ := Load(dir); len(s.Events["uploads"]) != 24 {
		t.Fatalf("%d of 24 interruptions kept", len(s.Events["uploads"]))
	}
}

// A state that cannot be read is not replaced: a transient read error leaves
// the demotion alone, and a file that does not parse is moved aside.
func TestAnUnreadableStateIsNeverReset(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "uploads", "n", 6, day0, day0, baseOf("enforce"))
	marks(t, dir, "uploads", "n", 6, day0, day0, baseOf("enforce"), true)
	path := filepath.Join(dir, FileName)
	good, _ := os.ReadFile(path)
	// A read error: the path is a directory.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Interrupted(dir, "uploads", "n-x", day0, day0, baseOf("enforce")); err == nil {
		t.Fatal("an unreadable state was written over")
	}
	if fi, err := os.Stat(path); err != nil || !fi.IsDir() {
		t.Fatalf("the state was replaced: %v", err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// A file that does not parse: moved aside, and counting carries on.
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Interrupted(dir, "uploads", "n-y", day0, day0, baseOf("enforce")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".damaged"); err != nil {
		t.Fatalf("the damaged file was not kept: %v", err)
	}
	var s State
	raw, _ := os.ReadFile(path)
	if err := json.Unmarshal(raw, &s); err != nil || len(s.Events["uploads"]) != 1 {
		t.Fatalf("%v %+v", err, s)
	}
	_ = good
}

// A demotion is a weakening, so it is a lasting kind: plain Seal refuses to
// sign it, and the only way to a demotion is the confirm-then-seal point.
func TestADemotionCannotBeSealedByPlainSeal(t *testing.T) {
	if !approvalsig.Lasting(sigDemotion) {
		t.Fatal("the demotion kind is not declared lasting")
	}
	d := DemotionRecord{At: day0, Wrong: 6, Answers: 6}
	if sig, err := approvalsig.Seal(sigDemotion, demotionOf("uploads", d, "", "epoch", 1, "")); err == nil || sig != "" {
		t.Fatalf("plain Seal signed a demotion: %q %v", sig, err)
	}
	// A counted wrong mark is a lasting answer too: plain Seal refuses it.
	if !approvalsig.Lasting(sigWrong) {
		t.Fatal("a wrong mark is not a lasting kind: marks would count with no confirmation")
	}
	if sig, err := approvalsig.Seal(sigWrong, wrongFields("uploads", Event{ID: "x", At: day0}, "")); err == nil || sig != "" {
		t.Fatalf("plain Seal signed a wrong mark: %q %v", sig, err)
	}
}

// With no confirmer (a hook, a process the developer was never asked in) a
// mark counts nothing; with one that confirms the mark but not the step-back,
// the marks count, nothing is demoted, and the result says why.
func TestAMarkThatMeetsTheBarWithoutAConfirmerDemotesNothing(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "uploads", "x", 6, day0, day0, baseOf("enforce"))
	t.Cleanup(approvalsig.SetConfirmer(nil))
	for i := range 6 {
		if res, err := Mark(dir, "uploads", fmt.Sprintf("x-%d", i), day0, day0, baseOf("enforce")); err != nil || res.Counted || !res.NeedsConfirmation {
			t.Fatalf("mark %d with no confirmer = %+v, %v", i, res, err)
		}
	}
	if s, _ := Load(dir); s.Tally("uploads", day0, true).Wrong != 0 {
		t.Fatalf("marks nobody confirmed were counted: %+v", s.Tally("uploads", day0, true))
	}
	confirmMarksOnly(t)
	var res MarkResult
	for i := range 6 {
		var err error
		if res, err = Mark(dir, "uploads", fmt.Sprintf("x-%d", i), day0, day0, baseOf("enforce")); err != nil {
			t.Fatal(err)
		}
	}
	s, _ := Load(dir)
	if len(s.Demotions) != 0 || s.Kind("uploads", "enforce", day0) != "" {
		t.Fatalf("a demotion was made without confirmation: %+v", s.Demotions)
	}
	if s.Tally("uploads", day0, true).Wrong != 6 {
		t.Fatalf("the confirmed marks were not counted: %+v", s.Tally("uploads", day0, true))
	}
	if !res.NeedsConfirmation {
		t.Fatalf("the result does not say a confirmation was needed: %+v", res)
	}
}

// A declined step-back fails the mark that would have made it: the
// developer asked to mark it wrong and step the check back, and said no, so
// the mark is not counted, nothing is demoted, and the stored state is
// exactly as it was.
func TestADeclinedStepBackLeavesTheCountsAndModeUnchanged(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "uploads", "x", 6, day0, day0, baseOf("enforce"))
	var asked struct{ n int }
	t.Cleanup(approvalsig.SetConfirmer(func(kind, summary string) error {
		if kind == sigWrong {
			return nil
		}
		asked.n++
		return approvalsigtest.ErrDeclined
	}))
	i := 0
	for ; i < 6; i++ {
		would, err := WouldDemote(dir, "uploads", fmt.Sprintf("x-%d", i), day0, day0, "enforce")
		if err != nil {
			t.Fatal(err)
		}
		if would {
			break
		}
		if _, err := Mark(dir, "uploads", fmt.Sprintf("x-%d", i), day0, day0, baseOf("enforce")); err != nil {
			t.Fatal(err)
		}
	}
	if i == 6 {
		t.Fatal("no mark met the demotion bar")
	}
	before, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	res, err := Mark(dir, "uploads", fmt.Sprintf("x-%d", i), day0, day0, baseOf("enforce"))
	if !errors.Is(err, approvalsigtest.ErrDeclined) || res.Counted || len(res.Changes) != 0 {
		t.Fatalf("declined mark = %+v, %v; want the decline and nothing counted", res, err)
	}
	if asked.n != 1 {
		t.Fatalf("the step-back was asked %d times, want once", asked.n)
	}
	after, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Fatalf("a declined step-back changed the stored state:\nbefore %s\nafter  %s", before, after)
	}
	s, _ := Load(dir)
	if len(s.Demotions) != 0 || s.Kind("uploads", "enforce", day0) != "" || s.Tally("uploads", day0, true).Wrong != i {
		t.Fatalf("a declined step-back counted the mark or demoted: wrong %d, %+v", s.Tally("uploads", day0, true).Wrong, s.Demotions)
	}
}

// The confirmer is asked about the step-back itself, with the numbers.
func TestTheConfirmerIsAskedAboutTheStepBack(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "uploads", "y", 5, day0, day0, baseOf("enforce"))
	asked := approvalsigtest.Confirmed(t, false)
	for i := range 5 {
		if _, err := Mark(dir, "uploads", fmt.Sprintf("y-%d", i), day0, day0, baseOf("enforce")); err != nil {
			t.Fatal(err)
		}
	}
	seen := asked.Seen()
	if len(seen) != 6 || !strings.HasPrefix(seen[5], sigDemotion+": step uploads back to monitor: 5 of 5") {
		t.Fatalf("the confirmer was asked %q", seen)
	}
}

// confirmMarksOnly installs a confirmer that confirms a counted mark and
// declines to be asked about anything else (a step-back, a withdrawal): the
// developer confirmed the marks, and the process holds no confirmation of
// what they would lower.
func confirmMarksOnly(t testing.TB) {
	t.Helper()
	t.Cleanup(approvalsig.SetConfirmer(func(kind, summary string) error {
		if kind == sigWrong {
			return nil
		}
		return &approvalsig.NeedsConfirmation{Kind: kind, Summary: summary}
	}))
}
