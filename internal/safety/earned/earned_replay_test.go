package earned

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// unsignedWrong adds n wrong marks nobody signed, issued at at, to the file.
func unsignedWrong(t *testing.T, dir, check, prefix string, n int, at time.Time) {
	t.Helper()
	s, err := Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	if s.Events == nil {
		s.Events = map[string][]Event{}
	}
	for i := range n {
		s.Events[check] = append(s.Events[check], Event{ID: fmt.Sprintf("%s-%d", prefix, i), At: at.UTC(), Wrong: true})
	}
	if err := save(dir, s); err != nil {
		t.Fatal(err)
	}
}

// Five wrong marks nobody signed do not keep a confirmed demotion alive past
// its window: a demotion expires, and what is written into the file is not a
// mark.
func TestUnsignedMarksDoNotKeepADemotion(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "uploads", "a", 6, day0, day0, baseOf("enforce"))
	marks(t, dir, "uploads", "a", 6, day0, day0, baseOf("enforce"), true)
	if s, _ := Load(dir); !s.DemotionHolds("uploads", day0) {
		t.Fatal("setup: the confirmed demotion does not hold")
	}
	later := day0.AddDate(0, 0, 40)
	unsignedWrong(t, dir, "uploads", "u", 5, later.Add(-time.Hour))
	s, _ := Load(dir)
	if s.DemotionHolds("uploads", later) || s.Kind("uploads", "enforce", later) != "" {
		t.Fatal("five unsigned marks keep a demotion 40 days after its confirmation")
	}
	changes, err := Sync(dir, later, baseOf("enforce"))
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 1 || changes[0].Kind != Lift {
		t.Fatalf("sync = %+v, want the lift", changes)
	}
	if s, _ = Load(dir); s.DemotionHolds("uploads", later) || len(s.Demotions) != 0 {
		t.Fatalf("the lifted demotion is back: %+v", s.Demotions)
	}
}

// A lifted demotion put back is not a new confirmation: not with unsigned
// marks, and not with marks that are signed but were never confirmed.
func TestALiftedDemotionPutBackDoesNotHoldAgain(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "uploads", "a", 6, day0, day0, baseOf("enforce"))
	marks(t, dir, "uploads", "a", 6, day0, day0, baseOf("enforce"), true)
	s, _ := Load(dir)
	old, ok := s.Demotions["uploads"]
	if !ok {
		t.Fatal("setup: no demotion")
	}
	// Dilution lifts it.
	later := day0.Add(10 * 24 * time.Hour)
	interruptions(t, dir, "uploads", "i", 30, later, later, baseOf("enforce"))
	if s, _ = Load(dir); s.DemotionHolds("uploads", later) || len(s.Demotions) != 0 {
		t.Fatalf("setup: the demotion was not lifted: %+v", s.Demotions)
	}
	put := func(t *testing.T) {
		t.Helper()
		s, _ := Load(dir)
		s.Demotions = map[string]DemotionRecord{"uploads": old}
		if err := save(dir, s); err != nil {
			t.Fatal(err)
		}
	}

	t.Run("with unsigned marks", func(t *testing.T) {
		unsignedWrong(t, dir, "uploads", "p", 40, later)
		put(t)
		if s, _ := Load(dir); s.DemotionHolds("uploads", later) {
			t.Fatal("an old demotion and unsigned marks hold a demotion")
		}
		changes, err := Sync(dir, later, baseOf("enforce"))
		if err != nil {
			t.Fatal(err)
		}
		for _, c := range changes {
			if c.Kind == Demotion {
				t.Fatalf("sync demoted: %+v", c)
			}
		}
	})

	t.Run("with signed marks nobody confirmed the step-back of", func(t *testing.T) {
		confirmMarksOnly(t)
		// Thirty real interruptions marked wrong, signed, without a confirmation.
		for i := range 30 {
			if _, err := Mark(dir, "uploads", fmt.Sprintf("i-%d", i), later, later, baseOf("enforce")); err != nil {
				t.Fatal(err)
			}
		}
		put(t)
		s, _ := Load(dir)
		if got := s.Tally("uploads", later, true); !Demoted(got) {
			t.Fatalf("setup: the marks do not meet the bar: %+v", got)
		}
		if s.DemotionHolds("uploads", later) {
			t.Fatal("a lifted demotion put back holds with marks that were never confirmed")
		}
		if changes, _ := Sync(dir, later, baseOf("enforce")); len(changes) != 0 {
			t.Fatalf("sync revived it: %+v", changes)
		}
	})
}

