package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

func TestWorkspaceInteractionRequiresOneLiveScope(t *testing.T) {
	isolateHome(t)
	project := seedDemoSession(t, "workspace-thread")
	scope := goalScopeOf(t, "workspace-thread")
	run := func(tool, id, root, interaction string, env map[string]string, success bool) {
		t.Helper()
		a, out, errb := testApp(env)
		args := []string{"session", "workspace-interaction", "--json", "--provider", tool, "--session", id, "--project", root, "--interaction", interaction}
		if code := a.run(args); (code == exitOK) != success {
			t.Fatalf("%v: exit %d, stdout %q, stderr %q", args, code, out, errb)
		}
		if success {
			doc := requireMachineLines(t, out.String())[0]
			if doc["session_ref"] != sessionRefPrefix+scope.Key() {
				t.Fatal(doc)
			}
		}
	}
	check := func(want string) {
		t.Helper()
		s, err := constraints.Load(scope)
		if err != nil || s.WorkspaceInteraction != want || s.EffectiveGoal().Text != "rework the OpenBox login page" {
			t.Fatalf("interaction %q, goal %q, error %v", s.WorkspaceInteraction, s.EffectiveGoal().Text, err)
		}
	}
	run(scope.Provider, scope.SessionID, project, "launch", map[string]string{"CLAUDECODE": "1"}, false)
	run(scope.Provider, scope.SessionID, project, "open", nil, false)
	run(scope.Provider, scope.SessionID, t.TempDir(), "launch", nil, false)
	run(scope.Provider, scope.SessionID, ".", "launch", nil, false)
	run("muse", scope.SessionID, project, "launch", nil, false)
	run(scope.Provider, "missing", project, "launch", nil, false)
	check("")
	run(scope.Provider, scope.SessionID, project, "launch", nil, true)
	check("launch")
	run(scope.Provider, scope.SessionID, project, "adoption", nil, true)
	run(scope.Provider, scope.SessionID, project, "launch", nil, true)
	check("adoption")
	other := scope
	other.AgentID = "second-profile"
	seedDemoGoal(t, other)
	run(scope.Provider, scope.SessionID, project, "adoption", nil, false)
	if s, err := constraints.Load(other); err != nil || s.WorkspaceInteraction != "" {
		t.Fatalf("changed another profile: %v", err)
	}
}

func TestSessionListWorkspaceContract(t *testing.T) {
	isolateHome(t)
	for _, tool := range provider.Supported() {
		seedDemoGoal(t, constraints.Scope{Provider: tool, AgentID: "agent", Checkout: t.TempDir(), SessionID: "same"})
	}
	for _, flags := range [][]string{
		{"--workspace-view", "other"}, {"--workspace-view="}, {"--workspace-agent", "codex"},
		{"--workspace-view", "chats", "--workspace-agent=unknown"}, {"--workspace-view", "all", "--workspace-agent="},
	} {
		a, out, errb := testApp(nil)
		if code := a.run(append([]string{"session", "list", "--json"}, flags...)); code != exitUsage || out.Len() != 0 {
			t.Fatalf("%v: exit %d output %q error %q", flags, code, out, errb)
		}
	}
	for _, tool := range provider.Supported() {
		a, out, errb := testApp(nil)
		if code := a.run([]string{"session", "list", "--json", "--workspace-view", "all", "--workspace-agent", tool}); code != exitOK {
			t.Fatal(errb)
		}
		doc := requireMachineLines(t, out.String())[0]
		rows := doc["sessions"].([]any)
		if doc["workspace_view"] != "all" || doc["origin_version"] != float64(1) || len(rows) != 1 {
			t.Fatal(doc)
		}
		row := rows[0].(map[string]any)
		if row["tool"] != tool || row["origin"] != "unknown" || row["origin_reason"] == nil || row["origin_reason"] == "" {
			t.Fatal(row)
		}
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "list", "--json", "--all"}); code != exitOK {
		t.Fatal(errb)
	}
	doc := requireMachineLines(t, out.String())[0]
	rows := doc["sessions"].([]any)
	if doc["workspace_view"] != nil || doc["origin_version"] != nil || len(rows) != 3 || rows[0].(map[string]any)["origin_reason"] != nil {
		t.Fatal(doc)
	}
}

func TestSessionListWorkspaceFiltersBeforePaging(t *testing.T) {
	var entries []sessionListEntry
	for i := range pageSize {
		entries = append(entries, sessionListEntry{Tool: "codex", SessionRef: fmt.Sprintf("internal-%d", i), Origin: "background"})
	}
	entries = append(entries,
		sessionListEntry{Tool: "muse", SessionRef: "other", Origin: "user"},
		sessionListEntry{Tool: "codex", SessionRef: "chat", Origin: "user"},
	)
	matches := workspaceEntries(entries, "chats", "codex")
	doc := sessionListDocument(matches, "all", "", nil, false, pageReq{Number: 1})
	if rows := doc["sessions"].([]sessionListEntry); len(rows) != 1 || rows[0].SessionRef != "chat" || doc["page"].(pageInfo).Total != 1 {
		t.Fatal(doc)
	}
	doc = sessionListDocument(matches, "all", "internal", map[string]bool{"internal-1": true, "other": true}, false, pageReq{Number: 1})
	if doc["page"].(pageInfo).Total != 0 || doc["ancestors"] != nil {
		t.Fatal(doc)
	}
}

