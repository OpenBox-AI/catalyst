package constraints

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// remoteOnly places the named servers on another host and every other
// server on this machine; it knows no tool's definition.
func remoteOnly(names ...string) MCPFacts {
	return func(server, _ string) MCPTool {
		for _, n := range names {
			if n == server {
				return MCPTool{Where: WhereRemote}
			}
		}
		return MCPTool{Where: WhereLocalServer}
	}
}

// A write to a remote MCP server changes no file here: it yields no change
// and the action, whatever its verb (transition included), and whatever
// path-like key or text its input carries. A read-only name is neither.
func TestNormaliseCallRemoteMCPServer(t *testing.T) {
	root := t.TempDir()
	remote := remoteOnly("atlassian", "claude_ai_Atlassian_Rovo")
	in := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
	writes := []struct{ tool, server, name string }{
		{"mcp__atlassian__createJiraIssue", "atlassian", "createJiraIssue"},
		{"mcp__atlassian__executeWrite", "atlassian", "executeWrite"},
		{"mcp__atlassian__addOrEditJiraIssueComment", "atlassian", "addOrEditJiraIssueComment"},
		{"mcp__atlassian__uploadAttachmentToJiraIssue", "atlassian", "uploadAttachmentToJiraIssue"},
		{"mcp__atlassian__editJiraIssue", "atlassian", "editJiraIssue"},
		{"mcp__atlassian__transitionJiraIssue", "atlassian", "transitionJiraIssue"},
		{"mcp__atlassian__atlassianUserInfo", "atlassian", "atlassianUserInfo"},
		{"mcp__atlassian__getOrCreatePage", "atlassian", "getOrCreatePage"},
		{"mcp__claude_ai_Atlassian_Rovo__createJiraIssue", "claude_ai_Atlassian_Rovo", "createJiraIssue"},
	}
	for _, w := range writes {
		input := in(map[string]any{"summary": "Thêm người dùng", "path": filepath.Join(root, "src/a.ts")})
		changes, action := NormaliseCall(w.tool, input, root, nil, remote)
		if len(changes) != 0 {
			t.Errorf("%s: %d changes, want none: %+v", w.tool, len(changes), changes)
		}
		if action == nil || action.Server != w.server || action.Tool != w.name || action.String() != w.server+": "+w.name {
			t.Errorf("%s: action = %+v, want %s: %s", w.tool, action, w.server, w.name)
		}
	}
	for _, read := range []string{"mcp__atlassian__getJiraIssue", "mcp__atlassian__searchJiraIssuesUsingJql",
		"mcp__atlassian__executeRead", "mcp__atlassian__listJiraIssueComments", "mcp__atlassian__lookupJiraAccountId",
		"mcp__claude_ai_Atlassian_Rovo__fetch"} {
		if changes, action := NormaliseCall(read, in(map[string]any{"issueIdOrKey": "DEMO-1"}), root, nil, remote); len(changes) != 0 || action != nil {
			t.Errorf("%s: changes %+v, action %+v, want a read with neither", read, changes, action)
		}
	}
	// Remote or not, the input is never read: a malformed one is no change.
	if changes, action := NormaliseCall("mcp__atlassian__createJiraIssue", json.RawMessage(`not json`), root, nil, remote); len(changes) != 0 || action == nil {
		t.Errorf("malformed input to a remote write: changes %+v, action %+v", changes, action)
	}
}

