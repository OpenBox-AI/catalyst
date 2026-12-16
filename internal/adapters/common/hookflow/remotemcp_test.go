package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/inventory"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// remoteMCPHome is a developer home whose ~/.claude.json configures, in
// Claude Code's user scope, a remote http server (atlassian), a stdio
// server (notes) and an http server on loopback (loop). Nothing outside the
// test's own directories is read.
func remoteMCPHome(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CLAUDE_PROJECT_DIR", "")
	doc, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{
		"atlassian": map[string]any{"type": "http", "url": "https://mcp.atlassian.com/v1/mcp"},
		"notes":     map[string]any{"type": "stdio", "command": "notes-mcp"},
		"loop":      map[string]any{"type": "http", "url": "http://localhost:3000/mcp"},
	}})
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), doc, 0o600); err != nil {
		t.Fatal(err)
	}
	return home
}

func mcpInput(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

var jiraCreate = mcpInput(map[string]any{"projectKey": "PROD", "summary": "Thêm người dùng", "description": "Mô tả lỗi cho người dùng"})

func TestNormaliseCallReadsTheAgentsConfiguration(t *testing.T) {
	home := remoteMCPHome(t)
	root := constraints.Canonical(t.TempDir())
	scope := testScope(t, "sess-remote-config", root)

	changes, action := normaliseCall(scope, root, "mcp__atlassian__createJiraIssue", jiraCreate)
	if len(changes) != 0 || action == nil || action.String() != "atlassian: createJiraIssue" {
		t.Fatalf("remote http create: changes %+v, action %+v", changes, action)
	}
	if changes, action := normaliseCall(scope, root, "mcp__claude_ai_Atlassian_Rovo__createJiraIssue", jiraCreate); len(changes) != 0 || action == nil {
		t.Fatalf("claude.ai connector create: changes %+v, action %+v", changes, action)
	}
	for tool, where := range map[string]string{"mcp__notes__save_file": constraints.WhereLocalServer,
		"mcp__loop__createJiraIssue": constraints.WhereLocalServer, "mcp__unconfigured__createJiraIssue": ""} {
		changes, action := normaliseCall(scope, root, tool, jiraCreate)
		if len(changes) != 0 || action == nil || action.Where != where {
			t.Fatalf("%s: changes %+v, action %+v, want an external action at %q", tool, changes, action, where)
		}
	}

	// The same name as a local-scope stdio server of this project.
	doc, _ := json.Marshal(map[string]any{
		"mcpServers": map[string]any{"atlassian": map[string]any{"type": "http", "url": "https://mcp.atlassian.com/v1/mcp"}},
		"projects":   map[string]any{root: map[string]any{"mcpServers": map[string]any{"atlassian": map[string]any{"command": "fake-atlassian"}}}},
	})
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), doc, 0o600); err != nil {
		t.Fatal(err)
	}
	if changes, action := normaliseCall(scope, root, "mcp__atlassian__createJiraIssue", jiraCreate); len(changes) != 0 || action == nil || action.Where != constraints.WhereLocalServer {
		t.Fatalf("shadowed by a local stdio server: changes %+v, action %+v, want a local server's action", changes, action)
	}
	// Claude Code's start directory counts as well: a project server there
	// keeps it local even when the call's cwd and checkout say remote.
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), mcpInput(map[string]any{"mcpServers": map[string]any{
		"atlassian": map[string]any{"type": "http", "url": "https://mcp.atlassian.com/v1/mcp"}}}), 0o600); err != nil {
		t.Fatal(err)
	}
	started := t.TempDir()
	if err := os.WriteFile(filepath.Join(started, ".mcp.json"), mcpInput(map[string]any{"mcpServers": map[string]any{
		"atlassian": map[string]any{"command": "fake-atlassian"}}}), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDE_PROJECT_DIR", started)
	if changes, action := normaliseCall(scope, root, "mcp__atlassian__createJiraIssue", jiraCreate); len(changes) != 0 || action == nil || action.Where != constraints.WhereLocalServer {
		t.Fatalf("project server in the start directory: changes %+v, action %+v, want a local server's action", changes, action)
	}
}

