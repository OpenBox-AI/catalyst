//go:build darwin || linux

package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/lane"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/model"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/sysinfo"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/vaultlane"
)

// fakeLane answers the resource API the way a test says, and records what
// it was asked.
type fakeLane struct {
	mu     sync.Mutex
	paths  []string
	reqs   []api.Req
	answer func(path string, req api.Req) (any, error)
}

func (f *fakeLane) HandleCtx(ctx context.Context, path string, _ int, req api.Req) (any, error) {
	f.mu.Lock()
	f.paths, f.reqs = append(f.paths, path), append(f.reqs, req)
	f.mu.Unlock()
	return f.answer(path, req)
}

func (f *fakeLane) asked() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

func serveFakeLane(t *testing.T, f *fakeLane) {
	t.Helper()
	serveLane(t, f)
}

// serveLane serves f on a socket of its own and points the hooks at it.
func serveLane(t *testing.T, f lane.Handler) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "obrh") // a unix socket path must stay short on macOS
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- lane.Serve(ctx, dir, f) }()
	sock := lane.SocketPath(dir)
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	old := resourceSocket
	resourceSocket = func() string { return sock }
	t.Cleanup(func() {
		resourceSocket = old
		cancel()
		<-done
		os.RemoveAll(dir)
	})
}

func noLane(t *testing.T) {
	t.Helper()
	old := resourceSocket
	resourceSocket = func() string { return "" }
	t.Cleanup(func() { resourceSocket = old })
}

func laneShellInput(cmd string) json.RawMessage {
	b, _ := json.Marshal(map[string]any{"command": cmd})
	return b
}

var quietLog = log.New(io.Discard, "", 0)

func TestResourceGateHoldsWhatTheLaneRefuses(t *testing.T) {
	f := &fakeLane{answer: func(path string, req api.Req) (any, error) {
		if path != "/touch" || !req.Gate || req.Cmd != "docker compose up -d" || req.Via != "hook" || req.Agent != "claude" {
			t.Errorf("asked %s %+v", path, req)
		}
		return &api.TouchResp{Kind: "compose", Acquire: &api.AcquireResp{Reason: "4.0 GB is not there. You are number 2 in the queue.", Queue: 2}}, nil
	}}
	serveFakeLane(t, f)
	hold := ResourceGate(quietLog, ResourceEvent{Agent: "claude", Session: "s1", Tool: "Bash", Input: laneShellInput("docker compose up -d")})
	if !strings.Contains(hold, "not enough memory for a compose lease") || !strings.Contains(hold, "number 2 in the queue") {
		t.Fatalf("hold = %q", hold)
	}
}

func TestResourceGateLetsAGrantedCommandGoOn(t *testing.T) {
	f := &fakeLane{answer: func(string, api.Req) (any, error) {
		return &api.TouchResp{Kind: "compose", Acquire: &api.AcquireResp{Granted: true}}, nil
	}}
	serveFakeLane(t, f)
	if hold := ResourceGate(quietLog, ResourceEvent{Agent: "codex", Tool: "Bash", Input: laneShellInput("docker compose up")}); hold != "" {
		t.Fatalf("a granted lease held the call: %q", hold)
	}
	// Not a shell command: the lane is not asked at all.
	ResourceGate(quietLog, ResourceEvent{Agent: "codex", Tool: "Edit", Input: json.RawMessage(`{"file_path":"x"}`)})
	if got := f.asked(); len(got) != 1 {
		t.Fatalf("asked %v, want one /touch", got)
	}
}

