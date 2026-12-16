package launchcontext

import (
	"github.com/gofrs/flock"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

func TestContextBindingSeparatesLaunches(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "contexts")}
	a := sessionstate.Scope{Provider: "codex", AgentID: "agent", Checkout: t.TempDir(), SessionID: "native"}
	b := a
	b.Checkout = t.TempDir()
	ta, _, err := s.Create(a)
	if err != nil {
		t.Fatal(err)
	}
	tb, _, err := s.Create(b)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.Bind(ta, a); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Bind(tb, b); err != nil {
		t.Fatal(err)
	}
	ra, err := s.Resolve(ta)
	if err != nil {
		t.Fatal(err)
	}
	rb, err := s.Resolve(tb)
	if err != nil {
		t.Fatal(err)
	}
	if ra.Reference("native") == rb.Reference("native") || ra.Reference("native") != "sref1_"+a.Key() {
		t.Fatal("scope collision")
	}
	if _, err = s.Bind(ta, b); err == nil {
		t.Fatal("conflicting checkout accepted")
	}
	after, err := s.Resolve(ta)
	if err != nil || after.Reference("native") != "" {
		t.Fatal("conflicting binding was not invalidated")
	}
	if ra.Reference("unknown") != "" {
		t.Fatal("missing binding guessed")
	}
	raw, err := os.ReadFile(filepath.Join(s.Dir, ra.ID+".json"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), ta) {
		t.Fatal("bearer persisted")
	}
	fi, _ := os.Stat(filepath.Join(s.Dir, ra.ID+".json"))
	if fi.Mode().Perm() != 0600 {
		t.Fatal("context permissions")
	}
}

func TestContextExpiryRenewalAndRevocation(t *testing.T) {
	now := time.Now()
	s := Store{Dir: filepath.Join(t.TempDir(), "contexts"), Now: func() time.Time { return now }}
	scope := sessionstate.Scope{Provider: "codex", AgentID: "agent", Checkout: t.TempDir(), SessionID: "native"}
	token, _, err := s.Create(scope)
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(Lease / 2)
	if err = s.Renew(token); err != nil {
		t.Fatal(err)
	}
	now = now.Add(Lease / 2)
	if _, err = s.Resolve(token); err != nil {
		t.Fatal("renewal lost")
	}
	now = now.Add(Lease)
	if _, err = s.Resolve(token); err == nil {
		t.Fatal("expired context accepted")
	}
	if err = s.Renew(token); err == nil {
		t.Fatal("expired context resurrected")
	}
	if err = s.Revoke(token); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Resolve(token); err == nil {
		t.Fatal("revocation failed")
	}
}

func TestContextRejectsUnsafeFilesAndTokens(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "contexts")}
	for _, v := range []string{"", "../outside", strings.Repeat("x", 1024)} {
		if _, err := s.Resolve(v); err == nil {
			t.Fatal("malformed token accepted")
		}
	}
	scope := sessionstate.Scope{Provider: "codex", AgentID: "agent", Checkout: t.TempDir(), SessionID: "native"}
	token, c, err := s.Create(scope)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Dir, c.ID+".json")
	original, _ := os.ReadFile(path)
	other := filepath.Join(t.TempDir(), "other.json")
	if err = os.WriteFile(other, original, 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if err = os.Symlink(other, path); err != nil {
		t.Fatal(err)
	}
	if _, err = s.Resolve(token); err == nil {
		t.Fatal("symlink accepted")
	}
}

func TestContextRejectsPublicDirectory(t *testing.T) {
	dir := t.TempDir()
	if err := os.Chmod(dir, 0755); err != nil {
		t.Fatal(err)
	}
	s := Store{Dir: dir}
	_, _, err := s.Create(sessionstate.Scope{Provider: "codex", AgentID: "agent", Checkout: t.TempDir()})
	if err == nil {
		t.Fatal("non-private directory accepted")
	}
}

