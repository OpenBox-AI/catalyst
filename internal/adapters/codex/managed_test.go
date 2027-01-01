package codex

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// The admin-owned requirements.toml is IT's file. OpenBox appends one marked
// block after IT's content and never rewrites a byte outside it; these golden
// tests hold the merge to that.

const otherEngine = "/Users/Dev Person/.local/bin/openbox"

// itRequirementsWithFeatures has IT's top-level mandate keys, comments, an IT
// [features] table that already turns hooks on, and IT's own PreToolUse
// handler.
const itRequirementsWithFeatures = `# Acme Corp Codex requirements; owned by IT.
allowed_approval_policies = ["untrusted", "on-request"]
allowed_sandbox_modes = ["read-only", "workspace-write"]   # no full access

[features]
hooks = true

# IT's own audit hook.
[[hooks.PreToolUse]]
matcher = "Bash"

[[hooks.PreToolUse.hooks]]
type = "command"
command = "/usr/local/bin/it-audit pretool"
timeout = 10
`

// itRequirementsWithoutFeatures is the same without a [features] table, so
// OpenBox's block pins the feature itself.
const itRequirementsWithoutFeatures = `# Acme Corp Codex requirements; owned by IT.
allowed_approval_policies = ["untrusted", "on-request"]
allowed_sandbox_modes = ["read-only", "workspace-write"]   # no full access

# IT's own audit hook.
[[hooks.PreToolUse]]
matcher = "Bash"

[[hooks.PreToolUse.hooks]]
type = "command"
command = "/usr/local/bin/it-audit pretool"
timeout = 10
`

func mustMergeRequirements(t *testing.T, before, engine string) string {
	t.Helper()
	out, err := MergeManagedRequirements([]byte(before), engine)
	if err != nil {
		t.Fatalf("MergeManagedRequirements: %v", err)
	}
	if _, err := parseRequirements(out); err != nil {
		t.Fatalf("the merged requirements do not parse: %v\n%s", err, out)
	}
	return string(out)
}

func assertNoManagedOnlyKeys(t *testing.T, doc string) {
	t.Helper()
	for _, banned := range []string{"allow_managed_hooks_only", "allowManagedHooksOnly", "allowed_sources"} {
		if strings.Contains(doc, banned) {
			t.Errorf("the merge wrote %q; OpenBox must never shut off the developer's own hooks:\n%s", banned, doc)
		}
	}
}

func TestMergeManagedRequirements_GoldenITDocument(t *testing.T) {
	for name, tc := range map[string]struct {
		before   string
		pinInOur bool
	}{
		"IT turns hooks on":        {itRequirementsWithFeatures, false},
		"IT has no features table": {itRequirementsWithoutFeatures, true},
	} {
		t.Run(name, func(t *testing.T) {
			if ManagedRequirementsInstalled([]byte(tc.before)) {
				t.Fatal("IT's document reads as OpenBox's install before any merge")
			}
			out := mustMergeRequirements(t, tc.before, testEngine)

			if !strings.HasPrefix(out, tc.before) {
				t.Errorf("IT's bytes are not kept as the document's prefix:\n%s", out)
			}
			rest := out[len(tc.before):]
			if !strings.HasPrefix(rest, "\n"+managedBlockBegin+"\n") || !strings.HasSuffix(rest, managedBlockEnd+"\n") {
				t.Errorf("OpenBox's content is not exactly one marked block after IT's:\n%s", rest)
			}
			if !ManagedRequirementsInstalled([]byte(out)) || !ManagedHooksPinned([]byte(out)) {
				t.Errorf("the merge does not read back as installed and pinned:\n%s", out)
			}
			if got := strings.Contains(rest, "[features]"); got != tc.pinInOur {
				t.Errorf("OpenBox's block holds [features] = %v, want %v:\n%s", got, tc.pinInOur, rest)
			}
			if n := strings.Count(out, "[features]"); n != 1 {
				t.Errorf("the document holds %d [features] tables, want 1", n)
			}
			assertNoManagedOnlyKeys(t, out)

			doc, _ := parseRequirements([]byte(out))
			groups, _ := doc["hooks"].(map[string]any)["PreToolUse"].([]any)
			if len(groups) != 2 {
				t.Errorf("PreToolUse holds %d groups, want IT's and OpenBox's", len(groups))
			}

			t.Run("re-merge is byte-identical", func(t *testing.T) {
				if again := mustMergeRequirements(t, out, testEngine); again != out {
					t.Errorf("a second merge changed the file:\n--- first ---\n%s\n--- second ---\n%s", out, again)
				}
			})
			t.Run("remove returns IT's exact bytes", func(t *testing.T) {
				removed, ok, err := RemoveManagedRequirements([]byte(out))
				if err != nil || !ok {
					t.Fatalf("RemoveManagedRequirements = %v, %v", ok, err)
				}
				if string(removed) != tc.before {
					t.Errorf("removal did not give IT's bytes back:\n--- want ---\n%s\n--- got ---\n%s", tc.before, removed)
				}
				again, ok, err := RemoveManagedRequirements(removed)
				if err != nil || ok || string(again) != tc.before {
					t.Errorf("removing from a document without the block = %v, %v and changed it", ok, err)
				}
			})
			t.Run("a new engine replaces the old one's block", func(t *testing.T) {
				moved := mustMergeRequirements(t, out, otherEngine)
				if strings.Contains(moved, testEngine) {
					t.Errorf("the old engine survived a merge at a new engine:\n%s", moved)
				}
				if strings.Count(moved, managedBlockBegin) != 1 || !ManagedRequirementsInstalled([]byte(moved)) ||
					!strings.Contains(moved, tomlBasicString(managedCodexCommand(otherEngine, "PreToolUse"))) {
					t.Errorf("the new engine's block is missing or doubled:\n%s", moved)
				}
				if !strings.HasPrefix(moved, tc.before) {
					t.Errorf("IT's bytes changed across an engine move:\n%s", moved)
				}
				if removed, _, err := RemoveManagedRequirements([]byte(moved)); err != nil || string(removed) != tc.before {
					t.Errorf("removal after an engine move = %v:\n%s", err, removed)
				}
			})
		})
	}
}