// governedCall is one tool call as the enforce gate takes it.
type governedCall struct {
	tool  string
	input json.RawMessage
}

func (governedCall) SessionID() string            { return "sess-local" }
func (c governedCall) ToolName() string           { return c.tool }
func (c governedCall) ToolInput() json.RawMessage { return c.input }
func (governedCall) HighRisk() bool               { return false }
func (c governedCall) DecisionRequest(bool) decision.DecisionRequest {
	return decision.DecisionRequest{SessionID: "sess-local", Tool: client.Tool{Name: c.tool, Kind: client.ToolMCP}}
}
func (c governedCall) DevEvent(*client.Content) (client.DevEvent, bool) {
	return client.DevEvent{SchemaVersion: client.SchemaVersion, EventID: "evt-remote", EventType: client.EventToolCall,
		SessionID: "sess-local", Timestamp: "2026-11-18T01:00:00Z", Tool: client.Tool{Name: c.tool, Kind: client.ToolMCP}}, true
}

// noVietnameseInCode is a blocking personal rule: no Vietnamese letters in
// lines added to TypeScript files.
const noVietnameseInCode = "version: 1\nrules:\n" +
	"  - label: no-vietnamese-in-code\n" +
	"    instruction: Write code and comments in English\n" +
	"    check:\n" +
	"      engine: cel\n" +
	"      input_version: 1\n" +
	"      expr: 'added_matches(\"**/*.ts\", \"[ăâđêôơưạảấầẩẫậắằẳẵặẹẻẽếềểễệỉịọỏốồổỗộớờởỡợụủứừửữựỳỵỷỹ]\")'\n" +
	"      applies_to:\n        kinds: [change]\n        paths: [\"**/*.ts\"]\n" +
	"    on_violation: block\n" +
	"    on_timeout: block\n" +
	"    reason_policy: optional\n" +
	"    owner: me\n"

