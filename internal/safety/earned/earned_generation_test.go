package earned

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/weakening"
)

// memStore is a generation store the agent cannot reach, as the Keychain item
// or the Windows service is: a copy of earned.json written back does not
// reach it. Every test shares one, because each demotion's scope names its own
// temporary safety directory.
type memStore struct {
	mu      sync.Mutex
	doc     weakening.Doc
	readErr error
	advErr  error
}

func (m *memStore) Read() (weakening.Doc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.readErr != nil {
		return nil, m.readErr
	}
	return m.copyLocked(), nil
}

func (m *memStore) copyLocked() weakening.Doc {
	out := weakening.Doc{}
	for k, v := range m.doc {
		g := weakening.Generations{Epoch: v.Epoch, Gens: map[string]uint64{}}
		for kk, n := range v.Gens {
			g.Gens[kk] = n
		}
		out[k] = g
	}
	return out
}

func (m *memStore) Advance(scope string, keys []string) (weakening.Doc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.advErr != nil {
		return nil, m.advErr
	}
	if m.doc == nil {
		m.doc = weakening.Doc{}
	}
	if err := m.doc.Advance(scope, keys); err != nil {
		return nil, err
	}
	return m.copyLocked(), nil
}

var testStore = &memStore{}

func init() { weakening.SetStore(testStore) }

// failStore makes the store fail as asked for the rest of the test.
func failStore(t *testing.T, read, advance error) {
	t.Helper()
	testStore.mu.Lock()
	testStore.readErr, testStore.advErr = read, advance
	testStore.mu.Unlock()
	t.Cleanup(func() {
		testStore.mu.Lock()
		testStore.readErr, testStore.advErr = nil, nil
		testStore.mu.Unlock()
	})
}

// freshStore replaces the process's store with an empty one for the test: the
// state of a store that was lost, or of another machine's.
func freshStore(t *testing.T) {
	t.Helper()
	t.Cleanup(weakening.SetStore(&memStore{}))
}

func copyFile(t *testing.T, dir string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, FileName))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func putFile(t *testing.T, dir string, raw []byte) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, FileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// demoted gives uploads a confirmed demotion and returns the raw file as it
// stood while the demotion held.
func demoted(t *testing.T, dir string) []byte {
	t.Helper()
	interruptions(t, dir, "uploads", "a", 6, day0, day0, baseOf("enforce"))
	marks(t, dir, "uploads", "a", 6, day0, day0, baseOf("enforce"), true)
	if s, _ := Load(dir); !s.DemotionHolds("uploads", day0) {
		t.Fatal("setup: the confirmed demotion does not hold")
	}
	return copyFile(t, dir)
}

