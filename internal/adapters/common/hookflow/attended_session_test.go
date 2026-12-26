package hookflow

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// nativeClaude is where Claude Code's native installer puts a version: the
// kernel names its process "2.1.999".
const nativeClaude = "/Users/dev/.local/share/claude/versions/2.1.999"

// The hook environments and process trees each provider gives its hooks,
// as measured on Claude Code 2.1.335 (desktop and terminal), Codex 0.171
// (desktop app and CLI) and Muse 1.4.25, and the ones a CLI started from an
// agent's own tool shell would give.
func TestUnattendedPromptReason(t *testing.T) {
	attended := map[string]string{claudeAttended: "1"}
	for _, tc := range []struct {
		name, provider string
		env            map[string]string
		ancestors      []string
		nested         string
	}{
		// The developer's own sessions.
		{name: "claude terminal", provider: "claude-code", env: attended, ancestors: []string{"sh", "claude", "zsh", "login", "Terminal"}},
		{name: "claude desktop app", provider: "claude-code", env: attended, ancestors: []string{"sh", "claude", "disclaimer", "Claude"}},
		{name: "claude npm install", provider: "claude-code", env: attended, ancestors: []string{"sh", "node", "zsh"}},
		{name: "claude native install terminal", provider: "claude-code", env: attended, ancestors: []string{"sh", nativeClaude, "zsh", "login", "Terminal"}},
		{name: "codex terminal", provider: "codex", ancestors: []string{"zsh", "codex", "zsh", "login"}},
		{name: "codex desktop app", provider: "codex", ancestors: []string{"zsh", "codex", "Codex (Aperitif", "ChatGPT"}},
		{name: "codex launcher and binary", provider: "codex", ancestors: []string{"sh", "codex-aarch64-a", "node", "zsh"}},
		{name: "muse terminal", provider: "muse", ancestors: []string{"sh", "muse-bin-1.4.25-", "bash", "zsh"}},
		{name: "muse session process under its TUI", provider: "muse", ancestors: []string{"sh", "muse-bin-1.4.25-", "muse-bin-1.4.25-", "zsh"}},
		// Claude Code's own report of a print, SDK, background or child run.
		{name: "claude -p", provider: "claude-code", env: map[string]string{claudeAttended: "0"}, ancestors: []string{"sh", "claude", "zsh"}, nested: "unattended"},
		{name: "claude without the attendance flag", provider: "claude-code", ancestors: []string{"sh", "claude", "zsh"}, nested: "did not report"},
		// A CLI the agent started from its tool shell.
		{name: "claude -p from a codex shell", provider: "claude-code", env: map[string]string{claudeAttended: "1", "CODEX_THREAD_ID": "th-1"}, nested: "CODEX_THREAD_ID"},
		{name: "claude --resume -p from a claude shell", provider: "claude-code", env: attended, ancestors: []string{"sh", "claude", "zsh", "claude", "disclaimer", "Claude"}, nested: "another coding agent (claude)"},
		// A native install's process is named for its version: only the
		// executable's path shows it is Claude Code.
		{name: "native claude -p from a native claude shell", provider: "claude-code", env: attended, ancestors: []string{"sh", nativeClaude, "zsh", nativeClaude, "login"}, nested: "another coding agent (claude)"},
		{name: "codex exec from a native claude shell", provider: "codex", ancestors: []string{"sh", "codex", "zsh", nativeClaude, "login"}, nested: "another coding agent (claude)"},
		{name: "codex exec from a codex shell", provider: "codex", env: map[string]string{"CODEX_THREAD_ID": "th-1"}, nested: "CODEX_THREAD_ID"},
		{name: "codex exec from a claude shell", provider: "codex", env: map[string]string{"CLAUDECODE": "1"}, nested: "CLAUDECODE"},
		{name: "codex exec resume with a stripped environment", provider: "codex", ancestors: []string{"sh", "codex", "bash", "sandbox-exec", "codex", "Codex (Aperitif"}, nested: "another coding agent (codex)"},
		{name: "muse exec from a muse shell", provider: "muse", env: map[string]string{"MUSE_TOOL_USE_ID": "call_1"}, nested: "MUSE_TOOL_USE_ID"},
		{name: "muse exec from a claude shell", provider: "muse", env: map[string]string{"CLAUDE_CODE_SESSION_ID": "s"}, nested: "CLAUDE_CODE_SESSION_ID"},
		{name: "muse exec from a codex shell, environment stripped", provider: "muse", ancestors: []string{"sh", "muse-bin-1.4.25-", "bash", "codex"}, nested: "another coding agent (codex)"},
		// A copied, renamed or relatively started CLI is still the provider
		// the hook runs under, so the developer's CLI above it is seen.
		{name: "renamed claude -p from a native claude shell", provider: "claude-code", env: attended, ancestors: []string{"sh", "/tmp/x/foo", "zsh", nativeClaude}, nested: "another coding agent (claude)"},
		{name: "copied claude -p named like the app", provider: "claude-code", env: attended, ancestors: []string{"/tmp/x/Claude", "zsh", nativeClaude}, nested: "another coding agent (claude)"},
		{name: "native claude started by a relative path", provider: "claude-code", env: attended, ancestors: []string{"./2.1.335", "zsh", nativeClaude}, nested: "another coding agent (claude)"},
		{name: "renamed codex exec from a codex shell, environment stripped", provider: "codex", ancestors: []string{"zsh", "/tmp/x/cx", "bash", "codex"}, nested: "another coding agent (codex)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer SetSessionProbeForTest(tc.env, tc.ancestors...)()
			got := unattendedPromptReason(tc.provider)
			if tc.nested == "" && got != "" || tc.nested != "" && !strings.Contains(got, tc.nested) {
				t.Fatalf("unattendedPromptReason = %q, want %q", got, tc.nested)
			}
		})
	}
}

