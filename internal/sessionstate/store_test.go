package sessionstate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func testScope(t *testing.T, session string) Scope {
	t.Helper()
	return Scope{Provider: "claude-code", AgentID: "agent-1", Checkout: "/work/example-fe", SessionID: session}
}

func put(t *testing.T, st Store, s Scope, v any) {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Update(context.Background(), s, func(json.RawMessage, string) (json.RawMessage, error) { return b, nil }); err != nil {
		t.Fatal(err)
	}
}

func TestScopeKeySeparatesEveryComponent(t *testing.T) {
	base := testScope(t, "s1")
	variants := []Scope{base, base, base, base}
	variants[0].Provider = "codex"
	variants[1].AgentID = "agent-2"
	variants[2].Checkout = "/work/example-backend"
	variants[3].SessionID = "s2"
	seen := map[string]bool{base.Key(): true}
	for _, v := range variants {
		if seen[v.Key()] {
			t.Fatalf("scope %+v shares a key with another scope", v)
		}
		seen[v.Key()] = true
	}
	if len(base.Key()) != 64 {
		t.Fatalf("key %q is not a hex SHA-256", base.Key())
	}
}

func TestScopeValidateRejectsAmbiguousIdentity(t *testing.T) {
	good := testScope(t, "s1")
	bad := map[string]func(*Scope){
		"empty provider":  func(s *Scope) { s.Provider = "" },
		"provider path":   func(s *Scope) { s.Provider = "../x" },
		"did agent":       func(s *Scope) { s.AgentID = "did:aip:123" },
		"empty agent":     func(s *Scope) { s.AgentID = " " },
		"empty session":   func(s *Scope) { s.SessionID = "" },
		"newline session": func(s *Scope) { s.SessionID = "a\nb" },
		"relative root":   func(s *Scope) { s.Checkout = "work/x" },
		"unclean root":    func(s *Scope) { s.Checkout = "/work/x/../y" },
	}
	for name, mutate := range bad {
		s := good
		mutate(&s)
		if err := s.Validate(); err == nil {
			t.Errorf("%s: Validate accepted %+v", name, s)
		}
	}
	if err := good.Validate(); err != nil {
		t.Fatalf("valid scope rejected: %v", err)
	}
}

func TestUpdateWritesPrivateEnvelopeAndLoadVerifiesIt(t *testing.T) {
	st := Store{Dir: filepath.Join(t.TempDir(), "sessions")}
	s := testScope(t, "s1")
	put(t, st, s, map[string]int{"n": 1})
	info, err := os.Stat(st.Dir)
	if err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("sessions dir mode = %v, %v; want 0700", info.Mode().Perm(), err)
	}
	finfo, err := os.Stat(st.path(s))
	if err != nil || finfo.Mode().Perm() != 0o600 {
		t.Fatalf("state file mode = %v, %v; want 0600", finfo.Mode().Perm(), err)
	}
	raw, _ := os.ReadFile(st.path(s))
	var env envelope
	if err := json.Unmarshal(raw, &env); err != nil || env.SchemaVersion != SchemaVersion || env.Scope != s {
		t.Fatalf("envelope %s does not carry its scope and version", raw)
	}
	got, err := st.Load(s)
	if err != nil || string(got) != `{"n":1}` {
		t.Fatalf("Load = %s, %v", got, err)
	}
	if got, err := st.Load(testScope(t, "other")); err != nil || got != nil {
		t.Fatalf("absent session Load = %s, %v; want nil, nil", got, err)
	}
}

func TestUpdateSkipsTheWriteWhenNothingChanged(t *testing.T) {
	st := Store{Dir: t.TempDir()}
	s := testScope(t, "s1")
	put(t, st, s, map[string]int{"n": 1})
	before, _ := os.ReadFile(st.path(s))
	time.Sleep(5 * time.Millisecond)
	if _, err := st.Update(context.Background(), s, func(cur json.RawMessage, _ string) (json.RawMessage, error) { return cur, nil }); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(st.path(s))
	if string(before) != string(after) {
		t.Fatal("an unchanged state was rewritten")
	}
}

func TestUpdateDoesNotCommitWhenCallbackCancels(t *testing.T) {
	st := Store{Dir: t.TempDir()}
	s := testScope(t, "late-update")
	put(t, st, s, map[string]int{"n": 1})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := st.Update(ctx, s, func(json.RawMessage, string) (json.RawMessage, error) {
		cancel()
		return json.RawMessage(`{"n":2}`), nil
	})
	if err != context.Canceled {
		t.Fatalf("expected canceled update, got %v", err)
	}
	got, err := st.Load(s)
	if err != nil || string(got) != `{"n":1}` {
		t.Fatalf("canceled update changed state: %s, %v", got, err)
	}
}