func TestContextLockWaitIsBounded(t *testing.T) {
	s := Store{Dir: filepath.Join(t.TempDir(), "contexts")}
	token, c, err := s.Create(sessionstate.Scope{Provider: "codex", AgentID: "agent", Checkout: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(s.Dir, registryLockName)
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	lock := flock.New(path)
	if err := lock.Lock(); err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	start := time.Now()
	if err := s.Renew(token); err == nil {
		t.Fatal("held lock accepted")
	}
	if time.Since(start) > time.Second {
		t.Fatal("lock wait exceeded budget")
	}
	after, err := s.Resolve(token)
	if err != nil || !after.ExpiresAt.Equal(c.ExpiresAt) {
		t.Fatal("failed lock mutated context")
	}
}

func TestContextRetirementBoundsDelayedIntake(t *testing.T) {
	now := time.Now()
	s := Store{Dir: filepath.Join(t.TempDir(), "contexts"), Now: func() time.Time { return now }}
	token, _, err := s.Create(sessionstate.Scope{Provider: "codex", AgentID: "agent", Checkout: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Retire(token); err != nil {
		t.Fatal(err)
	}
	now = now.Add(RetirementGrace - time.Millisecond)
	if _, err = s.Resolve(token); err != nil {
		t.Fatal("late export lost within grace")
	}
	if err = s.Renew(token); err == nil {
		t.Fatal("retired context renewed")
	}
	now = now.Add(2 * time.Millisecond)
	if _, err = s.Resolve(token); err == nil {
		t.Fatal("late export accepted after grace")
	}
}

func TestContextSuspensionCannotResurrectOrSlide(t *testing.T) {
	now := time.Now()
	s := Store{Dir: filepath.Join(t.TempDir(), "contexts"), Now: func() time.Time { return now }}
	token, _, err := s.Create(sessionstate.Scope{Provider: "codex", AgentID: "agent", Checkout: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Suspend(token); err != nil {
		t.Fatal(err)
	}
	first, _ := s.Resolve(token)
	now = now.Add(Lease * 2)
	if err = s.Suspend(token); err != nil {
		t.Fatal(err)
	}
	again, err := s.Resolve(token)
	if err != nil || !again.ExpiresAt.Equal(first.ExpiresAt) {
		t.Fatal("suspension slid or expired early")
	}
	if err = s.Renew(token); err != nil {
		t.Fatal(err)
	}
	active, _ := s.Resolve(token)
	if active.Suspended || !active.ExpiresAt.Equal(now.Add(Lease)) {
		t.Fatal("resume did not restore ordinary lease")
	}
	if err = s.Suspend(token); err != nil {
		t.Fatal(err)
	}
	now = now.Add(SuspensionLease)
	if err = s.Renew(token); err == nil {
		t.Fatal("expired suspension resurrected")
	}
}

func TestContextPrunesOnlyExpiredAndBoundsCapacity(t *testing.T) {
	// Real disk latency must not spend the prune budget in this capacity test.
	synctest.Test(t, func(t *testing.T) {
		s := Store{Dir: filepath.Join(t.TempDir(), "contexts")}
		scope := sessionstate.Scope{Provider: "codex", AgentID: "agent", Checkout: t.TempDir()}
		token, old, err := s.Create(scope)
		if err != nil {
			t.Fatal(err)
		}
		time.Sleep(Lease)
		live, _, err := s.Create(scope)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = os.Stat(filepath.Join(s.Dir, old.ID+".json")); !os.IsNotExist(err) {
			t.Fatal("expired registry entry retained")
		}
		if _, err = s.Resolve(token); err == nil {
			t.Fatal("expired token valid")
		}
		for i := 1; i < maxLaunches; i++ {
			if _, _, err = s.Create(scope); err != nil {
				t.Fatal(err)
			}
		}
		if _, _, err = s.Create(scope); err == nil {
			t.Fatal("unbounded registry accepted another launch")
		}
		if _, err := s.Resolve(live); err != nil {
			t.Fatalf("live launch lost at capacity: %v", err)
		}
	})
}