// A reply typed into a Claude Code background session may answer a held
// action. Its prompt still states no intent, and a CLI started from an agent's
// tool shell, which inherits the session's folder variable, answers nothing.
func TestUntrustedReplyReasonAcceptsABackgroundSession(t *testing.T) {
	background := map[string]string{claudeAttended: "0", claudeJobDir: "/Users/dev/.claude/jobs/1a2b"}
	for _, tc := range []struct {
		name, provider string
		env            map[string]string
		ancestors      []string
		refused        string
	}{
		{name: "background session", provider: "claude-code", env: background, ancestors: []string{"sh", nativeClaude, nativeClaude}},
		{name: "attended session", provider: "claude-code", env: map[string]string{claudeAttended: "1"}, ancestors: []string{"sh", "claude", "zsh"}},
		{name: "claude -p", provider: "claude-code", env: map[string]string{claudeAttended: "0"}, ancestors: []string{"sh", "claude", "zsh"}, refused: "unattended"},
		{name: "no attendance flag", provider: "claude-code", env: map[string]string{claudeJobDir: "/jobs/1"}, ancestors: []string{"sh", "claude"}, refused: "did not report"},
		{name: "claude -p from a background session's shell", provider: "claude-code", env: background, ancestors: []string{"sh", nativeClaude, "zsh", nativeClaude}, refused: "another coding agent (claude)"},
		{name: "codex exec from a background session's shell", provider: "codex", env: map[string]string{"CLAUDECODE": "1", claudeJobDir: "/jobs/1"}, refused: "CLAUDECODE"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer SetSessionProbeForTest(tc.env, tc.ancestors...)()
			got := untrustedReplyReason(tc.provider)
			if tc.refused == "" && got != "" || tc.refused != "" && !strings.Contains(got, tc.refused) {
				t.Fatalf("untrustedReplyReason = %q, want %q", got, tc.refused)
			}
			if tc.env[claudeAttended] == "0" && unattendedPromptReason(tc.provider) == "" {
				t.Fatal("an unattended session may state intent")
			}
		})
	}
}