func TestUnusableFilesAreQuarantinedNotMerged(t *testing.T) {
	cases := map[string]func(t *testing.T, st Store, s Scope){
		"corrupt json": func(t *testing.T, st Store, s Scope) {
			_ = os.WriteFile(st.path(s), []byte("{not json"), 0o600)
		},
		"other schema": func(t *testing.T, st Store, s Scope) {
			b, _ := json.Marshal(envelope{SchemaVersion: 1, Scope: s, State: json.RawMessage(`{}`)})
			_ = os.WriteFile(st.path(s), b, 0o600)
		},
		"other scope": func(t *testing.T, st Store, s Scope) {
			other := s
			other.Checkout = "/work/elsewhere"
			b, _ := json.Marshal(envelope{SchemaVersion: SchemaVersion, Scope: other, State: json.RawMessage(`{"secret":1}`)})
			_ = os.WriteFile(st.path(s), b, 0o600)
		},
		"unknown field": func(t *testing.T, st Store, s Scope) {
			_ = os.WriteFile(st.path(s), []byte(fmt.Sprintf(`{"schema_version":%d,"scope":{"provider":"claude-code","agent_id":"agent-1","checkout":"/work/example-fe","session_id":"s1"},"updated_at":"2026-11-04T00:00:00Z","state":{},"extra":1}`, SchemaVersion)), 0o600)
		},
	}
	for name, plant := range cases {
		t.Run(name, func(t *testing.T) {
			st := Store{Dir: t.TempDir()}
			s := testScope(t, "s1")
			plant(t, st, s)
			if _, err := st.Load(s); !errors.Is(err, ErrUnusable) {
				t.Fatalf("Load err = %v; want ErrUnusable", err)
			}
			var sawCur json.RawMessage
			var sawQuarantine string
			if _, err := st.Update(context.Background(), s, func(cur json.RawMessage, q string) (json.RawMessage, error) {
				sawCur, sawQuarantine = cur, q
				return json.RawMessage(`{"fresh":true}`), nil
			}); err != nil {
				t.Fatal(err)
			}
			if sawCur != nil || !strings.Contains(sawQuarantine, ".corrupt-") {
				t.Fatalf("update saw cur=%s quarantined=%q; want nil and a quarantine name", sawCur, sawQuarantine)
			}
			if _, err := os.Stat(filepath.Join(st.Dir, sawQuarantine)); err != nil {
				t.Fatalf("quarantined copy missing: %v", err)
			}
			if got, err := st.Load(s); err != nil || string(got) != `{"fresh":true}` {
				t.Fatalf("after quarantine Load = %s, %v", got, err)
			}
		})
	}
}

func TestConcurrentUpdatesSerialize(t *testing.T) {
	st := Store{Dir: t.TempDir()}
	s := testScope(t, "s1")
	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := st.Update(context.Background(), s, func(cur json.RawMessage, _ string) (json.RawMessage, error) {
				var v struct{ N int }
				if cur != nil {
					if err := json.Unmarshal(cur, &v); err != nil {
						return nil, err
					}
				}
				v.N++
				return json.Marshal(v)
			})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	got, _ := st.Load(s)
	if string(got) != fmt.Sprintf(`{"N":%d}`, n) {
		t.Fatalf("after %d concurrent increments state = %s", n, got)
	}
}

func TestListReturnsOnlyUsableStoreFiles(t *testing.T) {
	st := Store{Dir: t.TempDir()}
	a, b := testScope(t, "a"), testScope(t, "b")
	put(t, st, a, map[string]string{"v": "a"})
	time.Sleep(5 * time.Millisecond)
	put(t, st, b, map[string]string{"v": "b"})
	// Another build's file name, and a corrupt file under a store name.
	_ = os.WriteFile(filepath.Join(st.Dir, "sess-1234abcd.json"), []byte(`{"session_id":"x"}`), 0o600)
	_ = os.WriteFile(filepath.Join(st.Dir, strings.Repeat("a", 64)+".json"), []byte("nope"), 0o600)
	got, skipped, err := st.List()
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].Scope != b || got[1].Scope != a {
		t.Fatalf("List = %+v; want b then a", got)
	}
	if skipped != 1 {
		t.Fatalf("skipped = %d; want only the corrupt store-named file", skipped)
	}
}

func TestGCIsBoundedAndSparesLiveWork(t *testing.T) {
	st := Store{Dir: t.TempDir()}
	old := time.Now().Add(-GCMaxAge - time.Hour)
	var scopes []Scope
	for i := 0; i < GCMaxFiles+5; i++ {
		s := testScope(t, fmt.Sprintf("old-%d", i))
		put(t, st, s, map[string]int{"i": i})
		_ = os.Chtimes(st.path(s), old, old)
		scopes = append(scopes, s)
	}
	fresh := testScope(t, "fresh")
	put(t, st, fresh, map[string]int{"i": -1})
	pending := testScope(t, "pending")
	put(t, st, pending, map[string]bool{"pending": true})
	_ = os.Chtimes(st.path(pending), old.Add(-time.Hour), old.Add(-time.Hour))
	foreign := filepath.Join(st.Dir, "sess-1234abcd.json")
	_ = os.WriteFile(foreign, []byte("{}"), 0o600)
	_ = os.Chtimes(foreign, old, old)

	keep := func(e Entry) bool { return strings.Contains(string(e.State), "pending") }
	if err := st.GC(time.Now(), keep); err != nil {
		t.Fatal(err)
	}
	gone := 0
	for _, s := range scopes {
		if _, err := os.Stat(st.path(s)); errors.Is(err, os.ErrNotExist) {
			gone++
		}
	}
	if gone != GCMaxFiles {
		t.Fatalf("one pass removed %d old states; want exactly %d", gone, GCMaxFiles)
	}
	for _, p := range []string{st.path(fresh), st.path(pending), foreign} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("%s should survive GC: %v", filepath.Base(p), err)
		}
	}
}

