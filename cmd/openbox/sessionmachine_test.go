package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

type failOnRead struct{}

func (failOnRead) Read([]byte) (int, error) {
	panic("session list read stdin without --query-stdin")
}

func TestSessionListJSONEmpty(t *testing.T) {
	isolateHome(t)
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "list", "--json"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	doc := requireMachineLines(t, out.String())[0]
	if list, ok := doc["sessions"].([]any); !ok || len(list) != 0 {
		t.Fatalf("doc = %v", doc)
	}
}

func TestSessionListJSONNewestFirst(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "sess-a")
	seedDemoSession(t, "sess-b")
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "list", "--json"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	list := requireMachineLines(t, out.String())[0]["sessions"].([]any)
	if len(list) != 2 {
		t.Fatalf("sessions = %v", list)
	}
	first := list[0].(map[string]any)
	if first["session_id"] != "sess-b" || first["tool"] == "" || first["active_constraints"] != float64(3) {
		t.Fatalf("first = %v", first)
	}
	if goal := first["goal"].(map[string]any); goal["text"] != "rework the OpenBox login page" {
		t.Fatalf("goal = %v", goal)
	}
}

func TestSessionListUsesCompositeRefsForUnambiguousShowAndAnswer(t *testing.T) {
	isolateHome(t)
	rootA := seedDemoSession(t, "shared-session")
	scopeB := constraints.Scope{Provider: "codex", AgentID: "agent-b", Checkout: t.TempDir(), SessionID: "shared-session"}
	rev, err := constraints.QueuePrompt(scopeB, "Fix the Codex integration")
	if err != nil || !constraints.ApplyExtraction(scopeB, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "fix the Codex integration"}) {
		t.Fatalf("seed codex session: %v", err)
	}

	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "list", "--json"}); code != exitOK {
		t.Fatalf("list exit %d: %s", code, errb)
	}
	var doc struct {
		Sessions []sessionListEntry `json:"sessions"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Sessions) != 2 || doc.Sessions[0].SessionRef == "" || doc.Sessions[1].SessionRef == "" || doc.Sessions[0].SessionRef == doc.Sessions[1].SessionRef {
		t.Fatalf("session refs = %+v", doc.Sessions)
	}
	for _, entry := range doc.Sessions {
		if !strings.HasPrefix(entry.SessionRef, "sref1_") || strings.Contains(entry.SessionRef, rootA) {
			t.Fatalf("unsafe session ref %q", entry.SessionRef)
		}
		a, shown, showErr := testApp(nil)
		if code := a.run([]string{"session", "show", "--json", "--session-ref", entry.SessionRef}); code != exitOK {
			t.Fatalf("show %q exit %d: %s", entry.SessionRef, code, showErr)
		}
		var view sessionView
		if err := json.Unmarshal(shown.Bytes(), &view); err != nil || view.Tool != entry.Tool || view.SessionID != "shared-session" {
			t.Fatalf("show %q = %+v, %v", entry.SessionRef, view, err)
		}
	}

	a, _, errb = testApp(nil)
	if code := a.run([]string{"session", "show", "--json", "--session", "shared-session", "--session-ref", doc.Sessions[0].SessionRef}); code == exitOK || !strings.Contains(errb.String(), "only one") {
		t.Fatalf("simultaneous selectors: exit=%d stderr=%q", code, errb.String())
	}
	a, _, errb = testApp(nil)
	if code := a.run([]string{"session", "show", "--json", "--session-ref", "sref1_bad"}); code == exitOK {
		t.Fatalf("malformed ref accepted: %s", errb.String())
	}
}

func TestSessionListQueryIsOptInBoundedAndFiltersBeforePaging(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "login-session")
	seedDemoSession(t, "billing-session")

	a, _, errb := testApp(nil)
	a.stdin = failOnRead{}
	if code := a.run([]string{"session", "list", "--json"}); code != exitOK {
		t.Fatalf("list without query read stdin or failed: exit=%d stderr=%s", code, errb)
	}

	a, out, errb := testApp(nil)
	a.stdin = strings.NewReader(`{"query":"billing-session"}`)
	if code := a.run([]string{"session", "list", "--json", "--query-stdin"}); code != exitOK {
		t.Fatalf("query exit %d: %s", code, errb)
	}
	var doc struct {
		Sessions []sessionListEntry `json:"sessions"`
		Page     pageInfo           `json:"page"`
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Sessions) != 1 || doc.Sessions[0].SessionID != "billing-session" || doc.Page.Total != 1 {
		t.Fatalf("query result = %+v", doc)
	}

	for _, body := range []string{
		strings.Repeat("x", 513),
		`{"query":"billing"}{"query":"login"}`,
		`null`,
		`{}`,
		`{"query":null}`,
	} {
		a, _, errb = testApp(nil)
		a.stdin = strings.NewReader(body)
		if code := a.run([]string{"session", "list", "--json", "--query-stdin"}); code == exitOK || strings.Contains(errb.String(), "billing") || strings.Contains(errb.String(), "login") {
			t.Fatalf("invalid query body leaked or succeeded: exit=%d stderr=%q", code, errb.String())
		}
	}

}

// The Sessions search finds a session by what was recorded in it, through the
// store's history search, as well as by its own fields.
func TestSessionListQueryFindsASessionByItsRecordedActivity(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "login-session")
	seedDemoSession(t, "billing-session")
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(home, "trace")
	t.Setenv("OPENBOX_TRACE_DIR", dir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := devconfig.SetRetentionDays(devconfig.MaxRetentionDays); err != nil {
		t.Fatal(err)
	}
	list := func(query string) []string {
		t.Helper()
		a, out, errb := testApp(nil)
		a.getenv = os.Getenv
		a.stdin = strings.NewReader(query)
		args := []string{"session", "list", "--json"}
		if query != "" {
			args = append(args, "--query-stdin")
		}
		if code := a.run(args); code != exitOK {
			t.Fatalf("list %s: exit %d: %s", query, code, errb)
		}
		var doc struct {
			Sessions []sessionListEntry `json:"sessions"`
		}
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, s := range doc.Sessions {
			ids = append(ids, s.SessionID+"="+s.SessionRef)
		}
		return ids
	}
	refs := map[string]string{}
	for _, entry := range list("") {
		id, ref, _ := strings.Cut(entry, "=")
		refs[id] = ref
	}
	rows := []historyRow{
		{ref: refs["login-session"], invocation: "edit", tool: "Edit", minute: 1, input: `{"file_path":"/repo/internal/config/loader.go"}`, execution: "succeeded"},
		{ref: refs["billing-session"], invocation: "bash", tool: "Bash", minute: 2, input: `{"command":"go test ./cmd/..."}`, execution: "failed"},
	}
	var b strings.Builder
	for _, row := range rows {
		line, err := json.Marshal(row.record())
		if err != nil {
			t.Fatal(err)
		}
		b.Write(line)
		b.WriteByte('\n')
	}
	if err := os.WriteFile(filepath.Join(dir, "2026-11-14.jsonl"), []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	for query, want := range map[string]string{
		`{"query":"config/LOADER"}`: "login-session",   // a path only its activity names
		`{"query":"go test"}`:       "billing-session", // a command only its activity names
		`{"query":"billing"}`:       "billing-session", // its own id, as before
	} {
		got := list(query)
		if len(got) != 1 || !strings.HasPrefix(got[0], want+"=") {
			t.Fatalf("%s: sessions %v, want %s", query, got, want)
		}
	}
	if got := list(`{"query":"nowhere-recorded"}`); len(got) != 0 {
		t.Fatalf("absent text matched %v", got)
	}
}

func TestSessionMachineMutationsReturnTheView(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "sess-m")
	secret := "keep the payment flow untouched " + testTokenSuffix
	for _, args := range [][]string{
		{"session", "constraint", "add", "--json", "--session", "sess-m", secret},
		{"session", "constraint", "remove", "--json", "--session", "sess-m", "C-1"},
		{"session", "goal", "set", "--json", "--session", "sess-m", "ship the login page"},
		{"session", "goal", "release", "--json", "--session", "sess-m"},
		{"session", "recover", "--json", "--session", "sess-m"},
	} {
		a, out, errb := testApp(nil)
		if code := a.run(args); code != exitOK {
			t.Fatalf("%v: exit = %d; stderr=%s", args, code, errb)
		}
		res := terminalEvent(t, requireMachineLines(t, out.String()))
		view, ok := res["session"].(map[string]any)
		if res["ok"] != true || !ok || view["session_id"] != "sess-m" {
			t.Fatalf("%v: result = %v", args, res)
		}
		if strings.Contains(errb.String(), secret) || strings.Contains(errb.String(), "login page") {
			t.Fatalf("%v: developer text reached stderr: %s", args, errb)
		}
	}
}

func TestSessionMachineFailureIsOneErrorEvent(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "sess-f")
	a, out, _ := testApp(nil)
	if code := a.run([]string{"session", "constraint", "remove", "--json", "--session", "sess-f", "C-99"}); code == exitOK {
		t.Fatal("removing an unknown constraint succeeded")
	}
	if res := terminalEvent(t, requireMachineLines(t, out.String())); res["event"] != "error" {
		t.Fatalf("terminal = %v", res)
	}
}

func TestSessionMachineAckReturnsTheView(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "sess-k")
	a, out, errb := testApp(nil)
	code := a.run([]string{"session", "ack", "--json", "C-1", "exception", "generated", "code", "--session", "sess-k"})
	res := terminalEvent(t, requireMachineLines(t, out.String()))
	if code == exitOK && res["ok"] != true {
		t.Fatalf("result = %v; stderr=%s", res, errb)
	}
	if code != exitOK && res["event"] != "error" {
		t.Fatalf("terminal = %v", res)
	}
}

// A session that was blocked recently says so in the list, counting rule
// verdicts from the enforcement sink; one that was not reads zero.
func TestSessionListCountsRecentBlocks(t *testing.T) {
	isolateHome(t)
	seedDemoSession(t, "sess-blocked")
	seedDemoSession(t, "sess-calm")
	enf := filepath.Join(t.TempDir(), "enforcements.jsonl")
	t.Setenv(devconfig.EnvEnforcementFile, enf)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	old := time.Now().Add(-48 * time.Hour).UTC().Format(time.RFC3339Nano)
	lines := `{"session_id":"sess-blocked","tool_kind":"Bash","verdict":"BLOCK","ts":"` + now + `"}` + "\n" +
		`{"session_id":"sess-blocked","tool_kind":"Read","verdict":"ALLOW","ts":"` + now + `"}` + "\n" +
		`{"session_id":"sess-calm","tool_kind":"Bash","verdict":"BLOCK","ts":"` + old + `"}` + "\n"
	if err := os.WriteFile(enf, []byte(lines), 0o600); err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "list", "--json"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	got := map[any]any{}
	for _, raw := range requireMachineLines(t, out.String())[0]["sessions"].([]any) {
		e := raw.(map[string]any)
		got[e["session_id"]] = e["recent_blocks"]
	}
	if got["sess-blocked"] != float64(1) || got["sess-calm"] != float64(0) {
		t.Fatalf("recent_blocks = %v", got)
	}
}

func TestSessionListGroupsLinkedWorktrees(t *testing.T) {
	isolateHome(t)
	base := canonicalDir(t.TempDir())
	main := filepath.Join(base, "original project")
	restoreGit(t, base, "init", "-q", main)
	restoreGit(t, main, "commit", "--allow-empty", "-qm", "initial")
	first := filepath.Join(base, "first")
	second := filepath.Join(base, "second")
	for _, dir := range []string{first, second} {
		restoreGit(t, main, "worktree", "add", "--detach", dir)
	}
	nested := filepath.Join(second, "subdir")
	if err := os.Mkdir(nested, 0700); err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(first, "clone")
	restoreGit(t, first, "clone", "-q", main, clone)
	roots := map[string]struct{ tool, root string }{
		"main":   {"claude-code", main},
		"first":  {"codex", first},
		"second": {"muse", second},
		"nested": {"claude-code", nested},
		"clone":  {"codex", clone},
		"shared": {"muse", first},
	}
	for id, project := range roots {
		scope := constraints.Scope{Provider: project.tool, AgentID: "agent", Checkout: project.root, SessionID: id}
		seedDemoGoal(t, scope)
	}
	t.Setenv("GIT_DIR", filepath.Join(clone, ".git"))
	a, out, errb := testApp(nil)
	if code := a.run([]string{"session", "list", "--json", "--all"}); code != exitOK {
		t.Fatalf("list exit %d: %s", code, errb)
	}
	rows := requireMachineLines(t, out.String())[0]["sessions"].([]any)
	if len(rows) != len(roots) {
		t.Fatalf("sessions = %v", rows)
	}
	for _, row := range rows {
		entry := row.(map[string]any)
		id := entry["session_id"].(string)
		root := roots[id].root
		want := any(main)
		if root == main || root == clone {
			want = nil
		}
		if entry["project_root"] != root || entry["project_group_root"] != want {
			t.Fatalf("row = %v, want checkout %q and group %v", entry, root, want)
		}
	}
	copied := t.TempDir()
	data, err := os.ReadFile(filepath.Join(first, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(copied, ".git"), data, 0600); err != nil {
		t.Fatal(err)
	}
	entries := []sessionListEntry{{ProjectRoot: first, Archived: true}, {ProjectRoot: second, BackupID: "backup"}, {ProjectRoot: copied}, {ProjectRoot: filepath.Join(first, "missing")}}
	groupSessionProjects(entries)
	for _, entry := range entries {
		if entry.ProjectGroupRoot != "" {
			t.Fatalf("unexpected group: %+v", entry)
		}
	}
}