// An earlier copy of earned.json written back after the demotion was lifted
// does not lower the check again: the lift moved the check's demotion
// generation on, in a store the file cannot reach, and the copy's demotion is
// sealed for the generation before.
func TestAnEarlierFileWrittenBackDoesNotRestoreALiftedDemotion(t *testing.T) {
	dir := t.TempDir()
	during := demoted(t, dir)

	// Dilution lifts it; the six marks are still in the window.
	later := day0.Add(10 * 24 * time.Hour)
	interruptions(t, dir, "uploads", "i", 30, later, later, baseOf("enforce"))
	s, _ := Load(dir)
	if s.DemotionHolds("uploads", later) || s.Kind("uploads", "enforce", later) != "" || len(s.Demotions) != 0 {
		t.Fatalf("setup: the demotion was not lifted: %+v", s.Demotions)
	}
	if got := s.Tally("uploads", later, true); got.Wrong != 6 {
		t.Fatalf("setup: the marks are not in the window any more: %+v", got)
	}
	// The old copy holds the same interruptions and signed marks; only the lift
	// is missing from it.
	putFile(t, dir, during)
	s, _ = Load(dir)
	if _, held := s.Demotions["uploads"]; !held {
		t.Fatal("setup: the earlier copy carries no demotion")
	}
	if s.DemotionHolds("uploads", later) {
		t.Fatal("an earlier copy of earned.json lowered the check again, with no confirmation")
	}
	if s.Kind("uploads", "enforce", later) != "" {
		t.Fatalf("the check reads %q with the earlier copy in place", s.Kind("uploads", "enforce", later))
	}
	changes, err := Sync(dir, later, baseOf("enforce"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range changes {
		if c.Kind == Demotion {
			t.Fatalf("sync demoted from the replayed copy: %+v", c)
		}
	}
	if s, _ = Load(dir); s.Kind("uploads", "enforce", later) != "" {
		t.Fatal("the check is lowered after the replayed copy was reconciled")
	}
}

// The same copy is the demotion while it was never lifted: the test above is
// not passing because the copy is unusable, but because its generation moved.
func TestAnEarlierFileHoldsWhileItsDemotionWasNeverLifted(t *testing.T) {
	dir := t.TempDir()
	during := demoted(t, dir)
	putFile(t, dir, during)
	s, _ := Load(dir)
	if !s.DemotionHolds("uploads", day0) || s.Kind("uploads", "enforce", day0) != Demotion {
		t.Fatal("the copy of a standing demotion does not hold")
	}
}

// After a lift and a new confirmed demotion, the first one stays dead and the
// second holds: a demotion counts only at the generation the store is at.
func TestANewDemotionHoldsAndTheLiftedOneStaysDead(t *testing.T) {
	dir := t.TempDir()
	first := demoted(t, dir)
	later := day0.Add(10 * 24 * time.Hour)
	interruptions(t, dir, "uploads", "i", 30, later, later, baseOf("enforce"))
	if s, _ := Load(dir); s.DemotionHolds("uploads", later) {
		t.Fatal("setup: not lifted")
	}

	// Fresh marks, and the developer's confirmation of this step-back.
	much := later.Add(24 * time.Hour)
	interruptions(t, dir, "uploads", "n", 40, much, much, baseOf("enforce"))
	marks(t, dir, "uploads", "n", 40, much, much, baseOf("enforce"), true)
	s, _ := Load(dir)
	if !s.DemotionHolds("uploads", much) {
		t.Fatalf("setup: the second demotion does not hold: %+v", s.Tally("uploads", much, true))
	}
	second := copyFile(t, dir)

	putFile(t, dir, first)
	if s, _ = Load(dir); s.DemotionHolds("uploads", much) {
		t.Fatal("the first demotion holds again after a second one was confirmed")
	}
	putFile(t, dir, second)
	if s, _ = Load(dir); !s.DemotionHolds("uploads", much) {
		t.Fatal("the copy of the current demotion does not hold")
	}
}

// A lift by time is as durable as one by dilution.
func TestAnEarlierFileDoesNotRestoreADemotionThatExpired(t *testing.T) {
	dir := t.TempDir()
	during := demoted(t, dir)
	// The window and the demotion both run out; the lift is recorded by Sync.
	later := day0.AddDate(0, 0, WindowDays+1)
	if changes, err := Sync(dir, later, baseOf("enforce")); err != nil || len(changes) != 1 || changes[0].Kind != Lift {
		t.Fatalf("sync = %+v, %v", changes, err)
	}
	putFile(t, dir, during)
	s, _ := Load(dir)
	if s.DemotionHolds("uploads", day0.Add(time.Hour)) {
		t.Fatal("a copy of an ended demotion holds at a time it had not expired")
	}
}

// A store that cannot be read leaves no demotion standing: the check is at its
// preset, the stricter direction.
func TestADemotionDoesNotHoldWhileTheStoreCannotBeRead(t *testing.T) {
	dir := t.TempDir()
	demoted(t, dir)
	failStore(t, errors.New("the store is locked"), nil)
	s, _ := Load(dir)
	if s.DemotionHolds("uploads", day0) || s.Kind("uploads", "enforce", day0) != "" {
		t.Fatal("a demotion holds with its generation unreadable")
	}
}

// A store that was lost or replaced starts a new epoch: no earlier demotion
// counts under it.
func TestADemotionDoesNotHoldInAReplacedStore(t *testing.T) {
	dir := t.TempDir()
	demoted(t, dir)
	freshStore(t)
	s, _ := Load(dir)
	if s.DemotionHolds("uploads", day0) {
		t.Fatal("a demotion holds in a store that never saw it")
	}
}

// A demotion that cannot be tied to a generation is not made: the mark is not
// recorded, so it can be given again, and no demotion is left that a lift
// could not end.
func TestADemotionIsNotMadeWhenTheGenerationCannotBeAdvanced(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "uploads", "a", 12, day0, day0, baseOf("enforce"))
	marks(t, dir, "uploads", "a", 4, day0, day0, baseOf("enforce"), true)
	failStore(t, nil, errors.New("the store is read only"))
	_, err := Mark(dir, "uploads", "a-4", day0, day0, baseOf("enforce"))
	if err == nil {
		t.Fatal("a demotion was recorded with no way to advance its generation")
	}
	s, _ := Load(dir)
	if len(s.Demotions) != 0 || s.Tally("uploads", day0, true).Wrong != 4 {
		t.Fatalf("a failed demotion left a record behind: %+v %+v", s.Demotions, s.Tally("uploads", day0, true))
	}
}

// A lift that cannot be made durable is not recorded as made, and is made when
// the store can be advanced.
func TestALiftWaitsForTheStore(t *testing.T) {
	dir := t.TempDir()
	during := demoted(t, dir)
	later := day0.Add(10 * 24 * time.Hour)
	failStore(t, nil, errors.New("the store is read only"))
	interruptions(t, dir, "uploads", "i", 30, later, later, baseOf("enforce"))
	s, _ := Load(dir)
	if _, held := s.Demotions["uploads"]; !held {
		t.Fatal("the record was dropped although its lift could not be made durable")
	}
	for _, c := range s.Changes {
		if c.Kind == Lift {
			t.Fatalf("a lift was recorded that was not made: %+v", c)
		}
	}
	if s.DemotionHolds("uploads", later) {
		t.Fatal("the dilute window still holds the demotion")
	}
	// A refused lift is not silent: it is said, once, as a change that is not a
	// change of mode, and the file lists the check as waiting.
	pending := 0
	for _, c := range s.Changes {
		if c.Kind == LiftPending && c.Check == "uploads" {
			pending++
		}
	}
	if pending != 1 || len(s.PendingLifts()) != 1 || s.PendingLifts()[0] != "uploads" {
		t.Fatalf("pending lift: %d changes, %v; want it said once", pending, s.PendingLifts())
	}
	if again, err := Sync(dir, later, baseOf("enforce")); err != nil || len(again) != 0 {
		t.Fatalf("a second refusal was said again: %+v %v", again, err)
	}
	if got := (Change{Check: "uploads", Kind: LiftPending}).Summary(); !strings.Contains(got, "uploads") || !strings.Contains(got, "doctor") {
		t.Fatalf("summary %q", got)
	}

	failStore(t, nil, nil)
	changes, err := Sync(dir, later, baseOf("enforce"))
	if err != nil || len(changes) != 1 || changes[0].Kind != Lift {
		t.Fatalf("sync = %+v, %v", changes, err)
	}
	if s, _ = Load(dir); len(s.PendingLifts()) != 0 {
		t.Fatalf("the check is still listed as waiting after its lift was made: %v", s.PendingLifts())
	}
	putFile(t, dir, during)
	if s, _ = Load(dir); s.DemotionHolds("uploads", later) {
		t.Fatal("the lift made after the store came back did not move the generation")
	}
}

// genOf is the check's demotion generation in the store.
func genOf(t *testing.T, dir, check string) uint64 {
	t.Helper()
	s, _ := Load(dir)
	g, err := weakening.ReadScope(s.genScope())
	if err != nil {
		t.Fatal(err)
	}
	return g.Gens[demotionGenKey(check)]
}

// The lift of a demotion spends its generation whatever the file says about
// the record: a program running as the developer can delete the record, garble
// its signature or drop the Applied entry first (each is a raise, needing no
// confirmation), and an earlier copy of the file written back after the lift
// must still not lower the check.
func TestALiftSpendsTheGenerationWhateverTheFileHoldsOfTheRecord(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*State)
	}{
		{"record deleted", func(s *State) { delete(s.Demotions, "uploads") }},
		{"signature garbled", func(s *State) {
			d := s.Demotions["uploads"]
			d.Sig = "garbled"
			s.Demotions["uploads"] = d
		}},
		{"record and applied entry deleted", func(s *State) {
			delete(s.Demotions, "uploads")
			s.Applied = nil
		}},
		{"signature garbled and applied entry deleted", func(s *State) {
			d := s.Demotions["uploads"]
			d.Sig = "garbled"
			s.Demotions["uploads"] = d
			s.Applied = nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			during := demoted(t, dir)
			if g := genOf(t, dir, "uploads"); g%2 != 1 {
				t.Fatalf("setup: a standing demotion is at generation %d, want a live (odd) one", g)
			}
			s, _ := Load(dir)
			tc.edit(&s)
			if err := save(dir, s); err != nil {
				t.Fatal(err)
			}

			// The marks are diluted away; the lift is recorded or not, whatever
			// the file says, and the generation is spent.
			later := day0.Add(10 * 24 * time.Hour)
			interruptions(t, dir, "uploads", "i", 30, later, later, baseOf("enforce"))
			if g := genOf(t, dir, "uploads"); g%2 != 0 {
				t.Fatalf("the demotion ended and its generation is still live (%d)", g)
			}

			putFile(t, dir, during)
			s, _ = Load(dir)
			if got := s.Tally("uploads", later, true); got.Wrong != 6 {
				t.Fatalf("setup: the marks are not in the window: %+v", got)
			}
			if s.DemotionHolds("uploads", later) || s.Kind("uploads", "enforce", later) != "" {
				t.Fatal("an earlier copy of earned.json lowered the check again after the lift")
			}
		})
	}
}

