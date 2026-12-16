package allow

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestFindReturnsThePendingBlock(t *testing.T) {
	s := newStore(t)
	a := attempt(1)
	d := mustDecide(t, s, "sess-1", a)
	got, ok := s.Find("sess-1", d.ID)
	if !ok {
		t.Fatalf("Find(%s) found nothing", d.ID)
	}
	if got != a {
		t.Fatalf("Find(%s) = %+v, want %+v", d.ID, got, a)
	}
	// Ids are read in any case and with leading zeros, as replies are.
	if _, ok := s.Find("sess-1", "s-001"); !ok {
		t.Fatal("Find(s-001) found nothing")
	}
}

func TestFindMissesUnknownIdsSessionsAndBadInput(t *testing.T) {
	s := newStore(t)
	d := mustDecide(t, s, "sess-1", attempt(1))
	for _, tc := range []struct{ ref, id string }{
		{"sess-1", "S-2"},
		{"sess-2", d.ID},
		{"../escape", d.ID},
		{"sess-1", "O-1"},
		{"sess-1", "S-x"},
		{"sess-1", ""},
	} {
		if got, ok := s.Find(tc.ref, tc.id); ok {
			t.Errorf("Find(%q, %q) = %+v, want nothing", tc.ref, tc.id, got)
		}
	}
	// A corrupt pending file holds nothing it can be trusted for.
	if err := os.WriteFile(s.pendingPath("sess-1"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, ok := s.Find("sess-1", d.ID); ok {
		t.Fatal("Find read a block out of a corrupt pending file")
	}
}

func TestFindDoesNotChangeThePendingFile(t *testing.T) {
	s := newStore(t)
	d := mustDecide(t, s, "sess-1", attempt(1))
	before, err := os.ReadFile(s.pendingPath("sess-1"))
	if err != nil {
		t.Fatal(err)
	}
	s.Find("sess-1", d.ID)
	after, err := os.ReadFile(s.pendingPath("sess-1"))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatal("Find rewrote the pending file")
	}
}

func TestSessionsListsPendingFiles(t *testing.T) {
	s := newStore(t)
	if got, err := s.Sessions(); err != nil || len(got) != 0 {
		t.Fatalf("Sessions() on an empty store = %v, %v", got, err)
	}
	mustDecide(t, s, "sess-b", attempt(1))
	mustDecide(t, s, "sess-a", attempt(2))
	// Lock files and names that are not session refs are not sessions.
	if err := os.WriteFile(filepath.Join(s.Dir, "pending", "not a ref.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := s.Sessions()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"sess-a", "sess-b"}) {
		t.Fatalf("Sessions() = %v, want [sess-a sess-b]", got)
	}
	if err := s.EndSession("sess-a"); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Sessions(); !slices.Equal(got, []string{"sess-b"}) {
		t.Fatalf("Sessions() after SessionEnd = %v, want [sess-b]", got)
	}
}