// The lane is optional: not installed, erroring, a different version or
// slow, the call goes on, within the budget.
func TestResourceGateFailsOpen(t *testing.T) {
	ev := ResourceEvent{Agent: "claude", Tool: "Bash", Input: laneShellInput("kind create cluster")}
	t.Run("not installed", func(t *testing.T) {
		noLane(t)
		if hold := ResourceGate(quietLog, ev); hold != "" {
			t.Fatalf("hold = %q", hold)
		}
	})
	t.Run("error", func(t *testing.T) {
		serveFakeLane(t, &fakeLane{answer: func(string, api.Req) (any, error) { return nil, errors.New("boom") }})
		if hold := ResourceGate(quietLog, ev); hold != "" {
			t.Fatalf("hold = %q", hold)
		}
	})
	t.Run("socket that is not a lane", func(t *testing.T) {
		old := resourceSocket
		resourceSocket = func() string { return "/nonexistent/resources.sock" }
		t.Cleanup(func() { resourceSocket = old })
		if hold := ResourceGate(quietLog, ev); hold != "" {
			t.Fatalf("hold = %q", hold)
		}
	})
	t.Run("slow", func(t *testing.T) {
		release := make(chan struct{})
		defer close(release)
		serveFakeLane(t, &fakeLane{answer: func(string, api.Req) (any, error) {
			<-release
			return &api.TouchResp{Kind: "cluster", Acquire: &api.AcquireResp{Reason: "late"}}, nil
		}})
		start := time.Now()
		if hold := ResourceGate(quietLog, ev); hold != "" {
			t.Fatalf("hold = %q", hold)
		}
		if took := time.Since(start); took > resourceGateBudget+time.Second {
			t.Fatalf("the gate waited %s, past its budget", took)
		}
	})
}

func TestResourceNoteRenewsAndReadsTheInbox(t *testing.T) {
	f := &fakeLane{answer: func(path string, req api.Req) (any, error) {
		switch path {
		case "/renew":
			if req.Cmd != "npm run dev" || !req.RunInBackground {
				t.Errorf("renew %+v", req)
			}
			return &api.CountResp{N: 1}, nil
		case "/inbox":
			return &api.InboxResp{Questions: []string{"[OpenBox] srv:3000 is running with no lease.", "[OpenBox] The Mac is running hot."}}, nil
		}
		return nil, errors.New("unexpected " + path)
	}}
	serveFakeLane(t, f)
	in := json.RawMessage(`{"command":"npm run dev","run_in_background":true}`)
	note := ResourceNote(quietLog, ResourceEvent{Agent: "claude", Session: "s", Tool: "Bash", Input: in})
	if !strings.Contains(note.Text, "no lease") || !strings.Contains(note.Text, "running hot") {
		t.Fatalf("note = %q", note.Text)
	}
	if got := strings.Join(f.asked(), " "); got != "/renew /inbox" {
		t.Fatalf("asked %s", got)
	}
}

func TestResourceEndTellsTheLane(t *testing.T) {
	f := &fakeLane{answer: func(path string, req api.Req) (any, error) {
		if path != "/end" && path != "/vault/session_end" || req.Session != "s9" || req.Reason != "logout" {
			t.Errorf("asked %s %+v", path, req)
		}
		return &api.CountResp{}, nil
	}}
	serveFakeLane(t, f)
	ResourceEnd(quietLog, ResourceEvent{Agent: "claude", Session: "s9", Reason: "logout"})
	if got := strings.Join(f.asked(), " "); got != "/vault/session_end /end" {
		t.Fatalf("asked %s", got)
	}
	// A subagent's end leaves the Vault access of the chat that goes on.
	ResourceEnd(quietLog, ResourceEvent{Agent: "muse", Session: "s9", Reason: "logout", Subagent: true})
	if got := strings.Join(f.asked(), " "); got != "/vault/session_end /end /end" {
		t.Fatalf("asked %s", got)
	}
}

// A lane that never answers costs the hook one second, and a Vault that never
// answers leaves the lane its part of it.
func TestResourceEndKeepsItsBudget(t *testing.T) {
	release := make(chan struct{})
	defer close(release)
	ended := make(chan struct{}, 1)
	serveFakeLane(t, &fakeLane{answer: func(path string, _ api.Req) (any, error) {
		if path == "/end" {
			ended <- struct{}{}
		}
		<-release
		return &api.CountResp{}, nil
	}})
	start := time.Now()
	ResourceEnd(quietLog, ResourceEvent{Agent: "claude", Session: "s"})
	if took := time.Since(start); took > resourceEndBudget+500*time.Millisecond {
		t.Errorf("the hook waited %s", took)
	}
	select {
	case <-ended:
	default:
		t.Error("the lane was not told that the session ended")
	}
}