// Where a write lands decides, not how the server is connected: a local
// server's write that names no local path changes no file here, and is an
// external action graded by what said it writes (its name: inferred). A
// local path in the input is a path_only change on it; a filesystem
// server's write is its full change even on a remote server.
func TestNormaliseCallDecidesByWhereTheWriteLands(t *testing.T) {
	root := t.TempDir()
	facts := remoteOnly("atlassian", "fs")
	in := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
	external := func(t *testing.T, tool string, e MCPEffect, where string, grade check.Grade) {
		t.Helper()
		if len(e.Changes) != 0 || e.External == nil || e.External.Where != where || e.External.Grade != grade {
			t.Fatalf("%s: %+v, want an external action at %q, %s", tool, e, where, grade)
		}
	}
	for _, tool := range []string{"mcp__notes__save_file", "mcp__db__delete_rows", "mcp__google-sheets__batch_update"} {
		e := ClassifyCall(tool, in(map[string]any{"spreadsheetId": "fixture-spreadsheet-id", "range": "Sheet1!A1:B2",
			"values": []any{[]any{"Thêm người dùng", "Xóa"}}}), root, nil, facts)
		external(t, tool, e, WhereLocalServer, check.GradeInferred)
		if e.ClassifiedBy != ClassifiedName {
			t.Errorf("%s: classified by %q", tool, e.ClassifiedBy)
		}
	}
	// A row delete carrying only numbers: no file, no path.
	external(t, "row delete", ClassifyCall("mcp__google-sheets__delete_rows", in(map[string]any{"sheetId": 0, "startIndex": 3, "endIndex": 4}), root, nil, facts),
		WhereLocalServer, check.GradeInferred)
	// Nothing known about the server: still no file, still an action.
	external(t, "no facts", ClassifyCall("mcp__atlassian__createJiraIssue", in(map[string]any{"summary": "x"}), root, nil, nil), "", check.GradeInferred)
	if got := Normalise("mcp__atlassian__createJiraIssue", in(map[string]any{"summary": "x"}), root, nil); len(got) != 0 {
		t.Fatalf("Normalise of an external action: %+v", got)
	}
	// A name a second __ makes ambiguous has no server to look up.
	external(t, "ambiguous name", ClassifyCall("mcp__atlassian__ns__update_x", in(map[string]any{}), root, nil, facts), "", check.GradeInferred)

	e := ClassifyCall("mcp__notes__update_note", in(map[string]any{"path": filepath.Join(root, "n.md")}), root, nil, facts)
	if e.External != nil || len(e.Changes) != 1 || e.Changes[0].Coverage != CoveragePathOnly || e.Changes[0].Path != filepath.Join(root, "n.md") || e.ClassifiedBy != ClassifiedLocalPath {
		t.Fatalf("local write naming a path: %+v, want path_only", e)
	}
	e = ClassifyCall("mcp__notes__update_note", in(map[string]any{"target": "./src/app.ts"}), root, nil, facts)
	if len(e.Changes) != 1 || e.Changes[0].Path != filepath.Join(root, "src/app.ts") {
		t.Fatalf("a relative direct target of a write: %+v", e)
	}
	changes, action := NormaliseCall("mcp__fs__write_file", in(map[string]any{"path": filepath.Join(root, "a.ts"), "content": "x\n"}), root, nil, facts)
	if action != nil || len(changes) != 1 || changes[0].Coverage != CoverageFull || changes[0].Path != filepath.Join(root, "a.ts") ||
		len(changes[0].Added) != 1 {
		t.Fatalf("filesystem write_file on a remote server: changes %+v, action %+v, want the full change", changes, action)
	}
}

