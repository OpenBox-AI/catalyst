package hookflow

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig/devconfigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestWindowConnectedModeUsesMeasuredGroupWithoutWriterAttribution(t *testing.T) {
	f := newPerCall(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeCloud)
	root := filepath.Join(f.root, "sibling")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	gitIn(t, root, "init", "-q")
	raw, _ := json.Marshal(map[string]string{"cmd": "pwd", "workdir": root})
	first := WorktreeTool{Scope: f.scope, Cwd: f.root, Tool: "exec_command", ID: "first", Input: raw}
	second := first
	second.ID = "second"
	for _, tool := range []WorktreeTool{first, second} {
		BeginWorktreeObservation(t.Context(), tool, ApplyResult{WriteState: "empty"})
	}
	if err := os.WriteFile(filepath.Join(root, "changed"), []byte("result"), 0600); err != nil {
		t.Fatal(err)
	}
	if e := FinishWorktreeObservation(t.Context(), first, false); e.Outcome != "" {
		t.Fatal("group closed early")
	}
	e := FinishWorktreeObservation(t.Context(), second, false)
	if e.Window == nil || e.Window.Checkout != root || len(e.Changes) != 1 || e.attributableWindow() {
		t.Fatalf("connected comparison or writer attribution wrong: %+v", e)
	}
	dir := withTraceDir(t)
	a := NewTraceActivity(f.scope.Provider, "PostToolUse").WithScope(f.scope)
	e.record(log.New(io.Discard, "", 0), f.scope, a, second, nil)
	rows, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == worktreeEffectStage })
	if err != nil || len(rows) != 1 || rows[0].Detail["single"] != false || rows[0].Detail["tool_use_id"] != nil {
		t.Fatal("group record names the closing tool as writer")
	}
	devconfigtest.SetLocalConstraints(t, false)
	BeginWorktreeObservation(t.Context(), first, ApplyResult{WriteState: "empty"})
	if got := FinishWorktreeObservation(t.Context(), first, false); got.Outcome != "" || got.Window != nil {
		t.Fatal("disabled constraints measured a window")
	}
}

func TestWindowCheckoutsUseActualCommandDirectories(t *testing.T) {
	f := newPerCall(t)
	parent := f.root
	var roots []string
	for _, name := range []string{"one", "two", "three", "four"} {
		root := filepath.Join(parent, name)
		if err := os.Mkdir(root, 0700); err != nil {
			t.Fatal(err)
		}
		gitIn(t, root, "init", "-q")
		roots = append(roots, root)
	}
	for _, tc := range []struct {
		name, cmd, wd, reason string
		want                  int
	}{
		{"explicit workdir", "pwd", roots[0], "", 1}, {"named checkout", "git -C one status", parent, "", 1},
		{"limit", "git -C one status && git -C two status && git -C three status && git -C four status", parent, "checkout_limit", 3},
		{"outside", "pwd", parent, "no_checkout", 0}, {"unresolved", `cd "$UNKNOWN" && pwd`, parent, "run_directory_unknown", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"cmd": tc.cmd, "workdir": tc.wd})
			tool := WorktreeTool{Scope: f.scope, Cwd: parent, Tool: "exec_command", ID: "call", Input: raw}
			BeginWorktreeObservation(t.Context(), tool, ApplyResult{WriteState: "empty"})
			e := FinishWorktreeObservation(t.Context(), tool, false)
			if e.Reason != tc.reason {
				t.Fatalf("gap=%q wanted %q", e.Reason, tc.reason)
			}
			var effects []WorktreeEffect
			if e.Window != nil {
				effects = append([]WorktreeEffect{e}, e.Additional...)
			}
			if len(effects) != tc.want {
				t.Fatalf("%d comparisons, want %d", len(effects), tc.want)
			}
			for _, w := range effects {
				if !slices.Contains(roots[:tc.want], w.Window.Checkout) || !w.Window.Single {
					t.Fatalf("unexpected window: %+v", w.Window)
				}
			}
		})
	}
}

