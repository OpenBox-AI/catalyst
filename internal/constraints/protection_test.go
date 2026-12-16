package constraints

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func protectionScope(t *testing.T) Scope {
	t.Helper()
	isolate(t)
	return scopeIn(Canonical(t.TempDir()), "protected")
}
func TestProtectionSetCASAndIndependentSession(t *testing.T) {
	scope := protectionScope(t)
	s, err := SetProtection(context.Background(), scope, 0, []string{".github/workflows/**"}, ProtectionUntilSessionEnd)
	if err != nil {
		t.Fatal(err)
	}
	if s.Protection.Revision != 1 || len(s.Protection.Presets) != 1 {
		t.Fatalf("state: %+v", s.Protection)
	}
	if _, err := SetProtection(context.Background(), scope, 0, []string{"other/**"}, ProtectionUntilSessionEnd); !errors.Is(err, ErrProtectionRevision) {
		t.Fatalf("stale: %v", err)
	}
	changes := []FileChange{{Path: filepath.Join(scope.Checkout, ".github/workflows/test.yml"), Coverage: CoverageFull}}
	if len(CheckProtection(s, changes)) != 1 {
		t.Fatal("covered write passed")
	}
	other, _ := Load(scopeIn(scope.Checkout, "other"))
	if len(CheckProtection(other, changes)) != 0 {
		t.Fatal("leaked to other session")
	}
	var wg sync.WaitGroup
	winners := make(chan bool, 2)
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := SetProtection(context.Background(), scope, 1, []string{"src/**"}, ProtectionUntilSessionEnd)
			winners <- err == nil
		}()
	}
	wg.Wait()
	close(winners)
	n := 0
	for ok := range winners {
		if ok {
			n++
		}
	}
	if n != 1 {
		t.Fatalf("CAS winners %d", n)
	}
}
func TestProtectionPathsAndWaivers(t *testing.T) {
	scope := protectionScope(t)
	if err := os.MkdirAll(filepath.Join(scope.Checkout, "private"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("private", filepath.Join(scope.Checkout, "alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("absent", filepath.Join(scope.Checkout, "broken")); err != nil {
		t.Fatal(err)
	}
	s, err := SetProtection(context.Background(), scope, 0, []string{"private/**"}, ProtectionUntilSessionEnd)
	if err != nil {
		t.Fatal(err)
	}
	s.OnTimeout = OnTimeoutAllow
	for _, fc := range []FileChange{
		{Path: filepath.Join(scope.Checkout, "alias/new"), Coverage: CoverageFull},
		{Path: filepath.Join(scope.Checkout, "safe"), OldPath: filepath.Join(scope.Checkout, "private/old"), Op: OpRename, Coverage: CoverageFull},
		{Path: filepath.Join(scope.Checkout, "PRIVATE/new"), Coverage: CoverageFull},
		{Path: filepath.Join(scope.Checkout, "broken/new"), Coverage: CoverageFull},
		{Coverage: CoverageUnavailable},
	} {
		if len(CheckProtection(s, []FileChange{fc})) == 0 {
			t.Errorf("bypass: %+v", fc)
		}
	}
	for _, p := range []string{"../outside", "/absolute", "src/../../out", "", "a\\b", "a/**b", "a\nfile"} {
		if _, err := SetProtection(context.Background(), scope, 1, []string{p}, ProtectionUntilSessionEnd); err == nil {
			t.Errorf("accepted %q", p)
		}
	}
}
func TestProtectionLifecycleAndGC(t *testing.T) {
	scope := protectionScope(t)
	s, err := SetProtection(context.Background(), scope, 0, []string{"src/**"}, ProtectionUntilSessionEnd)
	if err != nil {
		t.Fatal(err)
	}
	GC(scope.Provider, time.Now().Add(30*24*time.Hour))
	s, err = Load(scope)
	if err != nil || s.Protection == nil {
		t.Fatalf("GC lost active protection: %v", err)
	}
	if err := StartProtection(scope, false); err != nil {
		t.Fatal(err)
	}
	if own, err := Load(scope); err != nil || len(CheckProtection(own, []FileChange{{Coverage: CoverageUnavailable}})) == 0 {
		t.Fatal("reconnect lost protection")
	}
	if err := Seal(scope, SealReasonClear); err != nil {
		t.Fatal(err)
	}
	s, _ = Load(scope)
	if s.Protection.Revision != 2 || s.Protection.Presets[0].Status != "expired" {
		t.Fatalf("end: %+v", s.Protection)
	}
	own, ok := Adopt(scope, time.Now())
	if ok || len(CheckProtection(own, []FileChange{{Coverage: CoverageUnavailable}})) != 0 {
		t.Fatal("same-id clear revived protection")
	}
}
func TestProtectionUnsupportedStateNeverReset(t *testing.T) {
	scope := protectionScope(t)
	st, _ := sessionstate.StoreFor(scope.Provider)
	for _, raw := range []string{`{"protection":{"schema_version":999,"revision":1,"presets":[]}}`, `{"protection":"broken"}`} {
		_, err := st.Update(context.Background(), scope, func(json.RawMessage, string) (json.RawMessage, error) { return json.RawMessage(raw), nil })
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Load(scope); err == nil {
			t.Fatal("unsupported state loaded")
		}
		if _, err := Update(scope, func(s *State) error { s.Protection = nil; return nil }); err == nil {
			t.Fatal("unsupported state overwritten")
		}
		got, _ := st.Load(scope)
		if string(got) != raw {
			t.Fatal("state changed")
		}
	}
}
func TestProtectionHistoryAndStorageReserve(t *testing.T) {
	scope := protectionScope(t)
	revision := 0
	for range 80 {
		s, err := SetProtection(context.Background(), scope, revision, []string{"src/**"}, ProtectionUntilSessionEnd)
		if err != nil {
			t.Fatal(err)
		}
		s, err = RemoveProtection(context.Background(), scope, s.Protection.Revision, s.Protection.Presets[len(s.Protection.Presets)-1].ID)
		if err != nil {
			t.Fatal(err)
		}
		revision = s.Protection.Revision
	}
	s, _ := Load(scope)
	if len(s.Protection.Presets) > ProtectionHistoryLimit {
		t.Fatal("history unbounded")
	}
	_, err := Update(scope, func(s *State) error { s.HistoryGap = strings.Repeat("x", sessionstate.MaxFileBytes); return nil })
	if err == nil {
		t.Fatal("oversize state accepted")
	}
}

func TestProtectionAncestorsAndPolicyInvalidation(t *testing.T) {
	scope := protectionScope(t)
	_, err := Update(scope, func(s *State) error {
		s.DesktopTurnNonce = "before"
		s.Verdicts = []CachedVerdict{{}}
		AddConstraint(s, "do not edit policy", SourceCLI)
		s.Accepted.Constraints[0].Check = &Check{Kind: KindPathScope, Status: CheckConfirmed, Root: scope.Checkout, Deny: []string{filepath.Join(scope.Checkout, "policy/**")}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	s, err := SetProtection(context.Background(), scope, 0, []string{"private/deep/**"}, ProtectionUntilSessionEnd)
	if err != nil {
		t.Fatal(err)
	}
	if s.DesktopTurnNonce == "before" || len(s.Verdicts) != 0 {
		t.Fatal("cached authority survived mutation")
	}
	for _, op := range []string{OpRename, OpDelete} {
		fc := FileChange{Path: filepath.Join(scope.Checkout, "elsewhere"), OldPath: filepath.Join(scope.Checkout, "private"), Op: op, Coverage: CoverageFull}
		if len(CheckProtection(s, []FileChange{fc})) == 0 {
			t.Fatalf("ancestor %s passed", op)
		}
	}
	d := Decide(s, []FileChange{{Coverage: CoverageUnavailable}}, Attempt{})
	d.NotifyExtracted()
	if !d.Deny || !strings.Contains(d.Reason, "Session file protection") {
		t.Fatal("notify weakened protection")
	}
	s, err = RemoveProtection(context.Background(), scope, 1, s.Protection.Presets[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	if !Decide(s, []FileChange{{Path: filepath.Join(scope.Checkout, "policy/file"), Coverage: CoverageFull}}, Attempt{}).Deny {
		t.Fatal("removal weakened inherited constraint")
	}
}
func TestProtectionMalformedContainingStateRetained(t *testing.T) {
	scope := protectionScope(t)
	_, err := SetProtection(context.Background(), scope, 0, []string{"src/**"}, ProtectionUntilSessionEnd)
	if err != nil {
		t.Fatal(err)
	}
	st, _ := sessionstate.StoreFor(scope.Provider)
	raw, _ := st.Load(scope)
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	fields["prompt_revision"] = json.RawMessage(`"invalid"`)
	bad, _ := json.Marshal(fields)
	_, err = st.Update(context.Background(), scope, func(json.RawMessage, string) (json.RawMessage, error) { return bad, nil })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Update(scope, func(s *State) error { s.HistoryGap = "changed"; return nil }); err == nil {
		t.Fatal("malformed containing state reset protection")
	}
}

func TestProtectionBoundsAndNearLimitRemoval(t *testing.T) {
	scope := protectionScope(t)
	if _, err := SetProtection(context.Background(), scope, 0, make([]string, 33), ProtectionUntilSessionEnd); err == nil {
		t.Fatal("path count unbounded")
	}
	var s State
	var err error
	for i := 0; i < ProtectionActiveLimit; i++ {
		s, err = SetProtection(context.Background(), scope, i, []string{"src/**"}, ProtectionUntilSessionEnd)
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := SetProtection(context.Background(), scope, 32, []string{"src/**"}, ProtectionUntilSessionEnd); err == nil {
		t.Fatal("active preset count unbounded")
	}
	s, err = Update(scope, func(s *State) error { s.HistoryGap = strings.Repeat("x", sessionstate.MaxFileBytes-40000); return nil })
	if err != nil {
		t.Fatal(err)
	}
	id := s.Protection.Presets[0].ID
	s, err = RemoveProtection(context.Background(), scope, 32, id)
	if err != nil {
		t.Fatalf("near-limit remove: %v", err)
	}
	if ActiveProtectionCount(s) != 31 {
		t.Fatal("active enforcement evicted")
	}
	if err := Seal(scope, "exit"); err != nil {
		t.Fatalf("near-limit end: %v", err)
	}
}

func TestProtectionExpiryAuditedBeforeHistoryCompaction(t *testing.T) {
	scope := protectionScope(t)
	dir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
	s, err := SetProtection(context.Background(), scope, 0, []string{"long-lived/**"}, ProtectionUntilSessionEnd)
	if err != nil {
		t.Fatal(err)
	}
	for range 70 {
		s, err = SetProtection(context.Background(), scope, s.Protection.Revision, []string{"short-lived/**"}, ProtectionUntilSessionEnd)
		if err != nil {
			t.Fatal(err)
		}
		s, err = RemoveProtection(context.Background(), scope, s.Protection.Revision, s.Protection.Presets[len(s.Protection.Presets)-1].ID)
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := Seal(scope, "exit"); err != nil {
		t.Fatal(err)
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, f := range files {
		b, _ := os.ReadFile(filepath.Join(dir, f.Name()))
		if strings.Contains(string(b), `"outcome":"expired"`) {
			found = true
		}
	}
	if !found {
		t.Fatal("expiry audit lost during optional history compaction")
	}
}

func TestProtectionWildcardDirectoryAncestors(t *testing.T) {
	scope := protectionScope(t)
	for _, pattern := range []string{"private/*/secret.txt", "private/?eam/secret.txt", "private/[tu]eam/secret.txt", "private/**/secret.txt"} {
		s, err := SetProtection(context.Background(), scope, ProtectionViewOf(mustProtectionLoad(t, scope)).Revision, []string{pattern}, ProtectionUntilSessionEnd)
		if err != nil {
			t.Fatal(err)
		}
		fc := FileChange{Path: filepath.Join(scope.Checkout, "private/team"), Op: OpDelete, Coverage: CoverageFull}
		if len(CheckProtection(s, []FileChange{fc})) == 0 {
			t.Errorf("ancestor bypass: %s", pattern)
		}
	}
}
func mustProtectionLoad(t *testing.T, scope Scope) State {
	t.Helper()
	s, err := Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	return s
}
func TestProtectionGCUnreadableRetainsDeny(t *testing.T) {
	scope := protectionScope(t)
	s, err := SetProtection(context.Background(), scope, 0, []string{"src/**"}, ProtectionUntilSessionEnd)
	if err != nil {
		t.Fatal(err)
	}
	_ = s
	p := statePath(t, scope)
	bad := []byte(`{"schema_version":999}`)
	if err := os.WriteFile(p, bad, 0600); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-30 * 24 * time.Hour)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
	GC(scope.Provider, time.Now())
	got, err := os.ReadFile(p)
	if err != nil || string(got) != string(bad) {
		t.Fatalf("GC removed unknown protection: %s %v", got, err)
	}
	loaded, err := Load(scope)
	if err != nil || loaded.Recovery == nil {
		t.Fatalf("lost failclosed state: %+v %v", loaded, err)
	}
}

func TestProtectionMatcherBoundedAndCompatible(t *testing.T) {
	for _, tc := range []struct {
		pattern, candidate string
		descendant, want   bool
	}{
		{"private/*/secret.txt", "private/team", true, true},
		{"private/?eam/secret.txt", "private/team", true, true},
		{"private/[tu]eam/secret.txt", "private/team", true, true},
		{"private/**/secret.txt", "private/a/b", true, true},
		{"private/*/secret.txt", "public/team", true, false},
		{"private/*/secret.txt", "private/team", false, false},
		{"private/**/secret.txt", "private/secret.txt", false, true},
		{"private/*/secret.txt", "private/team/secret.txt", false, true},
		{strings.Repeat("**/a/", 30) + "z", strings.Repeat("a/", 60) + "b", false, false},
	} {
		if got := protectionPatternMatches(tc.pattern, tc.candidate, tc.descendant); got != tc.want {
			t.Errorf("%s %s %v got %v", tc.pattern, tc.candidate, tc.descendant, got)
		}
	}
}
