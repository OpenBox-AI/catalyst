package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Muse clears the environment a hook runs in, so a checker run's hook is
// recognized by launcher proof, never by its folder. A Muse session started
// in a folder merely named like a checker profile stays governed: its hooks
// trace and dispatch.
func TestMuseHookInLookAlikeCheckerProfileStaysGoverned(t *testing.T) {
	profile, err := os.MkdirTemp("", "openbox-inference-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(profile) })
	work := filepath.Join(profile, "work")
	if err := os.Mkdir(work, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENBOX_HOME", filepath.Join(t.TempDir(), "store"))
	t.Setenv("OPENBOX_INFERENCE_CHILD", "")
	traceDir := filepath.Join(t.TempDir(), "trace")
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: traceDir}))
	a, _, _ := testApp(nil)
	a.stdin = strings.NewReader(`{"session_id":"look-alike","cwd":` + strconv.Quote(work) + `,"hook_event_name":"Stop"}`)
	a.run([]string{"hook", lms.Muse, "Stop"})
	if _, err := os.Stat(traceDir); err != nil {
		t.Fatalf("a look-alike profile's hook was dropped instead of governed: %v", err)
	}
}