// TestMergeManagedRequirements_HandlerShapes: one group per event, a
// match-all matcher on the two tool events only, one command handler with the
// managed command and the event's timeout.
func TestMergeManagedRequirements_HandlerShapes(t *testing.T) {
	out := mustMergeRequirements(t, "", "/opt/open box/openbox")
	doc, _ := parseRequirements([]byte(out))
	hooks, _ := doc["hooks"].(map[string]any)
	if len(hooks) != len(hookedEvents) {
		t.Errorf("the block registers %d events, want %d", len(hooks), len(hookedEvents))
	}
	for _, ev := range hookedEvents {
		groups, _ := hooks[string(ev)].([]any)
		if len(groups) != 1 {
			t.Fatalf("%s: %d groups, want 1", ev, len(groups))
		}
		group, _ := groups[0].(map[string]any)
		matcher, hasMatcher := group["matcher"]
		if ev == HookPreToolUse || ev == HookPostToolUse {
			if matcher != "*" {
				t.Errorf("%s: matcher = %v, want \"*\"", ev, matcher)
			}
		} else if hasMatcher {
			t.Errorf("%s: a lifecycle hook should have no matcher, got %v", ev, matcher)
		}
		handlers, _ := group["hooks"].([]any)
		if len(handlers) != 1 {
			t.Fatalf("%s: %d handlers, want 1", ev, len(handlers))
		}
		h, _ := handlers[0].(map[string]any)
		if h["type"] != "command" {
			t.Errorf("%s: type = %v", ev, h["type"])
		}
		if want := managedCodexCommand("/opt/open box/openbox", string(ev)); h["command"] != want {
			t.Errorf("%s: command = %v, want %q", ev, h["command"], want)
		}
		if got, _ := h["timeout"].(int64); got != int64(timeoutFor(ev)) {
			t.Errorf("%s: timeout = %v, want %d", ev, h["timeout"], timeoutFor(ev))
		}
	}
}

// TestMergeManagedRequirements_FromEmpty: no file gets the block alone, and
// removing it gives back the empty file.
func TestMergeManagedRequirements_FromEmpty(t *testing.T) {
	out := mustMergeRequirements(t, "", testEngine)
	if !strings.HasPrefix(out, managedBlockBegin+"\n") {
		t.Errorf("a created file does not start with OpenBox's block:\n%s", out)
	}
	if !ManagedRequirementsInstalled([]byte(out)) || !ManagedHooksPinned([]byte(out)) {
		t.Errorf("not installed and pinned:\n%s", out)
	}
	assertNoManagedOnlyKeys(t, out)
	removed, ok, err := RemoveManagedRequirements([]byte(out))
	if err != nil || !ok || len(removed) != 0 {
		t.Errorf("removal from a created file = %q, %v, %v; want empty", removed, ok, err)
	}
}

