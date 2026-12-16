package hookflow

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func TestSessionWarningsFailedRequiredResponseRaisesFault(t *testing.T) {
	t.Setenv(devconfig.EnvHome, t.TempDir())
	w, warn, finish := WithSessionWarnings(nil, discard(), "PreToolUse", "codex", "required-test", true)
	output := w.(*sessionWarningOutput)
	output.required = true
	_, _ = output.WriteString(`{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"A developer must acknowledge rule 42."}}`)
	warn("This is an advisory.")
	defer func() {
		if _, ok := recover().(Fault); !ok {
			t.Fatal("undelivered native approval requirement did not raise a hook fault")
		}
	}()
	finish()
}

func TestModelWarningQueueIsScopedAndConsumedOnce(t *testing.T) {
	t.Setenv(devconfig.EnvHome, t.TempDir())
	logger := loggerOrDiscard(nil)
	var out bytes.Buffer
	_, warn, finish := WithSessionWarnings(&out, logger, "PermissionRequest", "codex", "thread-1", false)
	warn(warningText("rule-17", "Write", "The file is outside the allowed area.", "Use the permitted directory."))
	finish()
	if out.Len() != 0 {
		t.Fatalf("the permission-request hook changed its output: %q", out.String())
	}
	for _, identity := range [][2]string{{"muse", "thread-1"}, {"codex", "thread-2"}} {
		_, _, finish := WithSessionWarnings(&out, logger, "PostToolUse", identity[0], identity[1], true)
		finish()
		if out.Len() != 0 {
			t.Fatalf("warning escaped its provider and session scope: %q", out.String())
		}
	}
	w, _, finish := WithSessionWarnings(&out, logger, "PostToolUse", "codex", "thread-1", true)
	if err := WriteContext(w, "PostToolUse", "Other model context", ""); err != nil {
		t.Fatal(err)
	}
	finish()
	var result map[string]struct {
		AdditionalContext string `json:"additionalContext"`
	}
	if err := json.Unmarshal(out.Bytes(), &result); err != nil || len(result) != 1 {
		t.Fatalf("warning should merge into one context-only line: %q, %v", out.String(), err)
	}
	context := result["hookSpecificOutput"].AdditionalContext
	for _, part := range []string{"Other model context", "rule-17", "Why:", "Next:"} {
		if !strings.Contains(context, part) {
			t.Fatalf("model context is missing %q: %q", part, context)
		}
	}
	out.Reset()
	_, _, finish = WithSessionWarnings(&out, logger, "PostToolUse", "codex", "thread-1", true)
	finish()
	if out.Len() != 0 {
		t.Fatalf("warning was delivered twice: %q", out.String())
	}
}

func TestExpiredWarningsNeitherReplayNorAccumulate(t *testing.T) {
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	logger := loggerOrDiscard(nil)
	dir := filepath.Join(home, "warning-delivery")
	stale := func(session string) string {
		queueWarnings(logger, "codex", session, "stale model context")
		var path string
		withWarningQueue(logger, "codex", session, func(p string) error {
			path = p
			dated := warningCutoff(time.Now()).Add(-time.Hour)
			return os.Chtimes(p, dated, dated)
		})
		return path
	}
	direct := stale("thread-old")
	var out bytes.Buffer
	_, _, finish := WithSessionWarnings(&out, logger, "PostToolUse", "codex", "thread-old", true)
	finish()
	if out.Len() != 0 {
		t.Fatalf("expired context replayed: %s", out.String())
	}
	if _, err := os.Stat(direct); !os.IsNotExist(err) {
		t.Fatalf("stale warning file remains: %v", err)
	}
	abandoned := stale("thread-abandoned")
	queueWarnings(logger, "codex", "thread-current", "current model context")
	if _, err := os.Stat(abandoned); !os.IsNotExist(err) {
		t.Fatalf("an abandoned queue was left behind: %v", err)
	}
	files, err := os.ReadDir(dir)
	if err != nil || len(files) == 0 {
		t.Fatalf("cleanup removed the active queue: %v", err)
	}
	_, _, finish = WithSessionWarnings(&out, logger, "PostToolUse", "codex", "thread-current", true)
	finish()
	if !strings.Contains(out.String(), "current model context") {
		t.Fatalf("the current warning did not survive cleanup: %q", out.String())
	}
}

func TestCombinedModelContextFitsMuseWireLimit(t *testing.T) {
	t.Setenv(devconfig.EnvHome, t.TempDir())
	const museLimit = 16 << 10
	var out bytes.Buffer
	body, add, finish := WithSessionWarnings(&out, loggerOrDiscard(nil), "UserPromptSubmit", "muse", "long-context", true, WarningOutputPolicy{MaxBytes: museLimit})
	goal := strings.Repeat("日本語<goal>\\\"\t ", 2000)
	if err := WriteContext(body, "UserPromptSubmit", goal, "Retained model context notice"); err != nil {
		t.Fatal(err)
	}
	warn := warningText("rule-17", "the proposed change", strings.Repeat("<finding>\\\"\t", 430), "Use the approved path.")
	add(warn)
	finish()
	if out.Len() >= museLimit || !utf8.Valid(out.Bytes()) {
		t.Fatalf("lossy or oversized provider response: %d bytes", out.Len())
	}
	var got struct {
		SystemMessage string `json:"systemMessage"`
		Output        struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.SystemMessage != "Retained model context notice" || got.Output.Event != "UserPromptSubmit" {
		t.Fatalf("merge altered existing provider fields: %+v", got)
	}
	suffix, ok := strings.CutPrefix(got.Output.Context, warn+"\n\n")
	if !ok || suffix == "" || suffix == goal || !strings.HasPrefix(goal, suffix) || strings.ContainsRune(suffix, '\ufffd') {
		t.Fatal("warning did not survive whole alongside a valid prefix of the existing goal")
	}
}
