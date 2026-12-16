package constraints

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

const (
	testTool     = "claude-code"
	testAgent    = "agent-test"
	testCheckout = "/work/obx"
)

// testRoots binds a test session id to its checkout: scopeIn records the
// binding and sc reuses it, so a helper that placed a session in a
// workspace keeps addressing the same store file. isolate clears it.
var (
	testRootsMu sync.Mutex
	testRoots   = map[string]string{}
)

// sc is the test session sid's scope: in the checkout scopeIn bound it to,
// else in the default checkout.
func sc(sid string) Scope {
	testRootsMu.Lock()
	root, ok := testRoots[sid]
	testRootsMu.Unlock()
	if !ok {
		root = testCheckout
	}
	return scopeIn(root, sid)
}

// scopeIn is sid's scope in checkout root, and binds sid to root.
func scopeIn(root, sid string) Scope {
	root = filepath.Clean(root)
	testRootsMu.Lock()
	testRoots[sid] = root
	testRootsMu.Unlock()
	return Scope{Provider: testTool, AgentID: testAgent, Checkout: root, SessionID: sid}
}

// statePath is where the store keeps scope's state.
func statePath(t *testing.T, scope Scope) string {
	t.Helper()
	dir, err := SessionsDir(scope.Provider)
	if err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, scope.Key()+".json")
}

func isolate(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	testRootsMu.Lock()
	testRoots = map[string]string{}
	testRootsMu.Unlock()
	return home
}

func captureLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	prev := logger.Load()
	SetLogger(log.New(&buf, "", 0))
	t.Cleanup(func() { SetLogger(prev) })
	return &buf
}

func TestSession_RoundTrip(t *testing.T) {
	home := isolate(t)
	sid := "sess/../a b"
	got, err := Load(sc(sid))
	if err != nil {
		t.Fatalf("Load of a missing state: %v", err)
	}
	if got.SessionID != sid || got.Tool != testTool || got.PromptRevision != 0 {
		t.Fatalf("missing state = %+v, want an empty state naming the session", got)
	}

	want, err := Update(sc(sid), func(s *State) error {
		s.ProjectRoot = "/work/obx"
		s.PromptRevision = 3
		s.Extracted.Goal = Goal{Text: "rework the OpenBox login page", Status: "active", AreaPaths: []string{"example-fe/**"}, Revision: 1}
		s.Extracted.Constraints = []Constraint{{UID: NewUID(), ID: "C-1", Text: "follow the design system", Source: SourceExtracted, Revision: 1}}
		s.PendingExtraction = &Pending{Prompts: []string{"p"}, ToRevision: 3, LastError: "rate_limited"}
		s.SealedAt = time.Date(2026, 11, 3, 1, 2, 3, 0, time.UTC)
		s.SealedReason = "clear"
		return nil
	})
	if err != nil {
		t.Fatalf("Update: %v", err)
	}
	if want.CreatedAt.IsZero() {
		t.Error("Update did not stamp CreatedAt on a new state")
	}
	back, err := Load(sc(sid))
	if err != nil {
		t.Fatal(err)
	}
	wantJSON, _ := json.Marshal(want)
	backJSON, _ := json.Marshal(back)
	if !bytes.Equal(wantJSON, backJSON) || back.PendingExtraction == nil || back.SealedAt.IsZero() {
		t.Fatalf("round trip:\n want %s\n  got %s", wantJSON, backJSON)
	}
	if len(back.Extracted.Constraints[0].UID) != 32 {
		t.Errorf("UID %q is not 128-bit hex", back.Extracted.Constraints[0].UID)
	}

	path := statePath(t, sc(sid))
	if filepath.Dir(path) != filepath.Join(home, testTool, "sessions") {
		t.Errorf("state file %s is not in the tool's sessions directory", path)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("state file not at %s: %v", path, err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("state file mode %v, want 0600", fi.Mode().Perm())
	}
	if name := filepath.Base(path); len(name) != 64+len(".json") || strings.ContainsAny(name, "/ ") {
		t.Errorf("state file name %q is not the scope's SHA-256", name)
	}
	if back.ProjectRoot != testCheckout || back.AgentID != testAgent {
		t.Errorf("scope fields = %q/%q, want the scope's checkout and agent", back.ProjectRoot, back.AgentID)
	}

	// A refusal from fn writes nothing and returns the state as it was.
	boom := errors.New("boom")
	if _, err := Update(sc(sid), func(s *State) error { s.PromptRevision = 99; return boom }); !errors.Is(err, boom) {
		t.Fatalf("Update with a failing fn = %v", err)
	}
	if again, _ := Load(sc(sid)); again.PromptRevision != 3 {
		t.Errorf("a failed update was written: revision %d", again.PromptRevision)
	}
}

func TestSession_ConcurrentUpdatesSerialise(t *testing.T) {
	isolate(t)
	const n = 24
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := Update(sc("sess-c"), func(s *State) error {
				s.PromptRevision++
				return nil
			})
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("Update: %v", err)
		}
	}
	got, err := Load(sc("sess-c"))
	if err != nil {
		t.Fatal(err)
	}
	if got.PromptRevision != n {
		t.Fatalf("PromptRevision = %d after %d concurrent increments: an update was lost", got.PromptRevision, n)
	}
}