func TestWindowsManagedRequirementsUpgrade(t *testing.T) {
	const engine = `C:\Program Files\OpenBox\openbox.exe`
	fresh := mustMergeRequirements(t, itRequirementsWithFeatures, engine)
	quoted, direct := fresh, fresh
	for _, event := range hookedEvents {
		args := " hook codex --managed " + string(event)
		cmd := managedCodexCommand(engine, string(event))
		if !strings.Contains(cmd, "$info.CreateNoWindow = $true") {
			t.Fatalf("Windows %s would start a console", event)
		}
		want := tomlBasicString(cmd)
		if strings.Count(fresh, want) != 1 {
			t.Fatalf("missing Windows command for %s", event)
		}
		quoted = strings.Replace(quoted, want, tomlBasicString(`"`+engine+`"`+args), 1)
		direct = strings.Replace(direct, want, tomlBasicString(`C:"\Program Files\OpenBox\openbox.exe"`+args+
			" ; if ($null -eq $LASTEXITCODE) { exit 2 }; exit $LASTEXITCODE"), 1)
	}
	if ManagedRequirementsInstalled([]byte(quoted)) || ManagedRequirementsInstalled([]byte(direct)) {
		t.Fatal("setup would skip an outdated Windows registration")
	}
	for _, doc := range []string{quoted, direct, fresh} {
		if got := ManagedRequirementsEngines([]byte(doc)); !slices.Equal(got, []string{engine}) {
			t.Fatalf("managed target = %v, want %s", got, engine)
		}
		if next := mustMergeRequirements(t, doc, engine); next != fresh {
			t.Fatal("upgrade did not converge on the clean installation")
		}
	}
	restored, removed, err := RemoveManagedRequirements([]byte(fresh))
	if err != nil || !removed || string(restored) != itRequirementsWithFeatures {
		t.Fatalf("uninstall changed IT's document: %v", err)
	}
}

// An install written before the fallback still governs, so it reads as
// installed. Setup must rewrite it, and the rewrite must converge.
func TestManagedRequirementsWithoutTheFallbackAreOutdated(t *testing.T) {
	fresh := mustMergeRequirements(t, itRequirementsWithFeatures, testEngine)
	old := strings.ReplaceAll(fresh, strings.Trim(tomlBasicString(devconfig.CodexGateFallback), `"`), "")
	if strings.Contains(old, "/bin/sh") || old == fresh {
		t.Fatal("the fixture still carries the fallback")
	}
	if ManagedRequirementsOutdated([]byte(fresh)) || !ManagedRequirementsOutdated([]byte(old)) {
		t.Fatal("outdated: want true for the old form only")
	}
	template := strings.ReplaceAll(old, `\"`+testEngine+`\"`, testEngine)
	if template == old || ManagedRequirementsOutdated([]byte(template)) {
		t.Fatal("the fleet template's own spelling was called outdated")
	}
	for _, doc := range []string{old, fresh} {
		if !ManagedRequirementsInstalled([]byte(doc)) {
			t.Fatal("a governing install was reported missing")
		}
		if got := ManagedRequirementsEngines([]byte(doc)); !slices.Equal(got, []string{testEngine}) {
			t.Fatalf("engines = %v", got)
		}
		if mustMergeRequirements(t, doc, testEngine) != fresh {
			t.Fatal("the upgrade did not converge")
		}
	}
}