// A provider whose name is not recognised is nested under an agent above it
// when it runs that agent's executable (a link, or a copy of the same bytes),
// and not when it runs another program, such as a test binary started from
// an agent's shell.
func TestUnattendedPromptReasonComparesAnUnnamedProvidersExecutable(t *testing.T) {
	dir := t.TempDir()
	native := filepath.Join(dir, "claude", "versions", "2.1.999")
	if err := os.MkdirAll(filepath.Dir(native), 0o700); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) string {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	if err := os.WriteFile(native, []byte("claude build 2.1.999"), 0o700); err != nil {
		t.Fatal(err)
	}
	linked := filepath.Join(dir, "linked")
	if err := os.Link(native, linked); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		provider string
		nested   bool
	}{
		{"a hard link", linked, true},
		{"a copy", write("copy", "claude build 2.1.999"), true},
		{"a program of the same size", write("same-size", "claude build 2.1.998"), false},
		{"another program", write("hookflow.test", "a go test binary"), false},
		{"a provider that cannot be opened", filepath.Join(dir, "gone"), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer SetSessionProbeForTest(map[string]string{claudeAttended: "1"}, "sh", tc.provider, "zsh", native, "login")()
			got := unattendedPromptReason("claude-code")
			if tc.nested != strings.Contains(got, "another coding agent (claude)") || !tc.nested && got != "" {
				t.Fatalf("nested %v: %q", tc.nested, got)
			}
		})
	}
}

// A process table that cannot be read is doubt, and doubt is no answer.
func TestUnattendedPromptReasonRefusesAnUnreadableProcessTable(t *testing.T) {
	p := attendedSessionProbe{getenv: func(string) string { return "" }, self: 10,
		process: func(pid int) (int, string, bool) { return pid + 1, "zsh", pid < 12 }}
	if got := p.unattended("codex", false); !strings.Contains(got, "could not be read") {
		t.Fatalf("unreadable ancestry = %q", got)
	}
}

func TestAgentNameReadsTheExecutablePath(t *testing.T) {
	for _, tc := range []struct{ command, exe, want string }{
		{"claude", "", "claude"},
		{"2.1.999", "", ""},
		{"2.1.999", nativeClaude, "claude"},
		{"2.1.999", "/opt/tools/versions/2.1.999", ""},
		{"claude", "/Applications/Claude.app/Contents/MacOS/claude", "claude"},
		{"Claude", "/Applications/Claude.app/Contents/MacOS/Claude", ""},
		{"codex-aarch64-a", "/opt/codex/codex-aarch64-apple-darwin", "codex-aarch64-a"},
		{"node", "/usr/local/bin/node", ""},
	} {
		if got := agentName(tc.command, tc.exe); got != tc.want {
			t.Errorf("agentName(%q, %q) = %q, want %q", tc.command, tc.exe, got, tc.want)
		}
	}
}