// A demotion lasts at most one window past its confirmation, whatever the
// marks do afterwards.
func TestADemotionExpires(t *testing.T) {
	dir := t.TempDir()
	interruptions(t, dir, "uploads", "a", 6, day0, day0, baseOf("enforce"))
	marks(t, dir, "uploads", "a", 6, day0, day0, baseOf("enforce"), true)
	s, _ := Load(dir)
	d := s.Demotions["uploads"]
	if !d.Expires.After(day0) {
		t.Fatalf("the demotion carries no expiry: %+v", d)
	}
	// Fresh signed marks keep the bar met for as long as they are made.
	later := d.Expires.Add(time.Hour)
	interruptions(t, dir, "uploads", "n", 6, later.Add(-time.Hour), later, baseOf("enforce"))
	confirmMarksOnly(t)
	for i := range 6 {
		if _, err := Mark(dir, "uploads", fmt.Sprintf("n-%d", i), later.Add(-time.Hour), later, baseOf("enforce")); err != nil {
			t.Fatal(err)
		}
	}
	if s, _ = Load(dir); s.DemotionHolds("uploads", later) {
		t.Fatal("an expired demotion still holds")
	}
}

// A mark, and the demotion it makes, are bound to the OpenBox home they were
// made in: marks minted under a throwaway home carry the same key but do not
// verify when spliced into the real file.
func TestMarksAreBoundToTheirHome(t *testing.T) {
	real, throwaway := t.TempDir(), t.TempDir()
	interruptions(t, throwaway, "uploads", "m", 12, day0, day0, baseOf("enforce"))
	res := marks(t, throwaway, "uploads", "m", 6, day0, day0, baseOf("enforce"), true)
	if len(res.Changes) == 0 {
		t.Fatal("setup: the throwaway home was not demoted")
	}
	if s, _ := Load(throwaway); s.Tally("uploads", day0, true).Wrong != 6 || !s.DemotionHolds("uploads", day0) {
		t.Fatal("setup: the marks do not count in the home they were made in")
	}
	raw, err := os.ReadFile(filepath.Join(throwaway, FileName))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(real, FileName), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := Load(real)
	if err != nil {
		t.Fatal(err)
	}
	if got := s.Tally("uploads", day0, true); got.Wrong != 0 {
		t.Fatalf("marks made under another home count here: %+v", got)
	}
	if s.DemotionHolds("uploads", day0) || s.Kind("uploads", "enforce", day0) != "" {
		t.Fatal("a demotion made under another home holds here")
	}
	// The same folder by another path is the same home.
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(throwaway, link); err == nil {
		if s, _ := Load(link); s.Tally("uploads", day0, true).Wrong != 6 {
			t.Fatal("a link to the home is another home")
		}
	}
}

// A burst of fresh interruptions does not push the accepted ones out of the
// file: pending ones go first when the list is full, so the tally's labelled
// evidence is never dropped to make room.
func TestAFullListDropsPendingInterruptionsBeforeLabelledOnes(t *testing.T) {
	issued := day0.AddDate(0, 0, -10)
	var events []Event
	for i := range 200 {
		events = append(events, Event{ID: fmt.Sprintf("real-%d", i), At: issued})
	}
	for i := range maxEvents - 100 {
		events = append(events, Event{ID: fmt.Sprintf("new-%d", i), At: day0.Add(-time.Hour)})
	}
	// 200 + 1,900 = 2,100 over a cap of 2,000.
	s := State{Events: map[string][]Event{"packages": events}}
	prune(&s, day0)
	kept := s.Events["packages"]
	if len(kept) != maxEvents {
		t.Fatalf("kept %d events, want %d", len(kept), maxEvents)
	}
	if got := s.Tally("packages", day0, true); got.Real != 200 {
		t.Fatalf("the accepted interruptions were dropped to make room: %+v", got)
	}
	// Marked-wrong events are labelled too.
	s = State{Events: map[string][]Event{"packages": append([]Event{{ID: "w", At: day0.Add(-time.Hour), Wrong: true}}, events...)}}
	prune(&s, day0)
	for _, e := range s.Events["packages"] {
		if e.ID == "w" {
			return
		}
	}
	t.Fatal("a marked-wrong event was pruned for pending ones")
}