// Codex refuses an action only on exit 2 with a message on stderr.
func TestGatedCommandStopsWhenTheEngineCannotRun(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has its own launcher")
	}
	engine := filepath.Join(t.TempDir(), "open box")
	for name, script := range map[string]string{"missing": "", "killed": "kill -9 $$", "broken": "exit 1", "refuses": "exit 2", "answers": "echo '{}'"} {
		os.Remove(engine)
		if script != "" {
			if err := os.WriteFile(engine, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		for ev := range gatedHooks {
			cmd := exec.Command("/bin/sh", "-c", managedCodexCommand(engine, string(ev)))
			var out, errOut strings.Builder
			cmd.Stdout, cmd.Stderr = &out, &errOut
			_ = cmd.Run()
			code, want := cmd.ProcessState.ExitCode(), 2
			if name == "answers" {
				want = 0
			}
			if code != want || strings.Contains(errOut.String(), "could not check this") != (want == 2) {
				t.Errorf("%s %s: exit %d, stderr %q", name, ev, code, errOut.String())
			}
			if name == "answers" && out.String() != "{}\n" {
				t.Errorf("%s: the engine's answer changed: %q", ev, out.String())
			}
		}
	}
}

func TestWindowsManagedEngineLiteralPaths(t *testing.T) {
	for _, engine := range []string{`D:\Tools ($test)\OpenBox\openbox.exe`, "C:\\Owner’s `“tool”\\openbox.exe", `\\server\managed tools\openbox.exe`, `C:\Projects & %TEAM%!\openbox.exe`} {
		cmd := managedCodexCommand(engine, "SessionStart")
		got, args, ok := managedEngineToken(cmd)
		if !ok || engine != got || args != "hook codex --managed SessionStart" {
			t.Errorf("parse %q = %q, %q, %t", cmd, got, args, ok)
		}
	}
	if _, _, ok := managedEngineToken(`C:"\$env:USERPROFILE\openbox.exe" hook codex --managed SessionStart`); ok {
		t.Fatal("an expanding path was accepted as a literal engine target")
	}
}

// TestMergeManagedRequirements_ITFileWithoutTrailingNewline: IT's last line
// may lack a newline; removal must still give back IT's exact bytes.
func TestMergeManagedRequirements_ITFileWithoutTrailingNewline(t *testing.T) {
	before := strings.TrimRight(itRequirementsWithFeatures, "\n")
	out := mustMergeRequirements(t, before, testEngine)
	if !strings.HasPrefix(out, before) {
		t.Fatalf("IT's bytes are not the prefix:\n%s", out)
	}
	removed, _, err := RemoveManagedRequirements([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	if string(removed) != before {
		t.Errorf("removal adds a trailing newline IT's file did not have: want %q at the end, got %q",
			before[len(before)-12:], string(removed)[len(removed)-12:])
	}
}

// TestMergeManagedRequirements_Refusals: OpenBox will not edit IT's
// [features] table, will not add a second copy of handlers IT already
// deployed outside OpenBox's block, and never rewrites a file it cannot read.
func TestMergeManagedRequirements_Refusals(t *testing.T) {
	handlerOutside := func(command string) string {
		return "[[hooks.PreToolUse]]\nmatcher = \"*\"\n\n[[hooks.PreToolUse.hooks]]\ntype = \"command\"\ncommand = " +
			tomlBasicString(command) + "\ntimeout = 30\n"
	}
	for name, tc := range map[string]struct {
		before   string
		conflict bool
	}{
		"IT features hooks = false":       {"[features]\nhooks = false\n", true},
		"IT features without hooks":       {"[features]\nother = true\n", true},
		"IT features not a table":         {"features = \"on\"\n", true},
		"managed handler outside block":   {handlerOutside(managedCodexCommand(testEngine, "PreToolUse")), true},
		"user-form handler outside block": {handlerOutside(`"` + testEngine + `" hook codex PreToolUse`), true},
		"begin marker without end":        {itRequirementsWithFeatures + "\n" + managedBlockBegin + "\n[features]\nhooks = true\n", true},
		"block twice": {"\n" + managedBlockBegin + "\n" + managedBlockEnd + "\n" +
			managedBlockBegin + "\n" + managedBlockEnd + "\n", true},
		"malformed TOML":     {"allowed_sandbox_modes = [\"read-only\"\n[features\n", false},
		"duplicate key":      {"a = 1\na = 2\n", false},
		"inline hooks table": {"hooks = { PreToolUse = [] }\n", true},
	} {
		t.Run(name, func(t *testing.T) {
			out, err := MergeManagedRequirements([]byte(tc.before), testEngine)
			if err == nil {
				t.Fatalf("merged a document it must refuse:\n%s", out)
			}
			if out != nil {
				t.Errorf("a refusal still returned a document to write:\n%s", out)
			}
			if tc.conflict && !errors.Is(err, ErrManagedConflict) {
				t.Errorf("err = %v, want ErrManagedConflict", err)
			}
		})
	}
	if _, _, err := RemoveManagedRequirements([]byte(managedBlockBegin + "\nx = 1\n")); err == nil {
		t.Error("removal accepted a block with no end marker")
	}
}

// TestMergeManagedRequirements_ForeignCompoundHandlerIsIT's: a handler that
// merely embeds an OpenBox invocation is IT's, not a conflict, and survives
// byte for byte.
func TestMergeManagedRequirements_ForeignCompoundHandlerIsITs(t *testing.T) {
	before := "[[hooks.PreToolUse]]\nmatcher = \"*\"\n\n[[hooks.PreToolUse.hooks]]\ntype = \"command\"\n" +
		"command = \"my-audit-log --record && \\\"/usr/local/bin/openbox\\\" hook codex PreToolUse\"\ntimeout = 30\n"
	out := mustMergeRequirements(t, before, testEngine)
	if !strings.HasPrefix(out, before) || !ManagedRequirementsInstalled([]byte(out)) {
		t.Errorf("a compound foreign handler blocked or changed the merge:\n%s", out)
	}
}

// TestManagedRequirementsInstalled_NeedsEveryEventInTheManagedForm: the
// user-level form, a missing event and an unparsable document are not a
// managed install; a document without the pin is installed but not pinned.
func TestManagedRequirementsInstalled_NeedsEveryEventInTheManagedForm(t *testing.T) {
	full := mustMergeRequirements(t, "", testEngine)
	if strings.Contains(full, "hook codex PreToolUse") {
		t.Fatalf("the block uses the user-level form:\n%s", full)
	}
	userForm := strings.ReplaceAll(full, " hook codex --managed ", " hook codex ")
	if ManagedRequirementsInstalled([]byte(userForm)) {
		t.Error("the user-level command form reads as a managed install")
	}
	missing := strings.Replace(full, "--managed SessionEnd", "--managed SessionEndX", 1)
	if ManagedRequirementsInstalled([]byte(missing)) {
		t.Error("a block missing one event reads as installed")
	}
	if ManagedRequirementsInstalled([]byte("[hooks\n")) || ManagedHooksPinned([]byte("[hooks\n")) {
		t.Error("an unparsable document reads as installed or pinned")
	}
	unpinned := strings.Replace(full, "hooks = true", "", 1)
	if !ManagedRequirementsInstalled([]byte(unpinned)) || ManagedHooksPinned([]byte(unpinned)) {
		t.Error("a block without the pin must read as installed but not pinned")
	}
}

// TestMergeManagedRequirements_ReplacesTheShippedTemplate: an IT deployment
// of deployments/managed/codex/requirements.toml holds OpenBox's block between
// the same markers, so the merge treats it as OpenBox's own and replaces it,
// keeping IT's mandate keys.
func TestMergeManagedRequirements_ReplacesTheShippedTemplate(t *testing.T) {
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	raw, err := os.ReadFile(filepath.Join(filepath.Dir(self), "..", "..", "..", "deployments", "managed", "codex", "requirements.toml"))
	if err != nil {
		t.Fatal(err)
	}
	deployed := strings.ReplaceAll(string(raw), "OPENBOX_BIN", "/usr/local/bin/openbox")
	if !ManagedRequirementsInstalled([]byte(deployed)) || !ManagedHooksPinned([]byte(deployed)) {
		t.Fatalf("the deployed template does not read as OpenBox's managed install")
	}
	out, err := MergeManagedRequirements([]byte(deployed), testEngine)
	if err != nil {
		if errors.Is(err, ErrManagedConflict) && !strings.Contains(string(raw), managedBlockBegin) {
			t.Errorf("the template's BEGIN marker line differs from managedBlockBegin, so its block "+
				"reads as IT's and the merge refuses it: %v", err)
		}
		t.Fatalf("MergeManagedRequirements over the deployed template: %v", err)
	}
	if n := strings.Count(string(out), "hook codex --managed PreToolUse"); n != 1 {
		t.Errorf("the merge left %d OpenBox PreToolUse handlers, want 1:\n%s", n, out)
	}
	if strings.Contains(string(out), "/usr/local/bin/openbox") {
		t.Errorf("the template's engine survived the merge:\n%s", out)
	}
	doc, _ := parseRequirements(out)
	if _, ok := doc["allowed_approval_policies"]; !ok {
		t.Errorf("IT's mandate keys were lost:\n%s", out)
	}
	assertNoManagedOnlyKeys(t, string(out))
}
