package managed

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pelletier/go-toml/v2"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/codex"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// codexTemplateTimeouts is the per-event timeout `openbox init --provider
// codex` writes (codex/installer.go timeoutFor): the gated events get the 30 s
// ceiling the hook budgets 29 s of, SessionEnd the 3 s Codex clamps it to, and
// every other event 5 s. The managed template must declare the same, or a
// managed hook is killed mid-evaluation and Codex lets the tool run.
var codexTemplateTimeouts = map[string]int64{
	"SessionStart":      5,
	"UserPromptSubmit":  30,
	"PreToolUse":        30,
	"PermissionRequest": 30,
	"PostToolUse":       5,
	"Stop":              5,
	"SubagentStart":     5,
	"SubagentStop":      5,
	"PreCompact":        5,
	"PostCompact":       5,
	"SessionEnd":        3,
}

type codexRequirementsDoc struct {
	AllowManagedHooksOnly *bool           `toml:"allow_managed_hooks_only"`
	Features              map[string]bool `toml:"features"`
	Hooks                 map[string]any  `toml:"hooks"`
}

func readCodexTemplate(t *testing.T) []byte {
	t.Helper()
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(self), "..", "..", "..", "deployments", "managed", "codex", "requirements.toml"))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestCodexRequirementsTemplate_DeclaresGatedHooksWithCeilingTimeout the
// shipped requirements.toml pins the hooks feature on, never shuts off the
// developer's own hooks (no allow_managed_hooks_only), and declares one
// OpenBox managed handler per Codex event in the [hooks] shape Codex 0.166.0
// reads (ManagedHooksRequirementsToml: [[hooks.<Event>]] matcher groups with
// [[hooks.<Event>.hooks]] command handlers).
func TestCodexRequirementsTemplate_DeclaresGatedHooksWithCeilingTimeout(t *testing.T) {
	raw := readCodexTemplate(t)
	var doc codexRequirementsDoc
	if err := toml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("requirements.toml does not parse: %v", err)
	}
	if doc.AllowManagedHooksOnly != nil {
		t.Errorf("allow_managed_hooks_only = %v; OpenBox never shuts off the developer's own hooks", *doc.AllowManagedHooksOnly)
	}
	deployed := []byte(strings.ReplaceAll(string(raw), "OPENBOX_BIN", "/usr/local/bin/openbox"))
	if !codex.ManagedRequirementsInstalled(deployed) || !codex.ManagedHooksPinned(deployed) {
		t.Error("the deployed template does not read as the Codex adapter's managed install")
	}
	if !doc.Features["hooks"] {
		t.Error("[features] hooks must be true")
	}
	if !mandates(ProviderCodex, raw) {
		t.Error("the shipped template must read as a mandate")
	}
	for event, want := range codexTemplateTimeouts {
		if gated := codex.HookName(event).Gated(); gated != (want == 30) {
			t.Errorf("%s: adapter gated=%v disagrees with the expected timeout %d", event, gated, want)
		}
		groups, _ := doc.Hooks[event].([]any)
		var handlers []map[string]any
		for _, g := range groups {
			group, _ := g.(map[string]any)
			for _, h := range asMaps(group["hooks"]) {
				handlers = append(handlers, h)
			}
		}
		if len(handlers) != 1 {
			t.Errorf("%s: %d handlers, want exactly 1", event, len(handlers))
			continue
		}
		h := handlers[0]
		cmd, _ := h["command"].(string)
		wantEnd := " hook codex " + codex.ManagedHookArg + " " + event
		if codex.HookName(event).Gated() {
			wantEnd += devconfig.CodexGateFallback
		}
		if h["type"] != "command" || !strings.HasSuffix(cmd, wantEnd) {
			t.Errorf("%s: handler %v, want type command running `hook codex --managed %s`", event, h, event)
		}
		if got, _ := h["timeout"].(int64); got != want {
			t.Errorf("%s: timeout %v, want %d", event, h["timeout"], want)
		}
	}
	for event := range doc.Hooks {
		if _, known := codexTemplateTimeouts[event]; !known && event != "managed_dir" && event != "windows_managed_dir" {
			t.Errorf("[hooks] declares %q, which the adapter does not handle", event)
		}
	}
}

// TestMandates_CodexManagedHookIsAMandateOnItsOwn: Codex runs a managed
// handler without hook trust and no user or project config can remove it, so
// an OpenBox `hook codex` handler under [hooks] is a mandate by itself,
// without allow_managed_hooks_only (which OpenBox never sets); a flag with no
// OpenBox handler, or a handler that is not OpenBox's, is not.
func TestMandates_CodexManagedHookIsAMandateOnItsOwn(t *testing.T) {
	handler := func(command string) []byte {
		return []byte("[[hooks.PreToolUse]]\nmatcher = \"*\"\n\n[[hooks.PreToolUse.hooks]]\ntype = \"command\"\ncommand = " +
			command + "\ntimeout = 30\n")
	}
	if mandates(ProviderCodex, []byte("allow_managed_hooks_only = true\n")) {
		t.Error("allow_managed_hooks_only without an OpenBox handler must not count as a mandate")
	}
	if mandates(ProviderCodex, handler(`"/usr/local/bin/other-tool check"`)) {
		t.Error("a managed hook that is not OpenBox's is not an OpenBox mandate")
	}
	if !mandates(ProviderCodex, handler(`"\"/opt/openbox/bin/openbox\" hook codex --managed PreToolUse"`)) {
		t.Error("an OpenBox managed handler is a mandate without allow_managed_hooks_only")
	}
	if !mandates(ProviderCodex, handler(`"/opt/openbox/bin/openbox hook codex PreToolUse"`)) {
		t.Error("an OpenBox handler in the older form is still a mandate")
	}
	if mandates(ProviderCodex, []byte("[[hooks.PreToolUse]]\n[[hooks.PreToolUse.hooks\n")) {
		t.Error("a requirements file that does not parse imposes nothing")
	}
}

func asMaps(v any) []map[string]any {
	list, _ := v.([]any)
	out := make([]map[string]any, 0, len(list))
	for _, e := range list {
		if m, ok := e.(map[string]any); ok {
			out = append(out, m)
		}
	}
	return out
}
