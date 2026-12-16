package orgconstraints

import (
	"encoding/json"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// An MCP write that names no local path normalises to no file change, on a
// remote server and on a local one alike (a stdio Google Sheets server
// writing cells), and every file rule is then not applicable to it: a path
// scope, and a CEL rule over added lines, whose scope it never touches.
func TestFileRulesDoNotApplyToAnExternalAction(t *testing.T) {
	root := t.TempDir()
	input, _ := json.Marshal(map[string]any{"projectKey": "PROD", "summary": "Thêm người dùng"})
	remote := func(server, _ string) constraints.MCPTool {
		if server == "atlassian" {
			return constraints.MCPTool{Where: constraints.WhereRemote}
		}
		return constraints.MCPTool{Where: constraints.WhereLocalServer}
	}
	pathScope := celPack(t, map[string]any{"engine": "cel", "input_version": 1, "expr": `changed("forbidden/**")`,
		"applies_to": map[string]any{"kinds": []any{"change"}, "paths": []any{"**"}}})
	pathScope.Pack.Rules = append(pathScope.Pack.Rules, Rule{RuleUID: "p", RuleRevisionUID: "pv",
		Trigger: json.RawMessage(`{"paths":["**"]}`), Check: json.RawMessage(`{"kind":"path_scope","deny":["forbidden/**"],"allow":[]}`)})
	added := celPack(t, map[string]any{"engine": "cel", "input_version": 1, "expr": `added_matches("**/*.ts", "[ăâđêôơư]")`,
		"applies_to": map[string]any{"kinds": []any{"change"}, "paths": []any{"**/*.ts"}}})

	for name, pack := range map[string]*Cached{"path scope": pathScope, "added lines": added} {
		changes, action := constraints.NormaliseCall("mcp__atlassian__createJiraIssue", input, root, nil, remote)
		if action == nil {
			t.Fatalf("%s: the remote write was not a remote action", name)
		}
		f := Evaluate(Input{Pack: pack, RepoRoot: root, Tool: "mcp__atlassian__createJiraIssue", ToolInput: input, Changes: changes})
		for _, r := range f.Results {
			if r.Result != ResultNotApplicable {
				t.Errorf("%s: rule %s on a remote action = %+v, want not_applicable", name, r.RuleUID, r)
			}
		}
		local, localAction := constraints.NormaliseCall("mcp__google-sheets__batch_update", input, root, nil, remote)
		if localAction == nil || localAction.Where != constraints.WhereLocalServer {
			t.Fatalf("%s: a local server's write = %+v, want an external action", name, localAction)
		}
		f = Evaluate(Input{Pack: pack, RepoRoot: root, Tool: "mcp__google-sheets__batch_update", ToolInput: input, Changes: local})
		for _, r := range f.Results {
			if r.Result != ResultNotApplicable {
				t.Errorf("%s: rule %s on a local server's write = %+v, want not_applicable", name, r.RuleUID, r)
			}
		}
	}
}