func TestWindowBackgroundUntilOwningTurnEnds(t *testing.T) {
	f := newPerCall(t)
	gitRepoWithEdit(t, f.root)
	tool := WorktreeTool{Scope: f.scope, Cwd: f.root, Tool: "Bash", ID: "job", Input: json.RawMessage(`{"command":"run job"}`)}
	run := func(id string, async bool) WorktreeEffect {
		tool.ID = id
		tool.InProgress = async
		BeginWorktreeObservation(t.Context(), tool, ApplyResult{WriteState: "empty"})
		return FinishWorktreeObservation(t.Context(), tool, false)
	}
	if e := run("job", true); e.Window == nil || e.Window.Single || e.Reason != "background_member" {
		t.Fatalf("async: %+v", e)
	}
	if e := run("next", false); e.Window == nil || e.Window.Single {
		t.Fatalf("later window reported single: %+v", e)
	} else if !slices.Contains(e.Window.OtherRunning, "job") {
		t.Fatalf("background member missing from later comparison: %+v", e.Window)
	}
	MarkMissingWorktreeResults(t.Context(), TraceActivity{}, f.scope, false)
	if e := run("new-turn", false); e.Window == nil || !e.Window.Single {
		t.Fatalf("new turn did not start clean: %+v", e)
	}
}

func TestWindowPrunesAbandonedBeforeSnapshotAtMemberLifetime(t *testing.T) {
	f := newPerCall(t)
	gitRepoWithEdit(t, f.root)
	tool := WorktreeTool{Scope: f.scope, Cwd: f.root, Tool: "Bash", ID: "unreturned", Input: json.RawMessage(`{"command":"pwd"}`)}
	BeginWorktreeObservation(t.Context(), tool, ApplyResult{WriteState: "empty"})
	dir, err := worktreeObservationDir()
	if err != nil {
		t.Fatal(err)
	}
	entries, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	stale := time.Now().Add(-11 * time.Minute)
	count := 0
	for _, p := range entries {
		if len(filepath.Base(p)) == 64+len(".json") {
			count++
			if err := os.Chtimes(p, stale, stale); err != nil {
				t.Fatal(err)
			}
		}
	}
	if count != 1 {
		t.Fatalf("got %d active registries", count)
	}
	pruneWorktreeObservations()
	if e := FinishWorktreeObservation(t.Context(), tool, false); e.Reason != "missing_baseline" {
		t.Fatalf("abandoned text retained past member lifetime: %+v", e)
	}
}