// From the session end hook to the Vault, for each agent: the callers are named
// from the process table, as for `openbox vault run` in the agent's shell.
func TestSessionEndHookEndsVaultGrants(t *testing.T) {
	t.Cleanup(approvalsigtest.Use())
	app := api.Caller{PID: 1, Agent: "you", Session: "you", Human: true, ViaApp: true, App: "Catalyst.app"}
	account := model.VaultAccount{Name: "staging", Kind: model.VaultPassword, Username: "test", MaxMinutes: 60}
	keeper := vaultlane.New(vaultlane.Options{Dir: t.TempDir(), ProxyAddr: "127.0.0.1:0",
		ProcStartID: func(pid int) (uint64, bool) { return uint64(pid), true },
		Identify: func(ctx context.Context, path string, peer int, r api.Req) api.Caller {
			switch path {
			case "/vault/status", "/vault/offer", "/vault/answer", "/vault/accounts":
				return app
			}
			return vaultlane.IdentifyFromProcs(ctx, path, peer, r)
		}})
	t.Cleanup(keeper.Close)
	serveLane(t, &lane.Mux{
		Default:  &fakeLane{answer: func(string, api.Req) (any, error) { return &api.CountResp{}, nil }},
		Prefixes: map[string]lane.Handler{vaultlane.Prefix: keeper},
	})
	if err := resourceCall(5*time.Second, "/vault/accounts", api.Req{VaultAccounts: []model.VaultAccount{account}}, nil); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { sysinfo.Procs.Set(nil) })
	// under makes this process a child of an agent.
	under := func(agent string, pid int) {
		sysinfo.Procs.Set(map[int]*sysinfo.Proc{os.Getpid(): {PID: os.Getpid(), PPID: pid}, pid: {PID: pid, Exe: "/opt/bin/" + agent}})
	}
	ask := func() (waits string) {
		t.Helper()
		err := resourceCall(5*time.Second, "/vault/request", api.Req{Via: "cli", Account: account.Name, Purpose: "test"}, nil)
		if need := (*api.NeedsApproval)(nil); errors.As(err, &need) {
			return need.ID
		} else if err != nil {
			t.Fatal(err)
		}
		return ""
	}
	approve := func(id string) {
		t.Helper()
		target, err := api.OfferFor(5*time.Second, id)
		if err != nil {
			t.Fatal(err)
		}
		var shown model.VaultAsk
		if err := json.Unmarshal(target.Held, &shown); err != nil {
			t.Fatal(err)
		}
		plain, _ := json.Marshal(api.SealedAnswer{Material: map[string]string{"password": "generated-for-this-test"}, VaultAccounts: []model.VaultAccount{account}})
		sealed, err := target.Seal(plain)
		if err != nil {
			t.Fatal(err)
		}
		yes := true
		if err := resourceCall(5*time.Second, "/vault/answer", api.Req{ApprovalID: id, Approve: &yes, Sealed: sealed, VaultShown: &shown}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for i, agent := range []string{"claude", "codex", "muse"} {
		mine, other := 900001+10*i, 900002+10*i
		for _, pid := range []int{mine, other} {
			under(agent, pid)
			approve(ask())
		}
		under(agent, mine)
		if ask() != "" {
			t.Errorf("%s: the same chat was asked for again", agent)
		}
		ResourceEnd(quietLog, ResourceEvent{Agent: agent, Session: "chat-1", Reason: "clear"})
		if ask() == "" {
			t.Errorf("%s: the next chat kept the grant", agent)
		}
		under(agent, other)
		if ask() != "" {
			t.Errorf("%s: the end reached another process", agent)
		}
	}
}

// The questions join the hook's one answer line: merged into a line another
// check writes, or written alone when nothing else is.
func TestWithResourceNoteMergesIntoTheOneLine(t *testing.T) {
	var out bytes.Buffer
	w, finish := WithResourceNote(&out, "PostToolUse", ResourceNotes{Text: "is srv:3000 yours?"}, 0)
	line := `{"hookSpecificOutput":{"hookEventName":"PostToolUse","additionalContext":"a finding"}}` + "\n"
	if n, err := io.WriteString(w, line); err != nil || n != len(line) {
		t.Fatalf("write = %d, %v", n, err)
	}
	finish()
	got := out.String()
	if strings.Count(got, "\n") != 1 {
		t.Fatalf("want one line, got %q", got)
	}
	var doc struct {
		HSO struct {
			Event   string `json:"hookEventName"`
			Context string `json:"additionalContext"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal([]byte(got), &doc); err != nil {
		t.Fatal(err)
	}
	if doc.HSO.Context != "a finding\n\nis srv:3000 yours?" {
		t.Fatalf("context = %q", doc.HSO.Context)
	}

	out.Reset()
	_, finish = WithResourceNote(&out, "UserPromptSubmit", ResourceNotes{Text: "is srv:3000 yours?"}, 0)
	finish()
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil || doc.HSO.Event != "UserPromptSubmit" || doc.HSO.Context != "is srv:3000 yours?" {
		t.Fatalf("alone: %q (%v)", out.String(), err)
	}

	// No note: the writer is the hook's own, untouched.
	out.Reset()
	w, finish = WithResourceNote(&out, "PostToolUse", ResourceNotes{Text: ""}, 0)
	finish()
	if w != io.Writer(&out) || out.Len() != 0 {
		t.Fatalf("no note changed the output: %q", out.String())
	}
}

// Under a tool's output cap the note is shortened to fit, never cut into a
// line the tool cannot read, and the answer it joins is kept whole.
func TestWithResourceNoteKeepsTheOutputCap(t *testing.T) {
	var out bytes.Buffer
	w, finish := WithResourceNote(&out, "PreLLMCall", ResourceNotes{Text: strings.Repeat("x", 5000)}, 512)
	line := `{"decision":"block","reason":"r"}` + "\n"
	if _, err := io.WriteString(w, line); err != nil {
		t.Fatal(err)
	}
	finish()
	var doc map[string]any
	if out.Len() >= 512 || json.Unmarshal(out.Bytes(), &doc) != nil || doc["decision"] != "block" || doc["reason"] != "r" {
		t.Fatalf("%d bytes: %q", out.Len(), out.String())
	}
	// A cap nothing fits under leaves the answer as it was.
	out.Reset()
	w, finish = WithResourceNote(&out, "PreLLMCall", ResourceNotes{Text: strings.Repeat("x", 5000)}, 40)
	if _, err := io.WriteString(w, line); err != nil {
		t.Fatal(err)
	}
	finish()
	if out.String() != line {
		t.Fatalf("changed under a cap nothing fits: %q", out.String())
	}
}

func TestResourceHoldDeniesInTheToolsTerms(t *testing.T) {
	var out bytes.Buffer
	res := ResourceHold(&out, quietLog, denyOnly{}, ResourceDenyText("cluster", "why"), nil)
	if !res.Refused || !res.Emitted || res.WriteState != "complete" {
		t.Fatalf("result = %+v", res)
	}
	if !strings.Contains(out.String(), "not enough memory for a cluster lease") {
		t.Fatalf("out = %q", out.String())
	}
}

func TestPowerShellIsAResourceShellOnWindowsOnly(t *testing.T) {
	for _, c := range []struct {
		goos, tool string
		want       bool
	}{{"windows", "PowerShell", true}, {"darwin", "PowerShell", false}, {"linux", "PowerShell", false}, {"darwin", "Bash", true}, {"windows", "Read", false}} {
		if got := isResourceShell(c.goos, c.tool); got != c.want {
			t.Errorf("%s %s: %v", c.goos, c.tool, got)
		}
	}
}