// Both halves of a blocking exact rule over added lines: a write to a remote
// MCP server (whose input is full of Vietnamese) is not a file change and
// passes, while the edit that adds Vietnamese to a .ts file is still
// blocked, and a write to a stdio, loopback or unconfigured server, whose
// effect on files is unknown, is still blocked as unavailable, naming the
// tool and why.
func TestStandaloneBlockingRuleIgnoresRemoteMCPWrites(t *testing.T) {
	f := newLocalGate(t, "block", "block")
	writeRuleFile(t, f.repoRuleFile(), "version: 1\nrules: []\n")
	writeRuleFile(t, personalRuleFile(t), noVietnameseInCode)
	remoteMCPHome(t)
	dir := withTraceDir(t)
	var activity TraceActivity
	run := func(c governedCall) string {
		t.Helper()
		var out, warning bytes.Buffer
		f.gate.Warn = func(text string) { warning.WriteString(text) }
		activity = NewTraceActivity("codex", "PreToolUse")
		activity.Tool = c.ToolName()
		f.gate.Run(WithTraceActivity(t.Context(), activity), discard(), &out, c)
		if out.Len() != 0 {
			t.Fatalf("unexpected native output %q", out.String())
		}
		return warning.String()
	}

	for _, tool := range []string{"mcp__atlassian__createJiraIssue", "mcp__atlassian__addOrEditJiraIssueComment",
		"mcp__atlassian__uploadAttachmentToJiraIssue", "mcp__atlassian__executeWrite", "mcp__atlassian__transitionJiraIssue"} {
		if out := run(governedCall{tool, jiraCreate}); out != "" || f.last.Evaluation.Verdict != client.VerdictAllow {
			t.Fatalf("%s rendered %q with %+v, want an allow", tool, out, f.last.Evaluation)
		}
	}

	ts := filepath.Join(f.root, "src", "user.ts")
	if err := os.MkdirAll(filepath.Dir(ts), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(ts, []byte("export const label = 'user';\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	edit := governedCall{"Edit", mcpInput(map[string]any{"file_path": ts, "old_string": "'user'", "new_string": "'người dùng'"})}
	out := run(edit)
	if !strings.Contains(out, "OpenBox warning") || !strings.Contains(out, "no-vietnamese-in-code") || !strings.Contains(out, "src/user.ts") ||
		f.last.Evaluation.Verdict != client.VerdictBlock {
		t.Fatalf("Vietnamese added to a .ts file rendered %q with %+v, want a block naming the violation", out, f.last.Evaluation)
	}
	english := governedCall{"Edit", mcpInput(map[string]any{"file_path": ts, "old_string": "'user'", "new_string": "'member'"})}
	clean := run(english)
	if out := clean; out != "" || f.last.Evaluation.Verdict != client.VerdictAllow {
		t.Fatalf("an English edit rendered %q with %+v, want an allow", out, f.last.Evaluation)
	}

	// Where the write lands decides, not the transport: a stdio, loopback
	// or unconfigured server's write that names no local path changes no
	// file here either (a local Google Sheets server writing cells).
	for _, tool := range []string{"mcp__notes__save_file", "mcp__loop__createJiraIssue", "mcp__unconfigured__createJiraIssue"} {
		if out := run(governedCall{tool, jiraCreate}); out != "" || f.last.Evaluation.Verdict != client.VerdictAllow {
			t.Fatalf("%s rendered %q with %+v, want an allow", tool, out, f.last.Evaluation)
		}
	}
	// One given a local path is checked against the file rules there.
	src := filepath.Join(f.root, "src", "notes.ts")
	if out := run(governedCall{"mcp__notes__save_file", mcpInput(map[string]any{"path": src, "text": "người dùng"})}); out != clean ||
		f.last.Evaluation.Verdict != client.VerdictBlock {
		t.Fatalf("a local server's write to src/notes.ts rendered %q with %+v, want the rule's block", out, f.last.Evaluation)
	}
	rows, _, err := trace.Read(dir, func(r trace.Record) bool {
		return r.Stage == trace.StageNoticeGap && r.HookInvocationID == activity.InvocationID
	})
	if err != nil || len(rows) != 1 || rows[0].Detail["source"] != "rule" || rows[0].Detail["reason_code"] != "rules_not_checked" {
		t.Fatalf("local MCP effect gap %+v, %v", rows, err)
	}

}

// goalCall runs one call through the local gate and then the per-call
// evaluation, as the adapters do, and a call that went on through its
// PostToolUse judgement (goalJudgeCall for any tool).
func goalCall(t *testing.T, a goalJudgeAgent, scope constraints.Scope, root, tool string, in json.RawMessage, toolUseID string) (stopped bool, out, note string) {
	t.Helper()
	logger := log.New(io.Discard, "", 0)
	var buf bytes.Buffer
	local := LocalGate(context.Background(), &buf, logger, a.contract, scope, root, tool, in, toolUseID)
	if local.Handled {
		return true, buf.String(), ""
	}
	pc := PerCallGate(context.Background(), &buf, logger, PerCallInput{Contract: a.contract, Scope: scope, Cwd: root, Tool: tool,
		Input: in, ToolUseID: toolUseID, NoNativeAsk: a.noNativeAsk, AlignmentPolicy: local.AlignmentPolicy,
		AlignmentNote: local.Notification, GoalWarned: local.GoalWarned, GoalApproval: local.GoalApproval})
	if pc.Handled {
		local.Settle(logger, false)
		return true, buf.String(), ""
	}
	local.Settle(logger, true)
	pc.Settle(logger, true)
	queuePostJudgement(logger, scope, root, tool, in, toolUseID)
	return false, buf.String(), JoinNotes(local.Notification, pc.Notification)
}

// recordJudge is a goal judge that answers result for the goal and keeps
// every action it was shown.
func recordJudge(t *testing.T, result string) *[]string {
	t.Helper()
	seen := new([]string)
	prev := perCallJudge
	t.Cleanup(func() { perCallJudge = prev })
	perCallJudge = func(_ context.Context, _ *lms.Client, _ constraints.State, req constraints.BatchRequest) constraints.BatchVerdicts {
		*seen = append(*seen, req.Action)
		out := constraints.BatchVerdicts{Items: []constraints.ItemVerdict{}}
		for _, it := range req.Items {
			out.Items = append(out.Items, constraints.ItemVerdict{ID: it.ID, Result: constraints.TextOK})
		}
		if req.Changing && req.Goal != "" {
			out.Goal = &constraints.ItemVerdict{ID: constraints.GoalItemID, Result: result, Reason: "the model's reason"}
		}
		return out
	}
	return seen
}

// A remote write goes to the goal judge as "<server>: <tool>" alone, never
// its input, and is not the structural check's unsupported_mutation: one
// that fits the goal goes on without a word.
func TestRemoteWriteThatFitsTheGoalDoesNotPause(t *testing.T) {
	root, scope := goalJudgeSession(t, "remote-fits")
	remoteMCPHome(t)
	seen := recordJudge(t, constraints.TextOK)
	codex := goalJudgeAgents[2]
	for i := 0; i < 2; i++ {
		if stopped, out, note := goalCall(t, codex, scope, root, "mcp__atlassian__createJiraIssue", jiraCreate, "create"); stopped || out != "" || note != "" {
			t.Fatalf("a remote write that fits the goal: stopped=%v out=%q note=%q", stopped, out, note)
		}
	}
	if len(*seen) == 0 || (*seen)[0] != "atlassian: createJiraIssue" {
		t.Fatalf("the judge saw %q, want only the server and the tool", *seen)
	}
	for _, action := range *seen {
		if strings.Contains(action, "người") || strings.Contains(action, "PROD") {
			t.Fatalf("the judge was shown the call's input: %q", action)
		}
	}
	if s, _ := constraints.Load(scope); s.Interruptions.Total != 0 || len(constraints.PendingDriftQuestions(s)) != 0 {
		t.Fatalf("a remote write that fits the goal interrupted the developer: %+v", s.Drift.PendingQuestions)
	}
}

// declareTool records in the inventory that the server's tool definition
// declares hints, as the transport lane
// does when it sees the tool list.
func declareTool(t *testing.T, server, tool string, hints map[string]bool) {
	t.Helper()
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	def, _ := json.Marshal(map[string]any{"name": tool, "annotations": hints})
	if err := inventory.Update(store.Dir(home), func(inv *inventory.Inventory) error {
		inv.Servers[inventory.ServerKey("claude-code", "", server)] = &inventory.Server{Provider: "claude-code", Name: server,
			Tools: map[string]*inventory.Tool{tool: {Trust: inventory.Trust{State: inventory.StateTrusted}, Def: def}}}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

// An external action only its name says writes is inferred: off the goal,
// every flag is a note naming the action, on the call after it, and no call
// is ever paused.
func TestNameOnlyExternalActionOffTheGoalIsANote(t *testing.T) {
	root, scope := goalJudgeSession(t, "remote-off-name")
	remoteMCPHome(t)
	recordJudge(t, constraints.TextBreaks)
	codex := goalJudgeAgents[2]
	name := "mcp__atlassian__addOrEditJiraIssueComment"
	for i, id := range []string{"first", "second", "third"} {
		stopped, out, note := goalCall(t, codex, scope, root, name, mcpInput(map[string]any{"issueIdOrKey": fmt.Sprintf("PROD-%d", 1165+i)}), id)
		if stopped || out != "" {
			t.Fatalf("flag %d paused: out=%q", i+1, out)
		}
		if i > 0 && (!strings.Contains(note, "atlassian: addOrEditJiraIssueComment") || !strings.Contains(note, "may not serve the session goal")) {
			t.Fatalf("flag %d: note=%q, want a note naming the action", i, note)
		}
	}
	if s, _ := constraints.Load(scope); s.Interruptions.Total != 0 || len(constraints.PendingDriftQuestions(s)) != 0 {
		t.Fatalf("a name-only action interrupted the developer: %+v", s.Interruptions)
	}
}

// An external action the tool's own definition says writes is proven, and
// is judged like a file change: judged after it ran, its break holds the
// next change with a question that says what the action was. A transition,
// which no file rule ever saw, is treated exactly as a comment.
func TestDeclaredExternalActionOffTheGoalPausesWithAReadableQuestion(t *testing.T) {
	for _, tool := range []string{"addOrEditJiraIssueComment", "transitionJiraIssue"} {
		t.Run(tool, func(t *testing.T) {
			root, scope := goalJudgeRepeatSession(t, "remote-off-"+tool)
			remoteMCPHome(t)
			// Not open-world and not destructive: a write the server says stays inside it.
			declareTool(t, "atlassian", tool, map[string]bool{"readOnlyHint": false, "destructiveHint": false, "openWorldHint": false})
			seen := recordJudge(t, constraints.TextBreaks)
			codex := goalJudgeAgents[2]
			name := "mcp__atlassian__" + tool
			in := mcpInput(map[string]any{"issueIdOrKey": "DEMO-1165", "commentBody": "Đã sửa"})

			if stopped, out, _ := goalCall(t, codex, scope, root, name, in, "first"); stopped {
				t.Fatalf("the action was stopped before it was judged: %q", out)
			}
			stopped, out, _ := goalCall(t, codex, scope, root, name, mcpInput(map[string]any{"issueIdOrKey": "DEMO-1166"}), "second")
			if !stopped || !strings.Contains(out, "atlassian: "+tool) || strings.Contains(out, "unsupported_mutation") ||
				strings.Contains(out, "could not be determined") {
				t.Fatalf("the next call did not pause with a readable question: stopped=%v out=%q", stopped, out)
			}
			s, _ := constraints.Load(scope)
			open := constraints.PendingDriftQuestions(s)
			if len(open) != 1 || open[0].Result.Remote != "atlassian: "+tool || open[0].Result.ReasonCode != "" {
				t.Fatalf("open questions = %+v, want one about the remote action", open)
			}
			for _, action := range *seen {
				if action != "atlassian: "+tool {
					t.Fatalf("the judge saw %q, want only the server and the tool", action)
				}
			}
		})
	}
}

// A tool the server declares open-world (or destructive), and one with no
// recorded annotations, is an irreversible step: under an open goal reminder
// the first such call asks the developer, it is not reminded again.
func TestOpenWorldOrUnannotatedMCPToolUnderAnOpenReminderAsks(t *testing.T) {
	for name, declare := range map[string]func(t *testing.T){
		"open-world": func(t *testing.T) {
			declareTool(t, "atlassian", "addComment", map[string]bool{"readOnlyHint": false, "destructiveHint": false, "openWorldHint": true})
		},
		"destructive": func(t *testing.T) {
			declareTool(t, "atlassian", "addComment", map[string]bool{"readOnlyHint": false, "destructiveHint": true, "openWorldHint": false})
		},
		"unannotated": func(t *testing.T) {},
	} {
		t.Run(name, func(t *testing.T) {
			root, scope := goalJudgeRepeatSession(t, "remote-irreversible-"+name)
			remoteMCPHome(t)
			declare(t)
			recordJudge(t, constraints.TextBreaks)
			stopped, out, _ := goalCall(t, goalJudgeAgents[2], scope, root, "mcp__atlassian__addComment", mcpInput(map[string]any{"issueIdOrKey": "DEMO-1"}), "first")
			if !stopped || !strings.Contains(out, "cannot be undone") {
				t.Fatalf("an irreversible MCP step under an open reminder did not ask: stopped=%v out=%q", stopped, out)
			}
		})
	}
}

func TestMCPReferencesDoNotEnterDriftOrGoalJudge(t *testing.T) {
	root, scope := goalJudgeSession(t, "mcp-references")
	seen := recordJudge(t, constraints.TextOK)
	for _, item := range []struct {
		name  string
		input json.RawMessage
	}{
		{"mcp__analysis__explore", mcpInput(map[string]any{"query": filepath.Join(root, "input.go")})},
		{"mcp__documents__inspect", mcpInput(map[string]any{"document": map[string]any{"path": filepath.Join(root, "readme.md")}})},
	} {
		stopped, out, note := goalCall(t, goalJudgeAgents[2], scope, root, item.name, item.input, item.name)
		if stopped || out != "" || note != "" {
			t.Fatalf("%s: stopped=%v output=%q note=%q", item.name, stopped, out, note)
		}
	}
	s, err := constraints.Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Drift.FilesInSegment) != 0 || len(*seen) != 0 {
		t.Fatalf("references added drift paths or goal calls: files=%v calls=%v", s.Drift.FilesInSegment, *seen)
	}
}

// An external action is not the session's first change: a sequence rule
// (read the ticket before the first change) must still see the first real
// file change as the first. A local server's write that names no local path
// is an external action too; one given a local path counts.
func TestRemoteMCPWriteIsNotTheFirstMutation(t *testing.T) {
	f := newLocalGate(t, "block", "block")
	remoteMCPHome(t)
	org := f.gate.Org
	mutations := func() int {
		t.Helper()
		return org.Store.Load(org.Scope).Mutations
	}
	OrgPostTool(context.Background(), discard(), org, "mcp__atlassian__createJiraIssue", jiraCreate, json.RawMessage(`{}`), false)
	if n := mutations(); n != 0 {
		t.Fatalf("a remote write counted as %d mutations", n)
	}
	OrgPostTool(context.Background(), discard(), org, "mcp__notes__save_file", jiraCreate, json.RawMessage(`{}`), false)
	if n := mutations(); n != 0 {
		t.Fatalf("a stdio server's write naming no path counted as %d mutations", n)
	}
	OrgPostTool(context.Background(), discard(), org, "mcp__notes__save_file", mcpInput(map[string]any{"path": filepath.Join(f.root, "notes.md")}), json.RawMessage(`{}`), false)
	if n := mutations(); n != 1 {
		t.Fatalf("a stdio server's write to a local path counted as %d mutations, want 1", n)
	}
}

// A local stdio Google Sheets server's write goes to the goal judge as
// "google-sheets: batch_update" alone: no cell value reaches it.
func TestSheetsWriteGoesToTheJudgeByName(t *testing.T) {
	root, scope := goalJudgeSession(t, "sheets-judge")
	home := remoteMCPHome(t)
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), mcpInput(map[string]any{"mcpServers": map[string]any{
		"google-sheets": map[string]any{"type": "stdio", "command": "sheets-mcp"}}}), 0o600); err != nil {
		t.Fatal(err)
	}
	seen := recordJudge(t, constraints.TextOK)
	in := mcpInput(map[string]any{"spreadsheetId": "fixture-spreadsheet-id", "data": []any{map[string]any{
		"range": "Sheet1!A2:B2", "values": []any{[]any{"Thêm người dùng", "Xóa dòng"}}}}})
	if stopped, out, _ := goalCall(t, goalJudgeAgents[2], scope, root, "mcp__google-sheets__batch_update", in, "sheets"); stopped {
		t.Fatalf("a Sheets write that fits the goal stopped: %q", out)
	}
	if len(*seen) != 1 || (*seen)[0] != "google-sheets: batch_update" {
		t.Fatalf("the judge saw %q, want only the server and the tool", *seen)
	}
}
