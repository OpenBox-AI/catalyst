package constraints

import (
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestContinuationCheckoutAndPredecessor(t *testing.T) {
	isolate(t)
	root := fixtureRepo(t)
	linked := filepath.Join(t.TempDir(), "linked")
	gitT(t, root, "worktree", "add", "-q", "--detach", linked, "HEAD")
	now := time.Now()
	seal(t, "left", root, now)
	if _, ok := Adopt(scopeIn(linked, "cross"), now); ok {
		t.Fatal("continued into a linked worktree")
	}
	seal(t, "right", root, now)
	if _, ok := Adopt(scopeIn(root, "ambiguous"), now); ok {
		t.Fatal("picked one of two eligible sessions")
	}
	seal(t, "linked-old", linked, now)
	got, ok := Adopt(scopeIn(linked, "linked-new"), now)
	if !ok || got.CarriedFrom != "linked-old" || !strings.Contains(Render(got), "rule of linked-old") {
		t.Fatal("missing continued rule in the same checkout")
	}
}
func TestContinuationHasOnlyOneSuccessor(t *testing.T) {
	isolate(t)
	root := t.TempDir()
	now := time.Now()
	seal(t, "origin", root, now)
	start := make(chan struct{})
	wins := make(chan bool, 2)
	for _, id := range []string{"one", "two"} {
		go func() { <-start; _, ok := Adopt(scopeIn(root, id), now); wins <- ok }()
	}
	close(start)
	if a, b := <-wins, <-wins; a == b {
		t.Fatalf("expected one adoption, got %v and %v", a, b)
	}
}