// A demotion whose record was lost and whose window still meets the bar is
// retired when a new one is confirmed: the old copy does not come back
// alongside the new demotion, and the new one holds.
func TestANewDemotionRetiresALiveOneWhoseRecordWasLost(t *testing.T) {
	dir := t.TempDir()
	during := demoted(t, dir)
	s, _ := Load(dir)
	delete(s.Demotions, "uploads")
	if err := save(dir, s); err != nil {
		t.Fatal(err)
	}
	if s, _ = Load(dir); s.DemotionHolds("uploads", day0) {
		t.Fatal("setup: the demotion holds without its record")
	}
	// One more confirmed mark, and the step-back is confirmed again.
	interruptions(t, dir, "uploads", "z", 1, day0, day0, baseOf("enforce"))
	marks(t, dir, "uploads", "z", 1, day0, day0, baseOf("enforce"), true)
	s, _ = Load(dir)
	if !s.DemotionHolds("uploads", day0) {
		t.Fatal("the confirmed demotion does not hold")
	}
	if g := genOf(t, dir, "uploads"); g != 3 {
		t.Fatalf("generation %d, want 3: the lost one retired (2), the new one live (3)", g)
	}
	second := copyFile(t, dir)
	putFile(t, dir, during)
	if s, _ = Load(dir); s.DemotionHolds("uploads", day0) {
		t.Fatal("the copy of the first demotion holds beside the second")
	}
	putFile(t, dir, second)
	if s, _ = Load(dir); !s.DemotionHolds("uploads", day0) {
		t.Fatal("the current demotion does not hold")
	}
}

