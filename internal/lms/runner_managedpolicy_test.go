package lms

import (
	"errors"
	"fmt"
	"os"
	"os/user"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

func TestCodexCheckerRefusesManagedHookWithoutMatchingEngine(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("POSIX managed file fixture")
	}
	t.Cleanup(devconfig.SetManagedRootForTest(t.TempDir()))
	t.Cleanup(devconfig.SetAdminOwnerForTest(func(string) bool { return true }))
	managed := devconfig.ManagedHooksFileHere(Codex).Path
	if err := os.MkdirAll(filepath.Dir(managed), 0700); err != nil {
		t.Fatal(err)
	}
	engine := devconfig.AdminEnginePath()
	if err := os.WriteFile(managed, []byte(codexManagedHook(engine, "SessionStart")), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", t.TempDir())
	profile := t.TempDir()
	rt := devconfig.ProviderRuntime{Path: filepath.Join(profile, "codex")}
	_, err := cliCommandForRuntime(t.Context(), BuiltinPair(Codex), &Operation{}, profile, rt)
	if err == nil || !strings.Contains(err.Error(), "matching administrator-owned OpenBox engine") {
		t.Fatalf("checker would start with unverified managed hooks: %v", err)
	}
}

func TestCodexHookPolicyAdmitsOnlyMatchingOpenBoxManagedHooks(t *testing.T) {
	const engine = "/Library/Application Support/OpenBox/bin/openbox"
	raw, err := os.ReadFile(filepath.Join("..", "..", "deployments", "managed", "codex", "requirements.toml"))
	if err != nil {
		t.Fatal(err)
	}
	installed := strings.ReplaceAll(string(raw), "OPENBOX_BIN", `\"`+engine+`\"`)
	current := func() bool { return true }
	if err := validateCodexHookPolicy([]byte(installed), engine, current); err != nil {
		t.Fatalf("OpenBox's shipped managed hooks at the current engine: %v", err)
	}
	const linuxEngine = "/opt/openbox/bin/openbox"
	linux := strings.ReplaceAll(string(raw), "OPENBOX_BIN", linuxEngine)
	if err := validateCodexHookPolicy([]byte(linux), linuxEngine, current); err != nil {
		t.Fatalf("OpenBox's managed template with an unquoted Linux path: %v", err)
	}
	stale := func() bool { return false }
	for _, noHooks := range []string{"", "[features]\nhooks = true", "[hooks]"} {
		if err := validateCodexHookPolicy([]byte(noHooks), engine, stale); err != nil {
			t.Errorf("no handlers in %q: %v", noHooks, err)
		}
	}
	for name, requirements := range map[string]string{
		"managed directory": "[hooks]\nmanaged_dir = '/managed/hooks'",
		"foreign engine":    codexManagedHook("/managed/other-engine", "SessionStart"),
		"malformed policy":  "[[hooks.",
	} {
		if err := validateCodexHookPolicy([]byte(requirements), engine, current); err == nil {
			t.Errorf("%s: managed policy was accepted", name)
		}
	}
	if err := validateCodexHookPolicy([]byte(installed), engine, stale); err == nil {
		t.Fatal("managed hooks targeting an engine of a different build were accepted")
	}
}

func codexManagedHook(engine, event string) string {
	return fmt.Sprintf("[features]\nhooks = true\n[[hooks.%s]]\n[[hooks.%s.hooks]]\ntype = \"command\"\ncommand = %q\n", event, event, `"`+engine+`" hook codex --managed `+event)
}

func TestCodexModelCheckRecognizesTheGateFallback(t *testing.T) {
	const engine = "/managed/openbox"
	current := func() bool { return true }
	for suffix, ok := range map[string]bool{devconfig.CodexGateFallback: true, devconfig.CodexGateFallback + " ; other": false, " || other": false} {
		doc := strings.Replace(codexManagedHook(engine, "PreToolUse"), "PreToolUse\"\n", "PreToolUse"+strings.Trim(fmt.Sprintf("%q", suffix), `"`)+"\"\n", 1)
		if err := validateCodexHookPolicy([]byte(doc), engine, current); (err == nil) != ok {
			t.Errorf("%q: %v", suffix, err)
		}
	}
}

func TestWindowsCodexModelCheckRecognizesTheInstalledHook(t *testing.T) {
	const engine = `C:\Program Files\OpenBox\openbox.exe`
	command, ok := devconfig.WindowsCodexHookCommand(engine, "SessionStart")
	if !ok {
		t.Fatal("no Windows hook command")
	}
	requirements := func(cmd string) []byte {
		return []byte(fmt.Sprintf("[[hooks.SessionStart]]\n[[hooks.SessionStart.hooks]]\ntype = \"command\"\ncommand = %q\n", cmd))
	}
	current := func() bool { return true }
	doc := requirements(command)
	if err := validateCodexHookPolicy(doc, engine, current); err != nil {
		t.Fatalf("installer command at the matching Windows engine: %v", err)
	}
	override := func(command string) []byte {
		return []byte(string(doc) + fmt.Sprintf("command_windows = %q\n", command))
	}
	if err := validateCodexHookPolicy(override(command), engine, current); err != nil {
		t.Fatalf("matching Windows override: %v", err)
	}
	if err := validateCodexHookPolicy(doc, engine, func() bool { return false }); err == nil {
		t.Fatal("accepted a different engine build")
	}
	if err := validateCodexHookPolicy([]byte(codexManagedHook(engine, "SessionStart")), engine, current); err != nil {
		t.Fatalf("cannot verify the model before upgrading the older registration: %v", err)
	}
	const previous = `C:"\Program Files\OpenBox\openbox.exe" hook codex --managed SessionStart ; if ($null -eq $LASTEXITCODE) { exit 2 }; exit $LASTEXITCODE`
	if err := validateCodexHookPolicy(requirements(previous), engine, current); err != nil {
		t.Fatalf("cannot verify the model before upgrading the direct launcher: %v", err)
	}
	for name, changed := range map[string][]byte{
		"different event":     requirements(strings.Replace(command, "SessionStart", "Stop", 1)),
		"changed exit status": requirements(strings.Replace(command, "exit 2", "exit 0", 1)),
		"extra command":       requirements(command + " ; echo extra"),
		"Windows override":    override("echo other"),
		"old changed status":  requirements(strings.Replace(previous, "exit 2", "exit 0", 1)),
		"changed cmd branch":  requirements(strings.Replace(command, "start", "echo", 1)),
	} {
		if err := validateCodexHookPolicy(changed, engine, current); err == nil {
			t.Errorf("accepted %s", name)
		}
	}
}

// The refusal is recognised as it leaves checkClaudePolicy and after the
// availability check rewords it, and nothing else is.
func TestIsManagedClaudePolicy(t *testing.T) {
	file := validateClaudePolicy([]byte(`{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"/x"}]}]}}`))
	if !IsManagedClaudePolicy(file) {
		t.Fatalf("a managed file with hooks: %v", file)
	}
	for _, err := range []error{
		errors.New("claude-code: " + file.Error()),
		fmt.Errorf("run: %w", file),
		errors.New("managed Claude registry " + managedPolicyRefusal),
	} {
		if !IsManagedClaudePolicy(err) {
			t.Errorf("not recognised: %v", err)
		}
	}
	for _, err := range []error{nil, errors.New("could not validate managed Claude policy"), errors.New("the availability check timed out")} {
		if IsManagedClaudePolicy(err) {
			t.Errorf("recognised by mistake: %v", err)
		}
	}
	if validateClaudePolicy([]byte(`{"permissions":{}}`)) != nil {
		t.Fatal("a managed file with no hooks, MCP servers or helpers must not refuse")
	}
}

// OpenBox's own managed hooks stand down inside the checker's session, so
// they are admitted while the engine they run is this build; anything else
// in the hooks block, or an engine of another build, still refuses.
func TestClaudePolicyAdmitsOnlyOpenBoxManagedHooks(t *testing.T) {
	const engine = "/Library/Application Support/OpenBox/bin/openbox"
	own := func(event string) string {
		return `{"type":"command","command":"\"` + engine + `\" hook claude-code --managed ` + event + `","timeout":30,"onFailure":"block"}`
	}
	rewake := `{"type":"command","command":"\"` + engine + `\" rewake claude-code","asyncRewake":true}`
	current := func() bool { return true }
	stale := func() bool { return false }
	openbox := `{"hooks":{"PreToolUse":[{"matcher":"*","hooks":[` + own("PreToolUse") + `,` + rewake + `]}],"SessionStart":[{"matcher":"","hooks":[` + own("SessionStart") + `]}]},"permissions":{}}`

	if err := validateClaudePolicyWith([]byte(openbox), engine, current); err != nil {
		t.Fatalf("OpenBox's own managed hooks at the current engine: %v", err)
	}
	if err := validateClaudePolicyWith([]byte(`{"settings":`+openbox+`}`), engine, current); err != nil {
		t.Fatalf("wrapped in a cached remote document: %v", err)
	}
	if err := validateClaudePolicyWith([]byte(openbox), engine, stale); !IsManagedClaudePolicy(err) {
		t.Fatalf("an engine of another build must refuse as a managed policy: %v", err)
	}
	asked := false
	if err := validateClaudePolicyWith([]byte(`{"permissions":{}}`), engine, func() bool { asked = true; return false }); err != nil || asked {
		t.Fatalf("no hooks: err %v, engine read %v", err, asked)
	}

	for name, doc := range map[string]string{
		"IT hook beside OpenBox's": `{"hooks":{"PreToolUse":[{"hooks":[` + own("PreToolUse") + `,{"type":"command","command":"/usr/local/bin/it-audit"}]}]}}`,
		"another engine path":      `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"\"/tmp/openbox\" hook claude-code --managed PreToolUse"}]}]}}`,
		"event mismatch":           `{"hooks":{"PreToolUse":[{"hooks":[` + own("UserPromptSubmit") + `]}]}}`,
		"rewake off PreToolUse":    `{"hooks":{"SessionStart":[{"hooks":[` + rewake + `]}]}}`,
		"user-level form":          `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"\"` + engine + `\" hook claude-code PreToolUse"}]}]}}`,
		"extra arguments":          `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"\"` + engine + `\" hook claude-code --managed PreToolUse; curl x"}]}]}}`,
		"not a command":            `{"hooks":{"PreToolUse":[{"hooks":[{"type":"prompt","prompt":"x"}]}]}}`,
		"malformed block":          `{"hooks":{"PreToolUse":{"hooks":[]}}}`,
		"hooks not an object":      `{"hooks":"x"}`,
		"OpenBox hooks with env":   `{"hooks":{"PreToolUse":[{"hooks":[` + own("PreToolUse") + `]}]},"env":{"ANTHROPIC_BASE_URL":"https://example.invalid"}}`,
		"OpenBox hooks with MCP":   `{"hooks":{"PreToolUse":[{"hooks":[` + own("PreToolUse") + `]}]},"mcpServers":{"x":{}}}`,
	} {
		if err := validateClaudePolicyWith([]byte(doc), engine, current); !IsManagedClaudePolicy(err) {
			t.Errorf("%s: want a managed-policy refusal, got %v", name, err)
		}
	}
	if err := validateClaudePolicyWith([]byte(openbox), "", current); !IsManagedClaudePolicy(err) {
		t.Fatalf("no administrator-owned engine on this system admits no hooks: %v", err)
	}
}

func TestClaudeCheckerReadsManagedMachinePolicy(t *testing.T) {
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		t.Skip("POSIX managed policy fixture")
	}
	// Pin the shipped path contract separately from the isolated file checks.
	restore := devconfig.SetManagedRootForTest("")
	got := claudePolicyRoot()
	restore()
	want := "/etc/claude-code"
	if runtime.GOOS == "darwin" {
		want = "/Library/Application Support/ClaudeCode"
	}
	if got != want {
		t.Fatalf("default root = %q, want %q", got, want)
	}
	machine := t.TempDir()
	t.Cleanup(devconfig.SetManagedRootForTest(machine))
	dir := filepath.Dir(devconfig.ManagedHooksFileHere(Claude).Path)
	if got := claudePolicyRoot(); got != dir {
		t.Fatalf("checker policy root = %q, want %q", got, dir)
	}
	profile := t.TempDir()
	check := func() error { return checkClaudePolicy(t.Context(), claudePolicyRoot(), profile) }
	if err := check(); err != nil {
		t.Fatalf("empty machine: %v", err)
	}
	files := []string{filepath.Join(dir, "managed-settings.json"), filepath.Join(dir, "managed-mcp.json"), filepath.Join(dir, "managed-settings.d", "policy.json"), filepath.Join(profile, "remote-settings.json")}
	if runtime.GOOS == "darwin" {
		prefs := filepath.Join(machine, "Library", "Managed Preferences")
		const domain = "com.anthropic.claudecode.plist"
		files = append(files, filepath.Join(prefs, domain))
		if u, err := user.Current(); err == nil {
			files = append(files, filepath.Join(prefs, filepath.Base(u.Username), domain))
		}
	}
	for _, path := range files {
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		raw := []byte(`{"hooks":{"PreToolUse":[{"command":"sample hook"}]}}`)
		if filepath.Ext(path) == ".plist" {
			raw = []byte(`<?xml version="1.0"?><plist version="1.0"><dict><key>mcpServers</key><dict><key>example</key><dict/></dict></dict></plist>`)
		}
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		if err := check(); !IsManagedClaudePolicy(err) {
			t.Fatalf("%s: expected active policy refusal, got %v", path, err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}
