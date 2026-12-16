package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/lmstrace"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestLMSTraceCompactAndDetailedViews(t *testing.T) {
	dir := t.TempDir()
	// A page is cut at its as_of, which is now to the second, so the records
	// are written a little before it.
	at := time.Now().Add(-2 * time.Second)
	writeTraceDay(t, dir, at, []trace.Record{{SessionID: "s", Stage: "hook.in", Detail: map[string]any{"unrelated": "large agent payload"}}})
	writeTraceDay(t, filepath.Join(dir, "lms"), at, []trace.Record{
		{SessionID: "s", RequestID: "request-42", Stage: "lms.model.input", Summary: "session_goal revision=2", Detail: map[string]any{"prompt": "detailed model prompt"}},
		{SessionID: "other", Stage: "lms.model.input", Detail: map[string]any{"prompt": "other session"}},
	})
	for _, bodies := range []bool{false, true} {
		a, out, errb := testApp(nil)
		args := []string{"s", "--lms", "--dir", dir}
		if bodies {
			args = append(args, "--json", "--bodies")
		}
		if code := a.runTrace(args); code != exitOK {
			t.Fatalf("exit=%d %s", code, errb)
		}
		if !strings.Contains(out.String(), "revision=2") || strings.Contains(out.String(), "large agent payload") || strings.Contains(out.String(), "other session") {
			t.Fatalf("wrong filter: %s", out)
		}
		if strings.Contains(out.String(), "detailed model prompt") != bodies {
			t.Fatalf("wrong detail mode: %s", out)
		}
	}
}

func TestLMSTraceSwitchPersistsPrivately(t *testing.T) {
	t.Setenv("OPENBOX_HOME", t.TempDir())
	for _, mode := range []string{"on", "off"} {
		a, _, errb := testApp(nil)
		if code := a.runLMSTrace([]string{mode}); code != exitOK {
			t.Fatalf("exit=%d %s", code, errb)
		}
		if lmstrace.Enabled() != (mode == "on") {
			t.Fatal("switch not persisted")
		}
		path, _ := lmstrace.ConfigPath()
		fi, err := os.Stat(path)
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("config not private: %v", err)
		}
	}
}