// Ending a demotion that is already spent does not move the generation, so a
// stream of junk records cannot make OpenBox rewrite the store.
func TestEndingAnAlreadySpentDemotionLeavesTheGenerationAlone(t *testing.T) {
	dir := t.TempDir()
	demoted(t, dir)
	s, _ := Load(dir)
	if err := s.endDemotion("uploads"); err != nil {
		t.Fatalf("the demotion could not be ended: %v", err)
	}
	spent := genOf(t, dir, "uploads")
	if spent%2 != 0 {
		t.Fatalf("ended, and the generation is %d", spent)
	}
	s.Demotions = map[string]DemotionRecord{"uploads": {Sig: "junk", Expires: day0}}
	if err := s.endDemotion("uploads"); err != nil || len(s.Demotions) != 0 {
		t.Fatalf("a junk record could not be removed: %v", err)
	}
	if got := genOf(t, dir, "uploads"); got != spent {
		t.Fatalf("removing a junk record moved the generation: %d -> %d", spent, got)
	}
}

// No replay of earned.json moves a check at monitor: measurement never raises
// it, and nothing takes it below its preset.
func TestNoReplayLowersAMonitorCheckBelowItsPreset(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "packages", "j", 200, day0.AddDate(0, 0, -10), day0, baseOf("monitor"))
	during := copyFile(t, dir)
	interruptions(t, dir, "packages", "k", 60, day0, day0, baseOf("monitor"))
	marks(t, dir, "packages", "k", 60, day0, day0, baseOf("monitor"), true)
	for i, raw := range [][]byte{during, copyFile(t, dir), []byte(`{"version":2}`)} {
		putFile(t, dir, raw)
		s, _ := Load(dir)
		if got := s.Kind("packages", "monitor", day0); got != "" {
			t.Fatalf("copy %d: a check at monitor reads %q", i, got)
		}
		if s.DemotionHolds("packages", day0) {
			t.Fatalf("copy %d: a monitor check holds a demotion", i)
		}
	}
}