func TestWindowRewrittenNativeMemberUsesActualCompletion(t *testing.T) {
	f := newPerCall(t)
	gitRepoWithEdit(t, f.root)
	shell := WorktreeTool{Scope: f.scope, Cwd: f.root, Tool: "Bash", ID: "shell", Input: json.RawMessage(`{"command":"pwd"}`)}
	BeginWorktreeObservation(t.Context(), shell, ApplyResult{WriteState: "empty"})
	tool := WorktreeTool{Scope: f.scope, Cwd: f.root, Tool: "Write", ID: "rewritten", Input: json.RawMessage(`{"file_path":"a.txt","content":"write fixture"}`)}
	field := "github" + "_token"
	dec := decision.Decision{FailOpen: true, RedactedContent: &client.Content{FileText: "write " + decision.Placeholder(field)}, RedactionCategories: []string{field}}
	var wire bytes.Buffer
	res := ApplyDecision(&wire, dec, true, tool.Input, rewriteContract{})
	var received struct {
		Hook struct {
			Input json.RawMessage `json:"updatedInput"`
		} `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(wire.Bytes(), &received); err != nil || !res.Redacted || received.Hook.Input == nil {
		t.Fatalf("rewrite not delivered: %v", err)
	}
	BeginWorktreeObservation(t.Context(), tool, res)
	FinishWorktreeObservation(t.Context(), shell, false)
	tool.Input = json.RawMessage(`{"file_path":"a.txt","content":"unrelated"}`)
	if e := FinishWorktreeObservation(t.Context(), tool, false); e.Window != nil || e.Reason != "input_mismatch" {
		t.Fatal("unrelated rewrite borrowed a baseline")
	}
	tool.Input = received.Hook.Input
	other := tool
	other.Agent = "other"
	if e := FinishWorktreeObservation(t.Context(), other, false); e.Window != nil {
		t.Fatal("different native identity borrowed a baseline")
	}
	other = tool
	other.Cwd = t.TempDir()
	if e := FinishWorktreeObservation(t.Context(), other, false); e.Window != nil {
		t.Fatal("different working directory borrowed a baseline")
	}
	if e := FinishWorktreeObservation(t.Context(), tool, false); e.Window == nil || len(e.Window.Members) != 2 {
		t.Fatalf("paired rewrite comparison lost: %+v", e)
	}
	if e := FinishWorktreeObservation(t.Context(), tool, false); e.Window != nil {
		t.Fatal("duplicate completion reused a window")
	}
}

func TestWindowDeclaredWriteJoinsTargetCheckout(t *testing.T) {
	f := newPerCall(t)
	target := filepath.Join(f.root, "repo")
	if err := os.Mkdir(target, 0700); err != nil {
		t.Fatal(err)
	}
	gitIn(t, target, "init", "-q")
	shell := WorktreeTool{Scope: f.scope, Cwd: target, Tool: "Bash", ID: "shell", Input: json.RawMessage(`{"command":"pwd"}`)}
	BeginWorktreeObservation(t.Context(), shell, ApplyResult{WriteState: "empty"})
	path := filepath.Join(target, "new.txt")
	raw, _ := json.Marshal(map[string]string{"file_path": path, "content": "example"})
	write := WorktreeTool{Scope: f.scope, Cwd: f.root, Tool: "Write", ID: "write", Input: raw}
	BeginWorktreeObservation(t.Context(), write, ApplyResult{WriteState: "empty"})
	if e := FinishWorktreeObservation(t.Context(), shell, false); e.Outcome != "" {
		t.Fatal("shell closed before joined write")
	}
	if err := os.WriteFile(path, []byte("example"), 0600); err != nil {
		t.Fatal(err)
	}
	e := FinishWorktreeObservation(t.Context(), write, false)
	if e.Window == nil || e.Window.Single || e.Window.DeclaredBy[path] != "write" {
		t.Fatalf("missing declared member: %+v", e.Window)
	}
}

func TestWindowLinkedWorktreeAndCrossSessionMissingMember(t *testing.T) {
	f := newPerCall(t)
	gitRepoWithEdit(t, f.root)
	linked := filepath.Join(t.TempDir(), "linked")
	gitIn(t, f.root, "worktree", "add", "--detach", linked)
	linked, err := filepath.EvalSymlinks(linked)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(map[string]string{"cmd": "pwd", "workdir": linked})
	first := WorktreeTool{Scope: f.scope, Cwd: f.root, Tool: "exec_command", ID: "first", Input: raw, Capture: true}
	other := first
	other.Scope.SessionID = "other-session"
	other.ID = "other"
	BeginWorktreeObservation(t.Context(), first, ApplyResult{WriteState: "empty"})
	BeginWorktreeObservation(t.Context(), other, ApplyResult{WriteState: "empty"})
	if err := os.WriteFile(filepath.Join(linked, "new"), []byte("linked change"), 0600); err != nil {
		t.Fatal(err)
	}
	MarkMissingWorktreeResults(t.Context(), TraceActivity{}, other.Scope, true)
	e := FinishWorktreeObservation(t.Context(), first, false)
	if e.Window == nil || e.Window.Single || e.Window.Checkout != linked || e.Reason != "missing_completion" || len(e.Changes) != 1 || e.Changes[0].Path != filepath.Join(linked, "new") {
		t.Fatalf("linked group failed: %+v", e)
	}
}

func TestWindowRegistryRotatesAtMemberCap(t *testing.T) {
	f := newPerCall(t)
	gitRepoWithEdit(t, f.root)
	dir := withTraceDir(t)
	scope := NewTraceActivity(f.scope.Provider, "PreToolUse").WithScope(f.scope)
	ctx := WithTraceActivity(t.Context(), scope)
	tool := WorktreeTool{Scope: f.scope, Cwd: f.root, Tool: "Bash", Input: json.RawMessage(`{"command":"pwd"}`)}
	for i := range maxWorktreeCalls + 1 {
		tool.ID = fmt.Sprint(i)
		BeginWorktreeObservation(ctx, tool, ApplyResult{WriteState: "empty"})
	}
	rows, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == worktreeEffectStage })
	if err != nil || len(rows) != 1 || rows[0].Detail["single"] != false {
		t.Fatalf("rotation failed: %d, %v", len(rows), err)
	}
	e := FinishWorktreeObservation(ctx, tool, false)
	if e.Window == nil || e.Window.Single || len(e.Window.Members) > maxWorktreeCalls || !slices.Contains(e.Window.Members, tool.ID) {
		t.Fatalf("rotated window cap or attribution wrong: %+v", e.Window)
	}
}

func TestReplayFixtureMeasuredShare(t *testing.T) {
	var fixture struct {
		Calls []struct {
			Event, Dir string
			Session    string   `json:"session_id"`
			Member     string   `json:"tool_use_id"`
			Kind       string   `json:"tool_kind"`
			Dirs       []string `json:"run_dirs"`
		}
	}
	raw, err := os.ReadFile("testdata/replay-261207-codex.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	f := newPerCall(t)
	logger := log.New(io.Discard, "", 0)
	active := map[string]*window{}
	memberDirs := map[string][]string{}
	measured := map[string]bool{}
	var sizes []int
	for _, call := range fixture.Calls {
		switch call.Event {
		case "PreToolUse":
			for _, dir := range call.Dirs {
				if dir == "dx" {
					continue
				}
				w := active[dir]
				if w == nil {
					w = &window{Checkout: dir}
					active[dir] = w
				}
				w.apply(windowEvent{Kind: "begin", Member: call.Member, ToolKind: call.Kind, Session: call.Session})
				w.apply(windowEvent{Kind: "scan_done"})
				memberDirs[call.Member] = append(memberDirs[call.Member], dir)
			}
		case "PostToolUse":
			for _, dir := range memberDirs[call.Member] {
				w := active[dir]
				if w != nil && w.apply(windowEvent{Kind: "finish", Member: call.Member}) {
					effect := WorktreeEffect{Window: &WindowEffect{ID: "replay-" + dir, Checkout: f.root, Single: w.single()}, Outcome: "no_change"}
					for _, m := range w.Members {
						effect.Window.Members = append(effect.Window.Members, m.Key)
					}
					effect.record(logger, f.scope, TraceActivity{}, WorktreeTool{ID: call.Member}, nil)
					if !effect.evaluated {
						t.Fatalf("closed window not evaluated: %s", dir)
					}
					sizes = append(sizes, len(w.Members))
					for _, m := range w.Members {
						measured[m.Key] = true
					}
					delete(active, dir)
				}
			}
		}
	}
	slices.Sort(sizes)
	if len(memberDirs) != 144 || len(sizes) == 0 {
		t.Fatalf("eligible=%d closed=%d", len(memberDirs), len(sizes))
	}
	share := float64(len(measured)) / float64(len(memberDirs))
	t.Logf("measured=%d eligible=%d share=%.3f median_members=%d closed_windows=%d", len(measured), len(memberDirs), share, sizes[len(sizes)/2], len(sizes))
	if share < 0.90 {
		t.Fatal("measured share below 90%")
	}
}

func TestWindowMembership(t *testing.T) {
	for _, test := range []struct {
		kind  string
		joins bool
	}{{"file", false}, {"file_write", true}, {"mcp", true}, {"other", true}, {"shell", true}} {
		t.Run(test.kind, func(t *testing.T) {
			var w window
			second := windowEvent{Kind: "begin", Member: "b", ToolKind: test.kind, DeclaredPaths: []string{"a.txt"}}
			w.apply(second)
			if (len(w.Members) > 0) != (test.kind == "shell") {
				t.Fatal("unexpected opener")
			}
			w = window{}
			w.apply(windowEvent{Kind: "begin", Member: "a", ToolKind: "shell"})
			w.apply(windowEvent{Kind: "scan_done"})
			w.apply(second)
			if w.apply(windowEvent{Kind: "finish", Member: "a"}) == test.joins {
				t.Fatal("wrong close timing")
			}
			if test.joins && (!w.apply(windowEvent{Kind: "finish", Member: "b"}) || !slices.Equal(w.Members[1].DeclaredPaths, second.DeclaredPaths)) {
				t.Fatal("joined member lost")
			}
			if w.single() == test.joins || !w.Closed {
				t.Fatal("wrong single/group")
			}
		})
	}
}

func TestWindowBoundaries(t *testing.T) {
	now := time.Now()
	var w window
	begin := windowEvent{Kind: "begin", Member: "a", Session: "main", ToolKind: "shell", At: now}
	w.apply(begin)
	w.apply(windowEvent{Kind: "begin", Member: "b", Session: "other", ToolKind: "shell", At: now})
	if !w.BaselineUncertain || w.single() {
		t.Fatal("join during scan claimed single")
	}
	if w.apply(windowEvent{Kind: "turn_end", Session: "main"}) || !w.Members[0].Done || w.Members[1].Done {
		t.Fatal("turn end settled other session")
	}
	if w.apply(windowEvent{Kind: "expire", Session: "other", At: now.Add(11 * time.Minute)}) {
		t.Fatal("session expired its own long-running member")
	}
	if w.apply(windowEvent{Kind: "expire", At: now.Add(time.Minute)}) || !w.apply(windowEvent{Kind: "expire", At: now.Add(10 * time.Minute)}) || !slices.Contains(w.Gaps, "missing_completion") {
		t.Fatal("expiry missed unfinished member")
	}
	var capped window
	for i := range maxWorktreeCalls {
		begin.Member = fmt.Sprint(i)
		if capped.apply(begin) {
			t.Fatal("closed below cap")
		}
	}
	begin.Member = "next"
	if !capped.apply(begin) || len(capped.Members) != maxWorktreeCalls {
		t.Fatal("cap did not close window")
	}
	var next window
	next.apply(begin)
	if len(next.Members) != 1 {
		t.Fatal("next member did not open window")
	}
	if !next.apply(windowEvent{Kind: "finish", Member: "next", Background: true}) || next.single() || !slices.Contains(next.Gaps, "background_member") {
		t.Fatal("background member not recorded")
	}
}

func TestWindowNeverSingleWithTwoMembers(t *testing.T) {
	rng := rand.New(rand.NewSource(17))
	for range 1000 {
		var w window
		members := rng.Perm(2 + rng.Intn(12))
		var running []int
		for i, k := range members {
			w.apply(windowEvent{Kind: "begin", ToolKind: "shell", Member: fmt.Sprint(k)})
			running = append(running, k)
			if i == 0 && rng.Intn(2) == 0 {
				w.apply(windowEvent{Kind: "scan_done"})
			}
			// Keep at least one member alive while later calls arrive.
			if len(running) > 1 && rng.Intn(2) == 0 {
				idx := rng.Intn(len(running))
				w.apply(windowEvent{Kind: "finish", Member: fmt.Sprint(running[idx])})
				running = slices.Delete(running, idx, idx+1)
				if w.single() || w.Closed {
					t.Fatal("interleaved group lost its remaining member")
				}
			}
		}
		for _, i := range rng.Perm(len(running)) {
			w.apply(windowEvent{Kind: "finish", Member: fmt.Sprint(running[i])})
			if w.single() {
				t.Fatal("multiple members reported single")
			}
		}
		if !w.Closed {
			t.Fatal("last completion did not close")
		}
	}
}

func TestWindowEndMatchesPersistedOwner(t *testing.T) {
	w := window{}
	w.apply(windowEvent{Kind: "begin", Member: "call", ToolKind: "shell", Session: "session", Agent: "worker", Turn: "worker-turn"})
	raw, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	var persisted window
	if err := json.Unmarshal(raw, &persisted); err != nil {
		t.Fatal(err)
	}
	m := persisted.Members[0]
	if m.Turn != "worker-turn" {
		t.Fatalf("persisted turn = %q", m.Turn)
	}
	var legacy windowMember
	if err := json.Unmarshal([]byte(`{"Session":"session","Agent":"worker","ID":"older-call"}`), &legacy); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, kind, agent, turn string
		current, older          bool
	}{
		{"parent stop", "native_turn_end", "", "worker-turn", false, false},
		{"worker stop", "native_turn_end", "worker", "worker-turn", true, false},
		{"legacy worker stop", "native_turn_end", "worker", "", false, true},
		{"wrong child turn", "agent_end", "worker", "different-turn", false, true},
		{"named child terminal", "agent_end", "worker", "worker-turn", true, true},
		{"unnamed child terminal", "agent_end", "", "worker-turn", false, false},
		{"session terminal", "turn_end", "", "", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			end := windowEvent{Kind: tc.kind, Session: "session", Agent: tc.agent, Turn: tc.turn}
			if end.endsMember(m) != tc.current || end.endsMember(legacy) != tc.older {
				t.Fatal("incorrect owner after registry roundtrip")
			}
			end.Session = "another-session"
			if end.endsMember(m) || end.endsMember(legacy) {
				t.Fatal("ended another session")
			}
		})
	}
}
