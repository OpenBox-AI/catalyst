package hookflow

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// A chat answer releases a held action, so the prompt that carries it must
// come from a session the developer is attending. The adapter's evidence
// (no sub-agent, no injected-turn shape, the provider's event id) cannot
// tell that apart from the same provider's CLI started by the agent itself
// from its own tool shell: `claude --resume "$CLAUDE_CODE_SESSION_ID" -p
// "Action 7: Allow once"`, `codex exec resume "$CODEX_THREAD_ID" ...` or
// `muse exec ...` fire the real UserPromptSubmit hook with the session's own
// id and a payload of the same shape. unattendedPromptReason is the one
// check, for every provider, that the hook's own process can make about
// that. It is a heuristic, read only from the hook process and its
// ancestors, and an answer is refused whenever it is in doubt:
//
//   - Tool-shell markers. A hook process inherits its provider CLI's
//     environment, and a CLI the agent started inherits the agent's tool
//     shell. Codex puts CODEX_THREAD_ID (and CODEX_TOOL_CALL_ID) in every
//     tool shell but not in its own environment, which is what its hooks
//     inherit (codex-rs hooks registry: the hook environment is Codex's own
//     process environment plus the configured overrides); Muse puts
//     MUSE_TOOL_USE_ID in every tool shell. Claude Code sets CLAUDECODE,
//     CLAUDE_CODE_SESSION_ID and CLAUDE_CODE_CHILD_SESSION in its tool
//     shells, but also on every hook it runs, overwriting what it inherited,
//     so those mark nesting only under Codex or Muse.
//   - Claude Code's own attendance flag. Claude Code gives every hook
//     CLAUDE_CODE_SESSION_ATTENDED. It is "0" for a background session and
//     for a non-interactive run (a print `-p` or SDK run) that inherited
//     CLAUDE_CODE_CHILD_SESSION, as a run started from another Claude Code
//     session's shell does, or whose host is not an attended app. It is
//     "1" for every interactive session, whoever started it, and for a
//     non-interactive run hosted by an attended app (desktop, an IDE
//     extension such as VS Code's, remote) that did not inherit
//     CLAUDE_CODE_CHILD_SESSION. Observed in Claude Code 2.1.335; a Claude
//     Code hook without it is not taken as attended.
//   - Process ancestry (macOS and Linux). The provider process that runs
//     the hook is the first ancestor that is not a shell. Above it, a
//     coding-agent process reached through another process (the agent's
//     tool shell) means the provider was started from an agent's shell.
//     Agents are recognised by the kernel's command name (claude, codex and
//     codex-*, muse and muse-bin-*) or by the path of the executable: a
//     native Claude Code install runs a file named for its version
//     (…/claude/versions/2.1.335), whose command name is the version. A
//     provider whose name is not recognised (a copied, renamed or
//     relatively started CLI) is nested under such an agent when it runs
//     the same executable (the same file, or a file of the same size and
//     bytes) or when its executable cannot be read; another program, such as
//     a test binary run from an agent's shell, is not. A provider process
//     that starts its own helper directly, with nothing between them, is
//     one session. A process table that cannot be read refuses the answer.
//
// Limits, all accepted as heuristic, and the reason a hold that bypasses a
// protection is never released by a chat answer alone (it also needs the
// developer's out-of-band confirmation, replyconfirm.go):
//
//   - An interactive session the agent starts and drives, for example
//     `claude --resume` in a tmux or screen session it types into with
//     send-keys, reports itself attended, and the detached tmux server puts
//     no agent process above it. Nothing here detects it.
//   - An agent that strips its environment and detaches the CLI from its
//     shell (so it is re-parented) passes.
//   - Claude Code installed as a Node package runs as `node`, which the
//     ancestry check does not name.
//   - Only the developer's own CLI above the provider is recognised by
//     name: a session started from a renamed or copied CLI passes. A
//     renamed copy of another agent's CLI (codex renamed and run from a
//     Claude Code shell) passes when its environment is stripped, since its
//     executable is not the one above it. A CLI, renamed or not, that
//     another agent's process starts directly, with no shell left between
//     them (a tool shell that execs its last command), is read as the
//     agent's own helper and passes: a nested run of the same CLI has the
//     same executable as the session that started it, so its identity
//     does not tell them apart.
//   - Windows has no ancestry check.
//   - A prompt delivered into the developer's own running session through
//     the provider's IPC (for example `codex queue`, Muse's session
//     messages, a remote app-server client) runs the hook from the attended
//     process itself, and is caught only where the provider marks it as
//     another session's message (promptorigin).
//
// A Claude Code background session also reports "0" while the developer
// chats with it (`claude agents`, `claude attach`). Its prompts may answer a
// held action (untrustedReplyReason) but still state no intent.
//
// An editor integration such as the VS Code extension reports itself
// attended and can answer; an SDK host that Claude Code does not report as
// attended cannot.
func unattendedPromptReason(provider string) string {
	return sessionProbe.unattended(provider, false)
}

