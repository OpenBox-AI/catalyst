//go:build darwin || linux

package muse

import (
	"bytes"
	"context"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/api"
	"github.com/openbox-ai/openbox-shift-left/internal/resources/lane"
)

type laneFunc func(path string, req api.Req) (any, error)

func (f laneFunc) HandleCtx(_ context.Context, path string, _ int, req api.Req) (any, error) {
	return f(path, req)
}

// Muse: a heavy command is held with the lane's reason, questions ride on
// the next model call (Muse reads no context after a tool call), and
// SessionEnd tells the lane.
func TestRunHookResourceLaneMuse(t *testing.T) {
	standaloneMuseTimelineEnv(t)
	sinks := t.TempDir()
	t.Setenv(devconfig.EnvHaltDir, t.TempDir())
	t.Setenv(devconfig.EnvEnforcementFile, filepath.Join(sinks, "enforcements.jsonl"))
	t.Setenv(devconfig.EnvPendingApprovalDir, filepath.Join(sinks, "pending-approvals"))
	t.Setenv("OPENBOX_ADVISORY_FILE", filepath.Join(sinks, "advisories.jsonl"))
	refuse, told := "", ""
	dir, err := os.MkdirTemp("/tmp", "obmu")
	if err != nil {
		t.Fatal(err)
	}
	var (
		mu    sync.Mutex
		asked []string
	)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- lane.Serve(ctx, dir, laneFunc(func(path string, req api.Req) (any, error) {
			mu.Lock()
			asked = append(asked, path+" "+req.Agent)
			if req.Cmd != "" && (req.CmdShown == "" || strings.Contains(req.CmdShown, "SYNTH")) {
				t.Errorf("%s: the command to store is %q", path, req.CmdShown)
			}
			mu.Unlock()
			switch path {
			case "/told":
				told = strings.Join(req.IncidentIDs, " ")
			case "/touch":
				if refuse != "" {
					return &api.TouchResp{Refuse: refuse}, nil
				}
				return &api.TouchResp{Kind: "cluster", Acquire: &api.AcquireResp{Reason: "6.0 GB is not there now.", Queue: 1}}, nil
			case "/inbox":
				return &api.InboxResp{Questions: []string{"[OpenBox] kind-dev is running with no lease. Still yours?"},
					Incidents: []api.IncidentNote{{ID: "i1", Text: "Catalyst stopped `bash shard.sh` to keep this computer from crashing."}}}, nil
			}
			return &api.CountResp{}, nil
		}))
	}()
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
	var logs bytes.Buffer
	quiet := log.New(&logs, "", 0)
	const session = "muse-resource-lane"
	checkout := t.TempDir()
	event := func(name string) string { return strings.ReplaceAll(fixture(t, name, session), "/tmp/proj", checkout) }

	var out bytes.Buffer
	pre := strings.ReplaceAll(event("pre-tool-use-bash"), `"ls -la"`, `"DB_PASSWORD=SYNTHpw9x kind create cluster"`)
	RunHook("PreToolUse", strings.NewReader(pre), &out, quiet)
	if !strings.Contains(out.String(), "not enough memory for a cluster lease") {
		t.Fatalf("PreToolUse = %q\nlog: %s", out.String(), logs.String())
	}
	out.Reset()
	RunHook("PreLLMCall", strings.NewReader(event("pre-llm-call")), &out, quiet)
	if !strings.Contains(out.String(), "kind-dev is running with no lease") {
		t.Fatalf("PreLLMCall = %q\nlog: %s", out.String(), logs.String())
	}
	RunHook("SessionEnd", strings.NewReader(event("session-end")), io.Discard, quiet)
	mu.Lock()
	got := strings.Join(asked, "|")
	mu.Unlock()
	if want := "/touch muse|/renew muse|/inbox muse|/told muse|/vault/session_end muse|/end muse"; got != want {
		t.Fatalf("the lane was asked %q, want %q", got, want)
	}
	// A subagent's end releases its leases and leaves the chat's Vault access.
	const child = "muse-resource-child"
	writeParentJournal(t, pointSessionLogs(t), session, linkRecord(session, child, "reminder"))
	RunHook("SessionEnd", strings.NewReader(strings.ReplaceAll(event("session-end"), session, child)), io.Discard, quiet)
	mu.Lock()
	after := strings.TrimPrefix(strings.Join(asked, "|"), got)
	mu.Unlock()
	if after != "|/end muse" {
		t.Errorf("a subagent's end asked the lane %q", after)
	}

	// A command that ran away: told before the next model call, and refused
	// when it is asked again unchanged.
	if told != "i1" || !strings.Contains(out.String(), "Catalyst stopped `bash shard.sh` to keep") {
		t.Errorf("told %q with %q", told, out.String())
	}
	mu.Lock()
	refuse = "Catalyst stopped `bash shard.sh` earlier: it grew to 212 processes."
	mu.Unlock()
	out.Reset()
	RunHook("PreToolUse", strings.NewReader(pre), &out, quiet)
	if !strings.Contains(out.String(), `"permissionDecision":"deny"`) || !strings.Contains(out.String(), refuse) {
		t.Errorf("an unchanged retry: %q", out.String())
	}
}