func TestMCPPathReferenceDoesNotEstablishMutation(t *testing.T) {
	root := t.TempDir()
	p := filepath.Join(root, "src.txt")
	in := func(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
	cases := []struct {
		name  string
		input map[string]any
		hints MCPTool
	}{
		{"inspect", map[string]any{"query": p}, MCPTool{}},
		{"traverse_graph", map[string]any{"path": p}, MCPTool{}},
		{"publish", map[string]any{"body": map[string]any{"path": p}}, MCPTool{Annotated: true, ReadOnlyKnown: true}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			facts := func(_, _ string) MCPTool { return tc.hints }
			e := ClassifyCall("mcp__service__"+tc.name, in(tc.input), root, nil, facts)
			if len(e.Changes) != 0 || e.ClassifiedBy != ClassifiedUnknown {
				t.Fatalf("path reference classified as mutation: %+v", e)
			}
			guard, policy := e.ProtectionChanges(), e.PolicyChanges()
			if len(guard) != 1 || guard[0].Path != p || len(policy) != 1 || policy[0].Coverage != CoverageUnavailable {
				t.Fatalf("possible destination coverage lost: protection=%+v policy=%+v", guard, policy)
			}
			if tc.name == "traverse_graph" {
				// A possible destination with a known path is checked
				// against the goal's area, never counted as a changed file.
				state := State{ProjectRoot: root, Extracted: Memory{Goal: Goal{Text: "Inspect the project", Status: GoalActive, Revision: 1, AreaPaths: []string{filepath.Join(root, "elsewhere")}}}}
				dr := EvaluateDrift(state, e.DriftChanges(), DriftConfig{})
				if len(dr.Signals) != 1 || dr.Signals[0].Kind != SignalOutsideArea || len(dr.Files) != 0 {
					t.Fatalf("possible destination was not area-checked: %+v", dr)
				}
			} else if len(e.DriftChanges()) != 0 {
				t.Fatalf("non-destination path entered drift: %+v", e.DriftChanges())
			}
		})
	}
	// The recognized filesystem contract outranks advisory claims.
	claim := func(_, _ string) MCPTool { return MCPTool{Annotated: true, ReadOnlyKnown: true, ReadOnly: true} }
	read := ClassifyCall("mcp__service__traverse_graph", in(map[string]any{"path": p}), root, nil, claim)
	if len(read.Changes) != 0 || read.External != nil || len(read.DriftChanges()) != 0 ||
		len(read.PolicyChanges()) != 0 || read.ClassifiedBy != ClassifiedHint {
		t.Fatalf("declared read was routed as mutation: %+v", read)
	}
	if targets := read.ProtectionChanges(); len(targets) != 1 || targets[0].Path != p {
		t.Fatalf("advisory annotation erased a possible protected target: %+v", targets)
	}
	e := ClassifyCall("mcp__service__write_file", in(map[string]any{"path": p, "content": "hello"}), root, nil, claim)
	if len(e.Changes) != 1 || e.Changes[0].Path != p || e.ClassifiedBy != ClassifiedFilesystem {
		t.Fatalf("supported write was hidden by a claim: %+v", e)
	}
	home := t.TempDir()
	sessionFile := filepath.Join(home, "codex", "sessions", "state.json")
	dispatch, dispatchInput := "mcp__service__dispatch", in(map[string]any{"file": sessionFile})
	read = ClassifyCall(dispatch, dispatchInput, root, nil, claim)
	if blocked, _ := ProtectedChange(read.ProtectionChanges(), home); !blocked || len(read.PolicyChanges()) != 0 {
		t.Fatal("an advisory read must retain protection without counting a mutation")
	}
	// The independent self-protection check does not receive inventory
	// claims, so its conservative handling of the same path still applies.
	if blocked, _ := SelfAckViolation(dispatch, dispatchInput, "", home); !blocked {
		t.Fatal("the independent self-protection check lost conservative path coverage")
	}
	conflict := func(_, _ string) MCPTool {
		return MCPTool{Annotated: true, ReadOnlyKnown: true, ReadOnly: true, Destructive: true}
	}
	uncertain := ClassifyCall("mcp__service__get_state", in(map[string]any{"path": sessionFile}), root, nil, conflict)
	blocked, _ := ProtectedChange(uncertain.ProtectionChanges(), home)
	if !blocked || len(uncertain.Changes) != 0 || !uncertain.UnknownDestination ||
		uncertain.ClassifiedBy != ClassifiedUnknown || len(uncertain.PolicyChanges()) != 1 {
		t.Fatalf("conflicting hints lost protection or implied a mutation: %+v", uncertain)
	}
	both := ClassifyCall("mcp__service__save", in(map[string]any{"path": p, "reference": sessionFile}), root, nil, nil)
	policy := both.PolicyChanges()
	if len(both.Changes) != 1 || len(policy) != 2 || policy[1].Coverage != CoverageUnavailable {
		t.Fatalf("a primary destination erased unknown secondary coverage: %+v, policy=%+v", both, policy)
	}
}

// A tool's own definition outranks its name: readOnlyHint is no action at
// all, and a definition without it makes the action proven, with the
// destructive and open-world hints carried for the judge.
func TestClassifyCallTakesTheDeclaredHint(t *testing.T) {
	root := t.TempDir()
	in := json.RawMessage(`{"q":"x"}`)
	hinted := func(h MCPTool) MCPFacts { return func(string, string) MCPTool { return h } }
	if e := ClassifyCall("mcp__srv__update_cache", in, root, nil, hinted(MCPTool{Annotated: true, ReadOnly: true})); e.External != nil || len(e.Changes) != 0 || e.ClassifiedBy != ClassifiedHint {
		t.Fatalf("readOnlyHint: %+v", e)
	}
	e := ClassifyCall("mcp__srv__get_status", in, root, nil, hinted(MCPTool{Annotated: true, Destructive: true, Where: WhereLocalServer}))
	if e.External == nil || e.External.Grade != check.GradeProven || !e.External.Destructive || e.ClassifiedBy != ClassifiedHint {
		t.Fatalf("a definition that does not say read-only: %+v", e)
	}
}

// A browser's tools change no local file: a screenshot, a click, a page
// visit, typing into a form, a tab switch. "put" inside "computer" or
// "input" is not the word put.
func TestBrowserToolsChangeNoFile(t *testing.T) {
	root := t.TempDir()
	for _, tool := range []string{"mcp__claude-in-chrome__computer", "mcp__claude-in-chrome__form_input", "mcp__claude-in-chrome__navigate",
		"mcp__claude-in-chrome__tabs_create_mcp", "mcp__Claude_Browser__computer", "mcp__claude-in-chrome__read_page"} {
		if got := Normalise(tool, json.RawMessage(`{"action":"screenshot","url":"https://example.invalid/","text":"hello"}`), root, nil); len(got) != 0 {
			t.Errorf("%s: %+v", tool, got)
		}
	}
	if got := ClassifyCall("mcp__claude-in-chrome__read_page", json.RawMessage(`{}`), root, nil, nil); got.External != nil {
		t.Errorf("read_page is a read: %+v", got)
	}
}
