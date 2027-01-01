//go:build darwin || linux

package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/lane"
)

// laneFunc is a resource lane that answers with a function.
type laneFunc func(path string, req api.Req) (any, error)

func (f laneFunc) HandleCtx(_ context.Context, path string, _ int, req api.Req) (any, error) {
	return f(path, req)
}

// serveTestLane serves h as the resource lane the hooks reach.
func serveTestLane(t *testing.T, h lane.Handler) {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "obcx")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- lane.Serve(ctx, dir, h) }()
	sock := lane.SocketPath(dir)
	for i := 0; i < 100; i++ {
		if _, err := os.Stat(sock); err == nil {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	restore := hookflow.UseResourceSocketForTest(sock)
	t.Cleanup(func() {
		restore()
		cancel()
		<-done
		os.RemoveAll(dir)
	})
}

// Codex, through its real hook: a heavy command the lane has no memory for is denied with
// the lane's reason; questions ride on the next hook's answer; SessionEnd
// tells the lane; and with no lane every call goes on.
func TestRunHookResourceLaneCodex(t *testing.T) {
	standaloneHookEnv(t)
	cwd := t.TempDir()
	cwdJSON, _ := json.Marshal(cwd)
	const sid = "codex-resource-lane"
	pre := `{"hook_event_name":"PreToolUse","session_id":"` + sid + `","cwd":` + string(cwdJSON) +
		`,"tool_name":"Bash","tool_use_id":"tu-1","tool_input":{"command":"DB_PASSWORD=SYNTHpw9x docker compose up -d"}}`
	post := `{"hook_event_name":"PostToolUse","session_id":"` + sid + `","cwd":` + string(cwdJSON) +
		`,"tool_name":"Bash","tool_use_id":"tu-1","tool_input":{"command":"DB_PASSWORD=SYNTHpw9x npm run dev"},"tool_response":{"stdout":""}}`
	end := `{"hook_event_name":"SessionEnd","session_id":"` + sid + `","cwd":` + string(cwdJSON) + `,"reason":"logout"}`

	var (
		mu    sync.Mutex
		asked []string
	)
	serveTestLane(t, laneFunc(func(path string, req api.Req) (any, error) {
		mu.Lock()
		asked = append(asked, path+" "+req.Session)
		if req.Cmd != "" && (req.CmdShown == "" || strings.Contains(req.CmdShown, "SYNTH")) {
			t.Errorf("%s: the command to store is %q", path, req.CmdShown)
		}
		mu.Unlock()
		switch path {
		case "/touch":
			return &api.TouchResp{Kind: "compose", Acquire: &api.AcquireResp{Reason: "3.0 GB is not there now. You are number 1 in the queue.", Queue: 1}}, nil
		case "/inbox":
			return &api.InboxResp{Questions: []string{"[OpenBox] srv:3000 is running with no lease. Still yours?"}}, nil
		}
		return &api.CountResp{}, nil
	}))

	var out bytes.Buffer
	RunHook("PreToolUse", strings.NewReader(pre), &out, log.New(io.Discard, "", 0))
	if !strings.Contains(out.String(), `"permissionDecision":"deny"`) || !strings.Contains(out.String(), "not enough memory for a compose lease") {
		t.Fatalf("PreToolUse = %q", out.String())
	}
	out.Reset()
	RunHook("PostToolUse", strings.NewReader(post), &out, log.New(io.Discard, "", 0))
	if lines := strings.Count(strings.TrimSpace(out.String()), "\n") + 1; lines != 1 || !strings.Contains(out.String(), "srv:3000 is running with no lease") {
		t.Fatalf("PostToolUse = %q", out.String())
	}
	RunHook("SessionEnd", strings.NewReader(end), &bytes.Buffer{}, log.New(io.Discard, "", 0))
	want := "/touch " + sid + "|/renew " + sid + "|/inbox " + sid + "|/vault/session_end " + sid + "|/end " + sid
	mu.Lock()
	got := strings.Join(asked, "|")
	mu.Unlock()
	if got != want {
		t.Fatalf("the lane was asked %q, want %q", got, want)
	}

	// No lane: the same command goes on, with nothing said about it.
	restore := hookflow.UseResourceSocketForTest("")
	defer restore()
	out.Reset()
	RunHook("PreToolUse", strings.NewReader(pre), &out, log.New(io.Discard, "", 0))
	if strings.Contains(out.String(), "deny") || strings.Contains(out.String(), "memory") {
		t.Fatalf("with no lane, PreToolUse = %q", out.String())
	}
}

// A command that ran away: its message rides on the next answer the agent reads
// and counts as told once written, a refused retry gives the reason again in the
// tool's own terms, and the command itself is never changed.
func TestRunHookRunawayCodex(t *testing.T) {
	standaloneHookEnv(t)
	cwdJSON, _ := json.Marshal(t.TempDir())
	const sid = "codex-runaway"
	const message = "Catalyst stopped `bash shard.sh` to keep this computer from crashing."
	var (
		mu     sync.Mutex
		told   []string
		refuse = "Catalyst stopped `bash shard.sh` earlier: it grew to 212 processes."
		notes  = []api.IncidentNote{{ID: "i1", Text: message}}
	)
	serveTestLane(t, laneFunc(func(path string, req api.Req) (any, error) {
		mu.Lock()
		defer mu.Unlock()
		switch path {
		case "/touch":
			return &api.TouchResp{Refuse: refuse}, nil
		case "/inbox":
			return &api.InboxResp{Incidents: notes}, nil
		case "/told":
			told, notes = append(told, req.IncidentIDs...), nil
		}
		return &api.CountResp{}, nil
	}))
	event := func(hook, more string) string {
		return `{"hook_event_name":"` + hook + `","session_id":"` + sid + `","cwd":` + string(cwdJSON) +
			`,"tool_name":"Bash","tool_use_id":"tu-1","tool_input":{"command":"bash shard.sh"}` + more + `}`
	}
	answer := func(hook, more string) (doc struct {
		HSO struct {
			Event        string          `json:"hookEventName"`
			Context      string          `json:"additionalContext"`
			Decision     string          `json:"permissionDecision"`
			Reason       string          `json:"permissionDecisionReason"`
			UpdatedInput json.RawMessage `json:"updatedInput"`
		} `json:"hookSpecificOutput"`
	}) {
		t.Helper()
		var out bytes.Buffer
		RunHook(hook, strings.NewReader(event(hook, more)), &out, log.New(io.Discard, "", 0))
		if s := strings.TrimSpace(out.String()); s != "" {
			if err := json.Unmarshal([]byte(s), &doc); err != nil {
				t.Fatalf("%s wrote %q: %v", hook, s, err)
			}
		}
		return doc
	}
	if got := answer("PostToolUse", `,"tool_response":"Exit code: 137"`).HSO; got.Event != "PostToolUse" || got.Context != message {
		t.Errorf("after the command: %+v", got)
	}
	if strings.Join(told, " ") != "i1" {
		t.Errorf("told %v", told)
	}
	if got := answer("PreToolUse", "").HSO; got.Decision != "deny" || got.Reason != refuse {
		t.Errorf("an unchanged retry: %+v", got)
	}
	mu.Lock()
	refuse = ""
	mu.Unlock()
	if got := answer("PreToolUse", "").HSO; got.Decision != "" || len(got.UpdatedInput) != 0 {
		t.Errorf("a command that may run was changed or answered: %+v", got)
	}
}