func TestSession_NoWriteWhenUnchanged(t *testing.T) {
	isolate(t)
	sid := "sess-u"
	path := statePath(t, sc(sid))

	if _, err := Update(sc(sid), func(*State) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a no-op update on a new session wrote a file (stat %v)", err)
	}

	if _, err := Update(sc(sid), func(s *State) error { s.PromptRevision = 1; return nil }); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Update(sc(sid), func(s *State) error { s.PromptRevision = 1; return nil }); err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	// renameio replaces the inode on every write, so the same inode and
	// mtime prove nothing was written.
	if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
		t.Fatal("an update that changed nothing rewrote the state file")
	}
}

// A state file that cannot be this session's is never read back and never
// silently replaced by an empty state: Load reports a recovery state with
// nothing in it, and the next update quarantines the file and records the
// loss so the gate asks the developer to correct it.
func TestSession_CorruptStateRequiresCorrection(t *testing.T) {
	isolate(t)
	logs := captureLog(t)
	sid := "sess-x"
	path := statePath(t, sc(sid))
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := Load(sc(sid))
	if err != nil {
		t.Fatalf("Load of a corrupt state = %v, want a recovery state and no error", err)
	}
	if got.SessionID != sid || got.Recovery == nil || got.Extracted.Goal.Text != "" || len(got.Extracted.Constraints) != 0 {
		t.Fatalf("corrupt state = %+v, want an empty state that names the loss", got)
	}
	if lines := strings.Count(logs.String(), "\n"); lines != 1 {
		t.Fatalf("logged %d lines for one corrupt read, want exactly 1: %q", lines, logs.String())
	}
	if _, err := Update(sc(sid), func(s *State) error { s.PromptRevision = 1; return nil }); err != nil {
		t.Fatal(err)
	}
	fixed, _ := Load(sc(sid))
	if fixed.PromptRevision != 1 || fixed.Recovery == nil || fixed.Recovery.QuarantinedAs == "" {
		t.Fatalf("after the update: revision %d, recovery %+v; want the write and a recorded quarantine", fixed.PromptRevision, fixed.Recovery)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(path), fixed.Recovery.QuarantinedAs)); err != nil {
		t.Fatalf("quarantined copy %s missing: %v", fixed.Recovery.QuarantinedAs, err)
	}
}

func TestSession_GCBound(t *testing.T) {
	isolate(t)
	now := time.Now()
	old := now.Add(-8 * 24 * time.Hour)
	var olds []string
	for i := 0; i < 60; i++ {
		sid := fmt.Sprintf("old-%02d", i)
		if _, err := Update(sc(sid), func(s *State) error { s.PromptRevision = 1; return nil }); err != nil {
			t.Fatal(err)
		}
		p := statePath(t, sc(sid))
		if err := os.Chtimes(p, old, old); err != nil {
			t.Fatal(err)
		}
		olds = append(olds, p)
	}
	if _, err := Update(sc("fresh"), func(s *State) error { s.PromptRevision = 1; return nil }); err != nil {
		t.Fatal(err)
	}
	// Week-old but holding unprocessed prompts: unfinished work stays.
	if _, err := Update(sc("pending"), func(s *State) error {
		s.PendingExtraction = &Pending{Prompts: []string{"p"}, ToRevision: 1}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	pending := statePath(t, sc("pending"))
	_ = os.Chtimes(pending, old, old)
	dir := filepath.Dir(pending)
	stray := filepath.Join(dir, "notes.txt")
	if err := os.WriteFile(stray, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(stray, old, old)

	count := func() int {
		n := 0
		for _, p := range olds {
			if _, err := os.Stat(p); err == nil {
				n++
			}
		}
		return n
	}
	GC(testTool, now)
	if left := count(); left != 10 {
		t.Fatalf("%d old states left after one GC, want 10 (at most 50 removed per run)", left)
	}
	for _, keep := range []string{statePath(t, sc("fresh")), pending, stray} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("GC removed %s: %v", filepath.Base(keep), err)
		}
	}
	GC(testTool, now)
	if left := count(); left != 0 {
		t.Errorf("%d old states left after a second GC", left)
	}
	// A tool with no sessions directory is a no-op.
	GC("codex", now)
}

// A continued review is the same turn; an ordinary prompt starts a new one.
func TestStartRunClearsRemindersTold(t *testing.T) {
	var s State
	s.Run.RemindersTold = []string{"scout"}
	s.Run.ReviewReason = TextHash("review")
	if !StartRun(&s, "review") || len(s.Run.RemindersTold) != 1 {
		t.Fatal("continued review lost reminder state")
	}
	if StartRun(&s, "new prompt") || len(s.Run.RemindersTold) != 0 {
		t.Fatal("new prompt inherited reminder state")
	}
}