func TestSessionListWorkspaceChildrenAndPending(t *testing.T) {
	entries := []sessionListEntry{
		{SessionRef: "grandchild", ParentSessionRef: "child", Origin: "subagent"},
		{SessionRef: "child", ParentSessionRef: "chat", Origin: "subagent"},
		{SessionRef: "chat", Origin: "user"},
		{SessionRef: "orphan", ParentSessionRef: "missing", Origin: "subagent"},
		{SessionRef: "unknown", Origin: "unknown"},
		{SessionRef: "held", ParentSessionRef: "scan", Origin: "subagent", PendingQuestion: true},
		{SessionRef: "scan", Origin: "background"},
	}
	for view, want := range map[string][]string{
		"chats":       {"grandchild", "child", "chat", "held"},
		"background":  {"held", "scan"},
		"unconfirmed": {"orphan", "unknown"},
		"all":         {"grandchild", "child", "chat", "orphan", "unknown", "held", "scan"},
	} {
		var got []string
		for _, e := range workspaceEntries(entries, view, "") {
			got = append(got, e.SessionRef)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: got %v want %v", view, got, want)
		}
	}
	chats := workspaceEntries(entries, "chats", "")
	doc := sessionListDocument(chats, "needs-you", "", nil, false, pageReq{Number: 1})
	if rows := doc["sessions"].([]sessionListEntry); len(rows) != 1 || rows[0].Origin != "subagent" || rows[0].ParentSessionRef != "" || doc["ancestors"] != nil {
		t.Fatal(doc)
	}
	doc = sessionListDocument(chats, "all", "grandchild", nil, false, pageReq{Number: 1})
	if doc["page"].(pageInfo).Total != 1 || len(doc["ancestors"].([]sessionListEntry)) != 2 {
		t.Fatal(doc)
	}
	entries[5].PendingQuestion = false
	if got := workspaceEntries(entries, "chats", ""); len(got) != 3 {
		t.Fatal(got)
	}
}

func TestSessionListWorkspacePendingDecision(t *testing.T) {
	isolateHome(t)
	scope := constraints.Scope{Provider: "claude-code", AgentID: "agent", Checkout: t.TempDir(), SessionID: "held"}
	seedDemoGoal(t, scope)
	for _, binding := range []string{"unverified", ""} {
		if _, err := constraints.Update(scope, func(s *constraints.State) error { s.FollowThrough.Pending = binding; return nil }); err != nil {
			t.Fatal(err)
		}
		a, out, errb := testApp(nil)
		if code := a.run([]string{"session", "list", "--json", "--workspace-view", "chats"}); code != exitOK {
			t.Fatal(errb)
		}
		var doc struct{ Sessions []sessionListEntry }
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		if binding != "" {
			if len(doc.Sessions) != 1 || !doc.Sessions[0].PendingQuestion || doc.Sessions[0].Origin != "unknown" {
				t.Fatal(doc)
			}
		} else if len(doc.Sessions) != 0 {
			t.Fatal(doc)
		}
	}
}

// Compare list construction on the same retained records without provider
// accounts, live files, model calls, or clock-dependent pass thresholds.
func BenchmarkWorkspaceList(b *testing.B) {
	for _, size := range []int{50, 5000} {
		rows := make([]sessionListEntry, size)
		for i := range rows {
			id := fmt.Sprintf("session-%d", i)
			rows[i] = sessionListEntry{Tool: "claude-code", SessionID: id, SessionRef: "ref-" + id, agentID: "profile"}
			if i%2 == 0 {
				rows[i].workspaceInteraction = "launch"
			}
		}
		for _, view := range []string{"legacy", "chats", "all"} {
			for _, page := range []int{1, 2} {
				if size == 50 && page == 2 {
					continue
				}
				b.Run(fmt.Sprintf("%d/%s/page-%d", size, view, page), func(b *testing.B) {
					b.ReportAllocs()
					times := make([]int64, 0, b.N)
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						start := time.Now()
						entries := slices.Clone(rows)
						if view == "legacy" {
							annotateSessionOrigins(nil, entries)
						} else {
							annotateWorkspaceOrigins(nil, entries)
							entries = workspaceEntries(entries, view, "")
						}
						doc := sessionListDocument(entries, "all", "", nil, false, pageReq{Number: page})
						if len(doc["sessions"].([]sessionListEntry)) == 0 {
							b.Fatal("lost page")
						}
						times = append(times, time.Since(start).Nanoseconds())
					}
					b.StopTimer()
					slices.Sort(times)
					b.ReportMetric(float64(times[len(times)/2]), "median-ns")
					b.ReportMetric(float64(times[(len(times)*95-1)/100]), "p95-ns")
				})
			}
		}
	}
}
