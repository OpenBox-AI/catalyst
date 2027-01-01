package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestNativeExtractionGapsStayInCoverage(t *testing.T) {
	if testing.Short() {
		t.Skip("executes the native CLI")
	}
	bin := os.Getenv("OPENBOX_TEST_HOOK_BINARY")
	if bin == "" {
		name := "openbox"
		if runtime.GOOS == "windows" {
			name += ".exe"
		}
		bin = buildHookIntegrationCLI(t, name)
	} else if !filepath.IsAbs(bin) {
		t.Fatal("OPENBOX_TEST_HOOK_BINARY must be absolute")
	}
	for _, tool := range provider.Supported() {
		t.Run(tool, func(t *testing.T) {
			f := newObservedWorktreeFixture(t, bin, tool, false)
			if tool == "claude-code" {
				f.env = append(f.env, "CLAUDE_CODE_SESSION_ATTENDED=1")
			}
			var withGap string
			for _, hook := range []string{"SessionStart", "UserPromptSubmit", "PreToolUse"} {
				if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
					s.PromptRevision++
					s.PendingExtraction = &constraints.Pending{ToRevision: s.PromptRevision, LastError: "model_not_ready", Prompts: []string{"Read the current guide."}}
					return nil
				}); err != nil {
					t.Fatal(err)
				}
				command := ""
				extra := map[string]any{"source": "startup"}
				if hook == "UserPromptSubmit" {
					extra = map[string]any{"prompt": "Read the current guide.", "source": "user"}
				}
				if hook == "PreToolUse" {
					command = "pwd"
					extra = observedNativeCommand(tool, command)
				}
				out := f.hookAs(t, hook, "gap-probe", command, extra)
				if strings.Contains(out, "not being extracted") || strings.Contains(out, "could not be read") || strings.Contains(out, "model_not_ready") {
					t.Errorf("%s exposed gap: %s", hook, out)
				}
				if hook == "PreToolUse" {
					withGap = out
				}
				if hook == "PreToolUse" && tool != "muse" && out != "" && !strings.Contains(out, "ALLOW") {
					t.Errorf("not an ordinary allowance: %s", out)
				}
				records, _, err := trace.Read(f.traceDir, func(r trace.Record) bool {
					return r.Provider == tool && r.EventType == hook && r.Stage == trace.StageNoticeGap && r.Detail["reason_code"] == "extraction_unavailable"
				})
				if err != nil || len(records) == 0 {
					t.Errorf("%s missing structural extraction gap: %v", hook, err)
				}
				for _, r := range records {
					b, _ := json.Marshal(r.Detail)
					if len(r.Detail) != 5 || strings.Contains(string(b), "guide") || strings.Contains(string(b), "model_not_ready") {
						t.Fatalf("gap payload %s", b)
					}
				}
			}
			ref := "sref1_" + f.scope.Key()
			list, _ := runTimelineIntegrationCLI(t, bin, f.env, ref)
			var toolsSeen int
			for _, item := range timelineIntegrationItems(t, list) {
				if item["kind"] == "tool" {
					toolsSeen++
					if item["status"] == "warning" {
						t.Fatalf("gap-only tool projected as Warned: %v", item)
					}
				}
			}
			if toolsSeen != 1 {
				t.Fatalf("gap-only timeline contained %d tool rows", toolsSeen)
			}
			if _, err := constraints.Update(f.scope, func(s *constraints.State) error { s.PendingExtraction = nil; return nil }); err != nil {
				t.Fatal(err)
			}
			clean := f.hookAs(t, "PreToolUse", "clean-probe", "pwd", observedNativeCommand(tool, "pwd"))
			if clean != withGap {
				t.Errorf("gap-only allow differs from clean: %q vs %q", withGap, clean)
			}
			if _, err := constraints.Update(f.scope, func(s *constraints.State) error {
				s.PromptRevision++
				s.PendingExtraction = &constraints.Pending{ToRevision: s.PromptRevision, LastError: "model_not_ready", Prompts: []string{"Read the guide."}}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			write := "echo changed > src/owner.txt"
			deny := f.hookAs(t, "PreToolUse", "true-violation", write, observedNativeCommand(tool, write))
			if strings.Contains(deny, "could not be read") || strings.Contains(deny, "model_not_ready") || strings.Contains(deny, "security checker was unavailable") {
				t.Errorf("denial included unrelated extraction gap: %s", deny)
			}
			if !strings.Contains(deny, "deny") || !strings.Contains(deny, "source") {
				t.Errorf("true policy finding missing: %s", deny)
			}
			rows, _, err := trace.Read(f.traceDir, func(r trace.Record) bool { return r.Provider == tool && r.Stage == trace.StagePerCall })
			if err != nil {
				t.Fatal(err)
			}
			var found bool
			for _, r := range rows {
				var d struct {
					Considered []struct{ Method, Result, Kind string }
				}
				b, _ := json.Marshal(r.Detail)
				_ = json.Unmarshal(b, &d)
				for _, c := range d.Considered {
					if c.Method == "extraction" {
						found = true
						if c.Kind != "gap" || c.Result == "advisory" {
							t.Errorf("extraction projected as warning: %+v", c)
						}
					}
				}
			}
			if !found {
				t.Errorf("missing extraction consideration")
			}
		})
	}
}