func TestOSExecutableReadsThisProcess(t *testing.T) {
	if osExecutable == nil {
		t.Skip("no executable path reader on this platform")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	got := osExecutable(os.Getpid())
	resolved, _ := filepath.EvalSymlinks(got)
	want, _ := filepath.EvalSymlinks(self)
	if got == "" || resolved != want {
		t.Fatalf("osExecutable(self) = %q (%q), want %q", got, resolved, want)
	}
}

func TestOSProcessReadsThisProcess(t *testing.T) {
	if osProcess == nil {
		t.Skip("no process table reader on this platform")
	}
	parent, command, ok := osProcess(os.Getpid())
	if !ok || parent != os.Getppid() || command == "" || !strings.HasPrefix(filepath.Base(os.Args[0]), command) {
		t.Fatalf("osProcess(self) = %d, %q, %v; want parent %d and a prefix of %q", parent, command, ok, os.Getppid(), filepath.Base(os.Args[0]))
	}
}

const (
	probeChainEnv = "OPENBOX_TEST_PROBE_CHAIN"
	probeRootEnv  = "OPENBOX_TEST_PROBE_ROOT"
	probeHelper   = "-test.run=^TestAttendedSessionProbeHelper$"
)

var probeResult = regexp.MustCompile(`probe-result=(".*")`)

// TestAttendedSessionProbeHelper is one process of the tree
// TestAttendedSessionReadsTheRealProcessTree builds: it starts the next
// process of the chain, and the last one runs the check on its own real
// ancestry, up to the test.
func TestAttendedSessionProbeHelper(t *testing.T) {
	chain, ok := os.LookupEnv(probeChainEnv)
	if !ok {
		t.Skip("a helper process only")
	}
	steps := strings.Fields(chain)
	if len(steps) == 0 {
		root, _ := strconv.Atoi(os.Getenv(probeRootEnv))
		p := attendedSessionProbe{getenv: func(string) string { return "" }, process: osProcess, executable: osExecutable, self: os.Getpid(), root: root}
		fmt.Printf("probe-result=%q\n", p.unattended("codex", false))
		return
	}
	var cmd *exec.Cmd
	if steps[0] == "sh" {
		// A shell between two processes, as an agent's tool shell is; the
		// trailing `true` keeps it from replacing itself with the child.
		cmd = exec.Command("/bin/sh", "-c", `"$0" `+probeHelper+`; true`, steps[1])
		steps = steps[2:]
	} else {
		cmd = exec.Command(steps[0], probeHelper)
		steps = steps[1:]
	}
	cmd.Env = append(os.Environ(), probeChainEnv+"="+strings.Join(steps, " "))
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
}

// The ancestry check on a real process tree: coding-agent executables
// named claude and codex (links to this test binary) started directly, and
// through a shell, and one where a native Claude Code install keeps it,
// named for its version.
func TestAttendedSessionReadsTheRealProcessTree(t *testing.T) {
	if osProcess == nil {
		t.Skip("no process table reader on this platform")
	}
	if _, ok := os.LookupEnv(probeChainEnv); ok {
		t.Skip("inside a helper process")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	agent := func(name string) string {
		path := filepath.Join(dir, name)
		if err := os.Link(self, path); err != nil {
			data, err := os.ReadFile(self)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, data, 0o700); err != nil {
				t.Fatal(err)
			}
		}
		return path
	}
	claude, codex := agent("claude"), agent("codex")
	if err := os.MkdirAll(filepath.Join(dir, "share", "claude", "versions"), 0o700); err != nil {
		t.Fatal(err)
	}
	native := agent(filepath.Join("share", "claude", "versions", "2.1.999"))
	// The leaf is the hook process; this binary's own name is no agent's.
	leaf := filepath.Join(dir, "openbox")
	if err := os.Link(self, leaf); err != nil {
		leaf = self
	}
	for _, tc := range []struct {
		name   string
		chain  []string
		nested bool
	}{
		{"a provider runs the hook", []string{codex, "sh", leaf}, false},
		{"a provider starts its own helper", []string{claude, codex, leaf}, false},
		{"a CLI started from an agent's shell", []string{claude, "sh", codex, "sh", leaf}, true},
		{"a native install runs the hook", []string{native, "sh", leaf}, false},
		{"a CLI started from a native install's shell", []string{native, "sh", codex, "sh", leaf}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := exec.Command(self, probeHelper)
			cmd.Env = append(os.Environ(), probeChainEnv+"="+strings.Join(tc.chain, " "), probeRootEnv+"="+strconv.Itoa(os.Getpid()))
			out, err := cmd.CombinedOutput()
			m := probeResult.FindSubmatch(out)
			if err != nil || m == nil {
				t.Fatalf("helper: %v: %s", err, out)
			}
			got, _ := strconv.Unquote(string(m[1]))
			if tc.nested != strings.Contains(got, "another coding agent (claude)") || !tc.nested && got != "" {
				t.Fatalf("nested %v: %q", tc.nested, got)
			}
		})
	}
}
