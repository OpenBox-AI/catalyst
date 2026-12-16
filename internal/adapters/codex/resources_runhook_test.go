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
		`,"tool_name":"Bash","tool_use_id":"tu-1","tool_input":{"command":"docker compose up -d"}}`
	post := `{"hook_event_name":"PostToolUse","session_id":"` + sid + `","cwd":` + string(cwdJSON) +
		`,"tool_name":"Bash","tool_use_id":"tu-1","tool_input":{"command":"npm run dev"},"tool_response":{"stdout":""}}`
	end := `{"hook_event_name":"SessionEnd","session_id":"` + sid + `","cwd":` + string(cwdJSON) + `,"reason":"logout"}`

	var (
		mu    sync.Mutex
		asked []string
	)
	serveTestLane(t, laneFunc(func(path string, req api.Req) (any, error) {
		mu.Lock()
		asked = append(asked, path+" "+req.Session)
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
	want := "/touch " + sid + "|/renew " + sid + "|/inbox " + sid + "|/end " + sid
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