// untrustedReplyReason is why a prompt cannot answer a held action, or "".
// It is unattendedPromptReason, except that it accepts a Claude Code
// background session, which Claude Code marks with CLAUDE_JOB_DIR: the
// developer replies to one in its chat, and it has no other way to release a
// hold. The other checks still apply, so a `claude -p` that the agent starts
// from a background session's tool shell, which inherits the variable, is
// refused by its ancestry (not on Windows, which has no ancestry check).
//
// Accepted limit: an agent that starts a background session of its own, or
// sends one a reply, can answer that session's ordinary holds. A hold that
// bypasses a protection still needs the out-of-band confirmation.
func untrustedReplyReason(provider string) string {
	return sessionProbe.unattended(provider, true)
}

// attendedSessionProbe is what the check reads: the hook process's
// environment and the process table (a process's parent and kernel command
// name, and, where the platform gives it, its executable's path and a path
// that opens its executable file). root, when set, ends the ancestry walk
// at that process, as a test's helper process needs.
type attendedSessionProbe struct {
	getenv     func(string) string
	process    func(pid int) (parent int, command string, ok bool)
	executable func(pid int) string
	image      func(pid int) string
	self       int
	root       int
}

var sessionProbe = attendedSessionProbe{getenv: os.Getenv, process: osProcess, executable: osExecutable, image: osExecutableImage, self: os.Getpid()}

// SetSessionProbeForTest makes the attended-session check read env instead
// of the hook's environment and, for the ancestry, the given processes from
// the hook's parent upward instead of the process table. Each is a kernel
// command name or, with a slash, an executable's path, whose command name
// is then its base name cut as the kernel cuts it. Tests drive hooks
// in-process from whatever shell runs them, often an agent's own.
func SetSessionProbeForTest(env map[string]string, ancestors ...string) (restore func()) {
	prev := sessionProbe
	ancestor := func(pid int) (string, bool) {
		if pid > 1000 && pid-1001 < len(ancestors) {
			return ancestors[pid-1001], true
		}
		return "", false
	}
	sessionProbe = attendedSessionProbe{
		getenv: func(k string) string { return env[k] },
		process: func(pid int) (int, string, bool) {
			a, ok := ancestor(pid)
			switch {
			case pid == 1:
				return 0, "", true
			case pid == 1000:
				return 1001, "openbox", true
			case ok && strings.Contains(a, "/"):
				return pid + 1, TruncateBytes(filepath.Base(a), 16), true
			case ok:
				return pid + 1, a, true
			case pid > 1000:
				return 1, "launchd", true
			}
			return 0, "", false
		},
		executable: func(pid int) string {
			if a, ok := ancestor(pid); ok && strings.Contains(a, "/") {
				return a
			}
			return ""
		},
		image: func(pid int) string {
			if a, ok := ancestor(pid); ok && filepath.IsAbs(a) {
				return a
			}
			return ""
		},
		self: 1000,
	}
	return func() { sessionProbe = prev }
}

// toolShellMarkers are variables a coding agent sets in its tool shells and
// never on its own hooks; claudeShellMarkers are Claude Code's, which it
// also sets on its hooks.
var (
	toolShellMarkers   = []string{"CODEX_THREAD_ID", "CODEX_TOOL_CALL_ID", "MUSE_TOOL_USE_ID"}
	claudeShellMarkers = []string{"CLAUDECODE", "CLAUDE_CODE_SESSION_ID", "CLAUDE_CODE_CHILD_SESSION"}
)

const (
	claudeAttended = "CLAUDE_CODE_SESSION_ATTENDED"
	// claudeJobDir is set in each background session, to its own folder.
	claudeJobDir = "CLAUDE_JOB_DIR"
)

// maxAncestry bounds the walk; a real chain is a dozen processes deep.
const maxAncestry = 64

// unattended is why no person may be attending the session, or "".
// background accepts a Claude Code background session.
func (p attendedSessionProbe) unattended(provider string, background bool) string {
	markers := toolShellMarkers
	if provider != "claude-code" {
		markers = append(markers[:len(markers):len(markers)], claudeShellMarkers...)
	}
	for _, m := range markers {
		if p.getenv(m) != "" {
			return "the hook's environment carries " + m + ", which a coding agent sets in its tool shells"
		}
	}
	if provider == "claude-code" {
		switch flag := p.getenv(claudeAttended); {
		case flag == "1":
		case flag == "0" && background && p.getenv(claudeJobDir) != "":
		case flag == "":
			return "Claude Code did not report whether a person attends this session (" + claudeAttended + " is not set)"
		default:
			return "Claude Code reports this session as unattended: a print, SDK or background run, or one started from another session's shell"
		}
	}
	return p.nestedAncestry()
}

