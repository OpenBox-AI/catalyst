//go:build darwin || linux

package hookflow

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
)

// limitHome is an OpenBox home whose lane publishes limit ("" for none).
func limitHome(t *testing.T, limit string) (home, dir string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	dir = runLimitDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if limit != "" {
		if err := os.WriteFile(filepath.Join(dir, model.RunLimitFile), []byte(limit+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return home, dir
}

// inShell runs cmd the way Claude Code does: the env file's lines, then eval.
func inShell(t *testing.T, shell, lines, cmd string) (out string, code int) {
	t.Helper()
	path, err := exec.LookPath(shell)
	if err != nil {
		t.Skip("no " + shell)
	}
	c := exec.Command(path, "-c", "true && "+lines+": && "+quotedCommand(cmd)+" < /dev/null")
	c.Dir = t.TempDir()
	b, err := c.CombinedOutput()
	var ee *exec.ExitError
	if err != nil && !errors.As(err, &ee) {
		t.Fatal(err)
	}
	return string(b), c.ProcessState.ExitCode()
}

func limitOf(t *testing.T, out string) int {
	t.Helper()
	n, err := strconv.Atoi(strings.TrimSpace(out))
	if err != nil {
		t.Fatalf("limit %q", out)
	}
	return n
}

// The lines in real shells: a marker, a limit counted from now that cannot be raised again, a
// limit of its own for the one command that has a trial, and no trace on the command itself.
func TestRunLimitLinesInRealShells(t *testing.T) {
	for _, shell := range []string{"zsh", "bash"} {
		t.Run(shell, func(t *testing.T) {
			_, dir := limitHome(t, "200")
			lines := runLimitLines("s-1", dir)
			plain, _ := inShell(t, shell, ": \n", "ulimit -u")
			if plain = strings.TrimSpace(plain); plain != "unlimited" && limitOf(t, plain) < 1500 {
				t.Skipf("this account may start only %s processes", plain)
			}
			usual, _ := inShell(t, shell, lines, "ulimit -u")
			n := limitOf(t, usual)
			if n < 200 || plain != "unlimited" && n >= limitOf(t, plain) {
				t.Errorf("limit %d, unlimited shell %s", n, plain)
			}
			if out, _ := inShell(t, shell, lines, "ulimit -u "+strconv.Itoa(n+500)+" 2>/dev/null; ulimit -u"); limitOf(t, out) > n+50 {
				t.Errorf("a command raised its own limit from %d to %s", n, out)
			}
			for _, child := range []string{"/bin/bash", "/bin/zsh"} {
				if _, err := os.Stat(child); errors.Is(err, os.ErrNotExist) {
					continue // Linux may come without zsh
				}
				raise := child + " -c 'ulimit -u " + strconv.Itoa(n+500) + " 2>/dev/null; ulimit -u'"
				if out, _ := inShell(t, shell, lines, raise); limitOf(t, out) > n+50 {
					t.Errorf("%s, started by the command, raised the limit from %d to %s", child, n, out)
				}
			}
			if out, _ := inShell(t, shell, "ulimit -Su "+strconv.Itoa(n-100)+"\n"+lines, "ulimit -u"); limitOf(t, out) != n-100 {
				t.Errorf("a lower limit became %s", out)
			}
			for _, strict := range []string{"set -e\nps() { return 1; }\n", "set -eu\nset -o pipefail\nset -C\n"} {
				if out, code := inShell(t, shell, strict+lines, "echo ran"); out != "ran\n" || code != 0 {
					t.Errorf("under %q the command did not run: %q, exit %d", strict, out, code)
				}
			}
			if out, _ := inShell(t, shell, lines, `echo "$OPENBOX_RUN|$$"`); !strings.HasPrefix(out, "s-1.") || strings.Split(strings.TrimSpace(out), "|")[0] != "s-1."+strings.Split(strings.TrimSpace(out), "|")[1] {
				t.Errorf("marker %q", out)
			}
			if out, _ := inShell(t, shell, lines, "set | grep -c '^__catalyst'"); strings.TrimSpace(out) != "0" {
				t.Errorf("variables are left behind: %s", out)
			}
			if out, code := inShell(t, shell, lines, "cat <<'X'\nit's \"fine\"\nX\nexit 7"); out != "it's \"fine\"\n" || code != 7 {
				t.Errorf("a command changed: %q, exit %d", out, code)
			}

			trial := "ulimit -u # it's\n: second line"
			ev := ResourceEvent{Agent: "claude", Session: "s-1"}
			writeTrialLimit(quietLog, ev, trial, 50)
			out, _ := inShell(t, shell, lines, trial)
			if got := limitOf(t, out); got > n-100 {
				t.Errorf("the trial's limit is %d, the usual one %d", got, n)
			}
			if out, _ := inShell(t, shell, lines, "ulimit -u"); limitOf(t, out) < n-50 {
				t.Errorf("another command got the trial's limit: %s", out)
			}
			writeTrialLimit(quietLog, ev, trial, 0)
			if out, _ := inShell(t, shell, lines, trial); limitOf(t, out) < n-50 {
				t.Errorf("the trial's limit stayed after it: %s", out)
			}
		})
	}
}

// Turned off, with no lane, or where ps may not run, a command has no limit and runs as before.
func TestRunLimitLinesWithoutALimit(t *testing.T) {
	for name, limit := range map[string]string{"off": "0", "no lane": "", "garbage": "x; echo no"} {
		_, dir := limitHome(t, limit)
		for _, shell := range []string{"zsh", "bash"} {
			plain, _ := inShell(t, shell, ": \n", "ulimit -u")
			if got, code := inShell(t, shell, runLimitLines("s", dir), "ulimit -u"); got != plain || code != 0 {
				t.Errorf("%s in %s: %q (exit %d), want %q", name, shell, got, code, plain)
			}
		}
	}
	_, dir := limitHome(t, "200")
	plain, _ := inShell(t, "bash", ": \n", "ulimit -u")
	if got, _ := inShell(t, "bash", "ps() { return 1; }\n"+runLimitLines("s", dir), "ulimit -u"); got != plain {
		t.Errorf("where ps is refused: %q, want %q", got, plain)
	}
}

func TestRunLimitSessionStartWritesOnce(t *testing.T) {
	limitHome(t, "200")
	env := filepath.Join(t.TempDir(), "env.sh")
	old := resourceSocket
	t.Cleanup(func() { resourceSocket = old })
	resourceSocket = func() string { return "" }
	RunLimitSessionStart(quietLog, "s-1", env)
	if _, err := os.Stat(env); err == nil {
		t.Error("written with no lane to explain a refusal")
	}
	resourceSocket = func() string { return "/tmp/x.sock" }
	RunLimitSessionStart(quietLog, "bad'; rm x", env)
	if _, err := os.Stat(env); err == nil {
		t.Error("a session name that is not plain was written into a shell file")
	}
	if err := os.WriteFile(env, []byte("export TMPDIR='/x'\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	RunLimitSessionStart(quietLog, "s-1", env)
	RunLimitSessionStart(quietLog, "s-1", env)
	b, _ := os.ReadFile(env)
	if !strings.HasPrefix(string(b), "export TMPDIR='/x'\n") || strings.Count(string(b), runLimitHead) != 1 {
		t.Errorf("env file:\n%s", b)
	}
}

// closedWriter is a hook whose answer the agent never gets.
type closedWriter struct{}

func (closedWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

// The lane hears that a runaway message was given only when it was written.
func TestRunawayMessageCountsWhenWritten(t *testing.T) {
	limitHome(t, "200")
	var mu sync.Mutex
	var told []string
	f := &fakeLane{answer: func(path string, req api.Req) (any, error) {
		switch path {
		case "/inbox":
			return &api.InboxResp{Questions: []string{"a question"}, Incidents: []api.IncidentNote{{ID: "i1", Text: "Catalyst stopped `x` to keep this computer from crashing."}}}, nil
		case "/told":
			mu.Lock()
			told = append(told, req.IncidentIDs...)
			mu.Unlock()
		}
		return &api.CountResp{}, nil
	}}
	serveFakeLane(t, f)
	ev := ResourceEvent{Agent: "claude", Session: "s", Tool: "Bash", Input: json.RawMessage(`{"command":"x"}`), Output: "fork: Resource temporarily unavailable"}
	give := func(w io.Writer) {
		_, finish := WithResourceNote(w, "PostToolUse", ResourceNote(quietLog, ev), 0)
		finish()
	}
	give(closedWriter{})
	if len(told) != 0 {
		t.Fatalf("told %v though nothing was written", told)
	}
	var out bytes.Buffer
	give(&out)
	if strings.Join(told, " ") != "i1" {
		t.Errorf("told %v", told)
	}
	if got := out.String(); !strings.Contains(got, "Catalyst stopped `x`") || strings.Index(got, "Catalyst stopped") > strings.Index(got, "a question") || strings.Contains(got, "process limit") {
		t.Errorf("answer %s", got)
	}
}

// A program refused at the limit says only "Resource temporarily unavailable": the agent is told
// where that came from.
func TestRefusedProcessIsExplained(t *testing.T) {
	limitHome(t, "200")
	serveFakeLane(t, &fakeLane{answer: func(path string, _ api.Req) (any, error) {
		if path == "/inbox" {
			return &api.InboxResp{}, nil
		}
		return &api.CountResp{}, nil
	}})
	ev := ResourceEvent{Agent: "claude", Session: "s", Tool: "Bash", Input: json.RawMessage(`{"command":"x"}`), Output: "bash: fork: Resource temporarily unavailable"}
	if got := ResourceNote(quietLog, ev).Text; !strings.Contains(got, "Catalyst's process limit refused new processes") {
		t.Errorf("note %q", got)
	}
	for _, other := range []string{"ok", "flock: Resource temporarily unavailable"} {
		ev.Output = other
		if got := ResourceNote(quietLog, ev).Text; got != "" {
			t.Errorf("%q got %q", other, got)
		}
	}
}

// A refused retry and a trial, as the hook sees them; the lane gets the command without secrets.
func TestResourceGateRunawayAnswers(t *testing.T) {
	_, dir := limitHome(t, "200")
	resp := &api.TouchResp{Refuse: "Catalyst stopped `x` earlier"}
	f := &fakeLane{answer: func(string, api.Req) (any, error) { return resp, nil }}
	serveFakeLane(t, f)
	secret := "ghp_" + strings.Repeat("aB3dE6gH9", 4)
	in, _ := json.Marshal(map[string]string{"command": "TOKEN=" + secret + " bash x.sh"})
	ev := ResourceEvent{Agent: "claude", Session: "s-1", Tool: "Bash", Input: in}
	if got := ResourceGate(quietLog, ev); got != "Catalyst stopped `x` earlier" {
		t.Errorf("refusal %q", got)
	}
	if strings.Contains(f.reqs[0].CmdShown, secret) || f.reqs[0].CmdShown == "" {
		t.Errorf("shown command %q", f.reqs[0].CmdShown)
	}
	resp = &api.TouchResp{RunLimit: 50}
	if got := ResourceGate(quietLog, ev); got != "" {
		t.Errorf("a trial was refused: %q", got)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "s-1.trial")); err == nil {
		t.Errorf("a command with a secret was written to disk (%d bytes)", len(b))
	}
	ev.Input = json.RawMessage(`{"command":"bash x.sh"}`)
	_ = ResourceGate(quietLog, ev)
	if b, _ := os.ReadFile(filepath.Join(dir, "s-1.trial")); !strings.HasPrefix(string(b), "50:eval '") {
		t.Errorf("trial file %q", b)
	}
	ResourceRenew(quietLog, ev)
	if _, err := os.Stat(filepath.Join(dir, "s-1.trial")); err == nil {
		t.Error("the trial file stays after its command")
	}
}

// The end-of-turn reminder counts as given when it was sent, not when it was fetched.
func TestReminderCountsWhenSent(t *testing.T) {
	var got api.Req
	serveFakeLane(t, &fakeLane{answer: func(path string, req api.Req) (any, error) {
		if path == "/turn-end" {
			return &api.InboxResp{Incidents: []api.IncidentNote{{ID: "i1,i2", Text: "still open"}}}, nil
		}
		got = req
		return &api.CountResp{}, nil
	}})
	ask := ResourceTurnEnd(quietLog, ResourceEvent{Agent: "claude", Session: "s"})
	if ask == nil || ask.Text != "still open" || got.Reminder {
		t.Fatalf("ask %+v, told %+v", ask, got)
	}
	ask.Sent()
	if !got.Reminder || strings.Join(got.IncidentIDs, " ") != "i1 i2" {
		t.Errorf("told %+v", got)
	}
}