func TestRemoveDeletesStateAndLock(t *testing.T) {
	st := Store{Dir: t.TempDir()}
	s := testScope(t, "s1")
	put(t, st, s, map[string]int{"n": 1})
	if err := st.Remove(s); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{st.path(s), st.lock(s)} {
		if _, err := os.Stat(p); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s still present after Remove", filepath.Base(p))
		}
	}
	if err := (Store{Dir: filepath.Join(t.TempDir(), "absent")}).Remove(s); err != nil {
		t.Fatalf("Remove on an absent store: %v", err)
	}
}

func TestCanonicalCheckoutIsTheRepositoryRoot(t *testing.T) {
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo := filepath.Join(base, "repo")
	sub := filepath.Join(repo, "src", "pages")
	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(sub, link); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(base, "plain")
	if err := os.Mkdir(plain, 0o755); err != nil {
		t.Fatal(err)
	}
	for in, want := range map[string]string{sub: repo, link: repo, repo: repo, plain: plain} {
		got, err := CanonicalCheckout(in)
		if err != nil || got != want {
			t.Errorf("CanonicalCheckout(%s) = %q, %v; want %q", in, got, err, want)
		}
	}
	if _, err := CanonicalCheckout("relative"); err == nil {
		t.Error("relative directory accepted")
	}
}

func TestPinCheckoutKeepsTheFirstCheckout(t *testing.T) {
	st := Store{Dir: t.TempDir()}
	first := testScope(t, "s1")
	moved := first
	moved.Checkout = "/work/example-backend"
	got, err := st.PinCheckout(first)
	if err != nil || got != first {
		t.Fatalf("first pin = %+v, %v; want the first checkout", got, err)
	}
	got, err = st.PinCheckout(moved)
	if err != nil || got.Checkout != first.Checkout {
		t.Fatalf("a later hook from another directory got %q, %v; want the pinned %q", got.Checkout, err, first.Checkout)
	}
	other := moved
	other.SessionID = "s2"
	if got, _ := st.PinCheckout(other); got.Checkout != other.Checkout {
		t.Fatalf("another session inherited a pin: %q", got.Checkout)
	}
	if err := st.Remove(first); err != nil {
		t.Fatal(err)
	}
	if got, _ := st.PinCheckout(moved); got.Checkout != moved.Checkout {
		t.Fatalf("Remove left the pin behind: %q", got.Checkout)
	}
}

func TestPinCheckoutRaceHasOneWinner(t *testing.T) {
	st := Store{Dir: t.TempDir()}
	base := testScope(t, "race")
	const n = 16
	got := make([]string, n)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			s := base
			s.Checkout = fmt.Sprintf("/work/c%d", i)
			p, err := st.PinCheckout(s)
			if err != nil {
				t.Error(err)
			}
			got[i] = p.Checkout
		}(i)
	}
	wg.Wait()
	for _, c := range got {
		if c != got[0] {
			t.Fatalf("racing first hooks disagree on the checkout: %q", got)
		}
	}
}

func TestGCDropsStalePinsOnlyWithoutState(t *testing.T) {
	st := Store{Dir: t.TempDir()}
	old := time.Now().Add(-GCMaxAge - time.Hour)
	live, dead := testScope(t, "live"), testScope(t, "dead")
	for _, s := range []Scope{live, dead} {
		if _, err := st.PinCheckout(s); err != nil {
			t.Fatal(err)
		}
		_ = os.Chtimes(st.pinPath(s), old, old)
	}
	put(t, st, live, map[string]int{"n": 1})
	if err := st.GC(time.Now(), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(st.pinPath(live)); err != nil {
		t.Fatalf("a pin whose state is stored was collected: %v", err)
	}
	if _, err := os.Stat(st.pinPath(dead)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a week-old pin with no state survived GC: %v", err)
	}
}

func TestPinnedReadsTheFirstCheckoutWithoutWriting(t *testing.T) {
	st := Store{Dir: t.TempDir()}
	first := testScope(t, "s1")
	query := first
	query.Checkout = ""
	if _, ok := st.Pinned(query); ok {
		t.Fatal("a session no hook pinned was found")
	}
	if entries, _ := os.ReadDir(st.Dir); len(entries) != 0 {
		t.Fatalf("looking up a pin wrote %d files", len(entries))
	}
	if _, err := st.PinCheckout(first); err != nil {
		t.Fatal(err)
	}
	if got, ok := st.Pinned(query); !ok || got != first {
		t.Fatalf("Pinned = %+v, %v; want %+v", got, ok, first)
	}
	otherAgent := query
	otherAgent.AgentID = "another-agent"
	if _, ok := st.Pinned(otherAgent); ok {
		t.Fatal("another agent's pin was used")
	}
}
