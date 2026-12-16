package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

var peersSessionRef = regexp.MustCompile(`sref1_[0-9a-f]{64}`)

// The documents the desktop's Live Now panel reads and runs, pinned byte
// for byte; desktop/scripts/sync-fixtures.sh copies them into the UI's tests.
func TestSessionPeersJSONGoldens(t *testing.T) {
	if os.Getenv("OPENBOX_UPDATE_GOLDENS") != "1" {
		t.Setenv("OPENBOX_UPDATE_GOLDENS", "")
	}
	isolateHome(t)
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	multiplayerClock = func() time.Time { return at }
	t.Cleanup(func() { multiplayerClock = nil })
	root := seedDemoSession(t, "sess-a")
	b := goalScope(t, "sess-b", root)
	if _, err := constraints.QueuePrompt(b, "carry on"); err != nil {
		t.Fatal(err)
	}
	s, _ := multiplayerStore()
	if _, err := s.Touch(goalScopeOf(t, "sess-a")); err != nil {
		t.Fatal(err)
	}
	at = at.Add(time.Minute)
	if _, err := s.Touch(b); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddEdits(b, []string{filepath.Join(root, "web", "login.tsx")}); err != nil {
		t.Fatal(err)
	}
	at = at.Add(time.Minute)
	normalize := func(out string) string {
		out = strings.ReplaceAll(out, root, "/tmp/repo")
		return peersSessionRef.ReplaceAllString(out, "sref1_"+strings.Repeat("0", 64))
	}
	golden := func(name string, args ...string) {
		t.Helper()
		a, out, errb := testApp(nil)
		if code := a.run(args); code != exitOK {
			t.Fatalf("%v = %d %s", args, code, errb)
		}
		todayGolden(t, "session/"+name+".json.golden", normalize(out.String()))
	}
	golden("handoff", "session", "handoff", "--from", "sess-a", "--to", "sess-b", "--json")
	golden("peers", "session", "peers", "--json")
}