// nonceStore is a generation store whose generations carry a nonce, as the
// macOS Keychain's do; hide takes a key back to a lower number, as hiding its
// newest items does, so the number is handed out again.
type nonceStore struct {
	mu  sync.Mutex
	doc weakening.Doc
	n   int
}

func (m *nonceStore) clone() weakening.Doc {
	out := weakening.Doc{}
	for k, v := range m.doc {
		g := weakening.Generations{Epoch: v.Epoch, Gens: map[string]uint64{}, Nonces: map[string]string{}}
		for kk, n := range v.Gens {
			g.Gens[kk] = n
		}
		for kk, n := range v.Nonces {
			g.Nonces[kk] = n
		}
		out[k] = g
	}
	return out
}

func (m *nonceStore) Read() (weakening.Doc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.clone(), nil
}

func (m *nonceStore) Advance(scope string, keys []string) (weakening.Doc, error) {
	steps := make([]weakening.Step, len(keys))
	for i, k := range keys {
		m.mu.Lock()
		m.n++
		steps[i] = weakening.Step{Key: k, Nonce: fmt.Sprintf("auto-%d", m.n)}
		m.mu.Unlock()
	}
	return m.AdvanceSteps(scope, steps)
}

func (m *nonceStore) AdvanceSteps(scope string, steps []weakening.Step) (weakening.Doc, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.doc == nil {
		m.doc = weakening.Doc{}
	}
	keys := make([]string, len(steps))
	for i, st := range steps {
		keys[i] = st.Key
	}
	if err := m.doc.Advance(scope, keys); err != nil {
		return nil, err
	}
	g := m.doc[scope]
	if g.Nonces == nil {
		g.Nonces = map[string]string{}
	}
	for _, st := range steps {
		g.Nonces[st.Key] = st.Nonce
	}
	m.doc[scope] = g
	return m.clone(), nil
}

func (m *nonceStore) hide(scope, key string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	g := m.doc[scope]
	delete(g.Gens, key)
	delete(g.Nonces, key)
}

// The reissue route over the earned demotion: hiding the newest generation of
// the check makes the store hand the same number out again, and the earlier
// demotion, sealed for that number, does not verify against the reissued one
// (it has another nonce), while the demotion confirmed since does.
func TestAReissuedDemotionGenerationDoesNotVerifyAnEarlierDemotion(t *testing.T) {
	ns := &nonceStore{}
	t.Cleanup(weakening.SetStore(ns))
	dir := t.TempDir()
	first := demoted(t, dir)
	later := day0.Add(10 * 24 * time.Hour)
	interruptions(t, dir, "uploads", "i", 30, later, later, baseOf("enforce"))
	if s, _ := Load(dir); s.DemotionHolds("uploads", later) {
		t.Fatal("setup: not lifted")
	}
	s, _ := Load(dir)
	ns.hide(s.genScope(), demotionGenKey("uploads"))

	// A new confirmed demotion takes the generation number the first one had.
	again := later.Add(24 * time.Hour)
	interruptions(t, dir, "uploads", "n", 40, again, again, baseOf("enforce"))
	marks(t, dir, "uploads", "n", 40, again, again, baseOf("enforce"), true)
	s, _ = Load(dir)
	if !s.DemotionHolds("uploads", again) {
		t.Fatal("setup: the second demotion does not hold")
	}
	if genOf(t, dir, "uploads") != 1 {
		t.Fatalf("setup: the number was not reissued (generation %d)", genOf(t, dir, "uploads"))
	}
	putFile(t, dir, first)
	if s, _ = Load(dir); s.DemotionHolds("uploads", again) {
		t.Fatal("the first demotion verified against a reissued generation number")
	}
}
