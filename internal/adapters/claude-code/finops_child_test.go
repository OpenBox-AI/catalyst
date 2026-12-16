package claudecode

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

func TestFinopsChildTranscriptOriginAndIsolation(t *testing.T) {
	for _, scenario := range []string{"new", "resumed", "old-records", "different-path", "no-start", "missing-stop-path"} {
		t.Run(scenario, func(t *testing.T) {
			t.Setenv(devconfig.EnvHome, t.TempDir())
			t.Setenv(devconfig.EnvFinops, "1")
			home, _ := devconfig.Home()
			store, err := finops.Open(home)
			if err != nil {
				t.Fatal(err)
			}
			defer store.Close()
			status, err := store.Status()
			if err != nil {
				t.Fatal(err)
			}
			if err = store.Ensure(); err != nil {
				t.Fatal(err)
			}
			if status, err = store.Status(); err != nil {
				t.Fatal(err)
			}
			project := t.TempDir()
			parent := filepath.Join(t.TempDir(), "parent-session.jsonl")
			child := filepath.Join(parent[:len(parent)-len(".jsonl")], "subagents", "agent-child-one.jsonl")
			if err := os.MkdirAll(filepath.Dir(child), 0700); err != nil {
				t.Fatal(err)
			}
			line := func(id string) string {
				return fmt.Sprintf(`{"timestamp":%q,"isSidechain":true,"message":{"id":%q,"model":"claude-sonnet-4-5","usage":{"input_tokens":10,"output_tokens":4,"cache_read_input_tokens":3,"cache_creation_input_tokens":2}}}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), id)
			}
			write := func(path, value string) {
				t.Helper()
				if err := os.WriteFile(path, []byte(value), 0600); err != nil {
					t.Fatal(err)
				}
			}
			// Even a sidechain record in the parent cannot substitute for this child.
			write(parent, line("parent-only"))
			event := func(path string) *HookEvent {
				t.Helper()
				raw, _ := json.Marshal(map[string]string{"session_id": "parent-session", "agent_id": "child-one", "cwd": project, "transcript_path": parent, "agent_transcript_path": path})
				var ev HookEvent
				if err := json.Unmarshal(raw, &ev); err != nil {
					t.Fatal(err)
				}
				return &ev
			}
			if scenario == "resumed" {
				write(child, line("history"))
			}
			if scenario != "no-start" {
				collectFinopsHook(HookSubagentStart, event(""), project, "")
				requests, err := store.PendingCollections(status.Epoch, 100)
				if err != nil || len(requests) != 1 || requests[0].Path != child || !requests[0].NewSession {
					t.Fatalf("child start selected the wrong path or origin flag (requests=%d, err=%v)", len(requests), err)
				}
				drainFinopsTestCollections(t, store)
			}
			if scenario == "different-path" {
				child = filepath.Join(filepath.Dir(child), "actual-child.jsonl")
			}
			raw := line("child-call")
			if scenario == "old-records" {
				var old map[string]any
				if err := json.Unmarshal([]byte(line("pre-origin")), &old); err != nil {
					t.Fatal(err)
				}
				old["timestamp"] = "2000-01-01T00:00:00Z"
				encoded, _ := json.Marshal(old)
				raw = string(encoded) + "\n" + raw
			}
			if scenario == "resumed" {
				before, _ := os.ReadFile(child)
				raw = string(before) + raw
			}
			write(child, raw)
			stopPath := child
			if scenario == "missing-stop-path" {
				stopPath = ""
			}
			collectFinopsHook(HookSubagentStop, event(stopPath), project, "")
			requests, err := store.PendingCollections(status.Epoch, 100)
			if err != nil || len(requests) != 1 || requests[0].Path != stopPath {
				t.Fatalf("completion did not use supplied child path (requests=%d, err=%v)", len(requests), err)
			}
			drainFinopsTestCollections(t, store)
			collectFinopsHook(HookSubagentStop, event(stopPath), project, "")
			drainFinopsTestCollections(t, store)
			if scenario == "new" {
				if err := os.Rename(child, child+".old"); err != nil {
					t.Fatal(err)
				}
				write(child, line("replacement-history"))
				collectFinopsHook(HookSubagentStop, event(stopPath), project, "")
				drainFinopsTestCollections(t, store)
			}
			receipt, err := store.Receipt(finops.Query{Limit: 100})
			if err != nil {
				t.Fatal(err)
			}
			measured := 0
			for _, u := range receipt.Units {
				if u.Tokens.Total == nil {
					continue
				}
				measured++
				if u.NativeID != "child-call" || u.ParentID != "child-one" || *u.Tokens.Total != 19 {
					t.Fatalf("wrong child measurement: %+v", u)
				}
			}
			want := 0
			if scenario == "new" || scenario == "resumed" || scenario == "old-records" {
				want = 1
			}
			if measured != want {
				t.Fatalf("measured=%d, want=%d", measured, want)
			}
		})
	}
}

func TestFinopsChildStartPathRejectsAmbiguousIdentity(t *testing.T) {
	good := HookEvent{SessionID: "session", AgentID: "child", TranscriptPath: filepath.Join(t.TempDir(), "session.jsonl")}
	for _, change := range []func(*HookEvent){
		func(e *HookEvent) { e.AgentID = "../child" },
		func(e *HookEvent) { e.AgentID = "." },
		func(e *HookEvent) { e.AgentID = "" },
		func(e *HookEvent) { e.SessionID = "../session" },
		func(e *HookEvent) { e.TranscriptPath = filepath.Join(filepath.Dir(e.TranscriptPath), "other.jsonl") },
		func(e *HookEvent) { e.TranscriptPath = "session.jsonl" },
	} {
		ev := good
		change(&ev)
		if finopsChildStartPath(&ev) != "" {
			t.Fatal("constructed candidate from invalid identity")
		}
	}
}