// nestedAncestry reports a coding-agent process above the one running the
// hook, reached through another process, or a process table it cannot read.
func (p attendedSessionProbe) nestedAncestry() string {
	if p.process == nil {
		return ""
	}
	provider, named, gap := 0, false, false
	pid := p.self
	for range maxAncestry {
		parent, command, ok := p.process(pid)
		if !ok {
			return "the hook's process ancestry could not be read"
		}
		if pid != p.self {
			exe := ""
			if p.executable != nil {
				exe = p.executable(pid)
			}
			name := agentName(command, exe)
			switch {
			case provider == 0:
				// The shell a provider runs the hook through is not the
				// provider; the first process that is not a shell is.
				if name != "" || !shellCommand(command) {
					provider, named = pid, name != ""
				}
			case name == "":
				gap = true
			case gap && (named || p.sameImage(provider, pid)):
				return "the coding agent runs under another coding agent (" + name + "), as one started from an agent's tool shell does"
			}
		}
		if parent <= 1 || pid == p.root {
			return ""
		}
		pid = parent
	}
	return "the hook's process ancestry is deeper than expected"
}

// sameImage reports whether the provider process runs the same executable
// as the agent process above it: the same file, or a file of the same size
// and bytes (a copy). A provider whose executable cannot be opened is
// taken as the same: that is doubt, and doubt is no answer.
func (p attendedSessionProbe) sameImage(provider, agent int) bool {
	if p.image == nil {
		return true
	}
	a := p.image(provider)
	if a == "" {
		return true
	}
	fa, err := os.Stat(a)
	if err != nil {
		return true
	}
	b := p.image(agent)
	if b == "" {
		return false
	}
	fb, err := os.Stat(b)
	if err != nil {
		return false
	}
	if os.SameFile(fa, fb) {
		return true
	}
	if !fa.Mode().IsRegular() || !fb.Mode().IsRegular() || fa.Size() != fb.Size() {
		return false
	}
	return sameBytes(a, b)
}

// sameBytes compares two files of equal size, stopping at the first
// difference. A read error is a difference: only a provider that cannot be
// opened at all is doubt.
func sameBytes(a, b string) bool {
	fa, err := os.Open(a)
	if err != nil {
		return false
	}
	defer fa.Close()
	fb, err := os.Open(b)
	if err != nil {
		return false
	}
	defer fb.Close()
	bufA, bufB := make([]byte, 64<<10), make([]byte, 64<<10)
	for {
		na, errA := io.ReadFull(fa, bufA)
		nb, errB := io.ReadFull(fb, bufB)
		if na != nb || !bytes.Equal(bufA[:na], bufB[:nb]) {
			return false
		}
		doneA := errors.Is(errA, io.EOF) || errors.Is(errA, io.ErrUnexpectedEOF)
		doneB := errors.Is(errB, io.EOF) || errors.Is(errB, io.ErrUnexpectedEOF)
		switch {
		case doneA && doneB:
			return true
		case errA != nil || errB != nil:
			return false
		}
	}
}

// shellCommand reports a kernel command name of a POSIX shell, the way a
// provider runs a hook command line (a login shell's leading dash
// included).
func shellCommand(command string) bool {
	switch strings.TrimPrefix(command, "-") {
	case "sh", "bash", "zsh", "dash", "ksh", "mksh", "fish", "tcsh", "csh", "ash", "busybox":
		return true
	}
	return false
}

// agentCommand reports a kernel command name (at most 15 or 16 bytes), or
// an executable's base name, of a coding-agent CLI. Case matters: the
// desktop apps' own processes are "Claude" and "Codex (...)".
func agentCommand(command string) bool {
	return command == "claude" || command == "codex" || command == "muse" ||
		strings.HasPrefix(command, "codex-") || strings.HasPrefix(command, "muse-bin-")
}

// agentName names the coding-agent CLI a process runs, from its kernel
// command name or its executable's path ("" when unknown), or returns ""
// for any other process. A native Claude Code install keeps each version as
// a file named for it under …/claude/versions/, and `claude` on PATH links
// to it, so the kernel names the process by its version.
func agentName(command, exe string) string {
	if agentCommand(command) {
		return command
	}
	if exe == "" {
		return ""
	}
	if base := filepath.Base(exe); agentCommand(base) {
		return base
	}
	dir := filepath.Dir(exe)
	if filepath.Base(dir) == "versions" && filepath.Base(filepath.Dir(dir)) == "claude" {
		return "claude"
	}
	return ""
}

// promptDistrust carries why a prompt was not taken as the developer's
// answer to the reply resolvers' refusal text.
type promptDistrust struct{}

func withPromptDistrust(ctx context.Context, why string) context.Context {
	return context.WithValue(ctx, promptDistrust{}, why)
}

// unattendedReplyNote is added to the refusal of a reply from a session no
// person is attending, "" otherwise.
func unattendedReplyNote(ctx context.Context) string {
	if why, _ := ctx.Value(promptDistrust{}).(string); why != "" {
		return " The reply came from a coding-agent session OpenBox cannot verify a person is attending (" + why + "). A nested or headless run of the coding agent, such as one started from a tool call, cannot answer a held action."
	}
	return ""
}
