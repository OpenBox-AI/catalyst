package muse

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func checkerProfile(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "openbox-inference-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	work := filepath.Join(dir, "work")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	return work
}

// A folder named like a checker profile proves nothing: without the
// launcher proof lms.MuseCheckerRun checks, the hook is governed as usual.
func TestCheckerHookKeepsLookAlikeProfiles(t *testing.T) {
	checker := checkerProfile(t)
	project := t.TempDir()
	wd := func(dir string) func() (string, error) { return func() (string, error) { return dir, nil } }
	payload := func(cwd string) string {
		return `{"session_id":"s","hook_event_name":"PreToolUse","cwd":` + strconv.Quote(cwd) + `}`
	}
	for _, tc := range []struct {
		name, stdin string
		getwd       func() (string, error)
		drop        bool
	}{
		{name: "working directory in a look-alike profile", stdin: payload(project), getwd: wd(checker)},
		{name: "payload cwd in a look-alike profile", stdin: payload(checker), getwd: wd(project)},
		{name: "a developer session", stdin: payload(project), getwd: wd(project)},
		{name: "unreadable working directory", stdin: payload(project), getwd: func() (string, error) { return "", errors.New("gone") }},
		{name: "not JSON", stdin: "not json " + checker, getwd: wd(project)},
		{name: "empty payload", stdin: "", getwd: wd(project)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			drop, rest := CheckerHook(strings.NewReader(tc.stdin), tc.getwd)
			if drop != tc.drop {
				t.Fatalf("drop = %v, want %v", drop, tc.drop)
			}
			if drop {
				return
			}
			// The engine must still read exactly what Muse sent.
			got, err := io.ReadAll(rest)
			if err != nil || string(got) != tc.stdin {
				t.Fatalf("replayed %q, %v", got, err)
			}
		})
	}
}
