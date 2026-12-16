package claudecode

import (
	"bytes"
	"encoding/json"
	"github.com/openbox-ai/openbox-shift-left/internal/conformance"
	"os"
	"path/filepath"
	"testing"
)

// TestSheetsWritesAreNotFileChanges is the user report behind phase 3 on
// the real RunHook: a Google Sheets MCP server running locally over stdio,
// and an enforced rule file rule that blocks, and blocks on timeout, any
// change under src/. Writing Vietnamese cell values and deleting a row
// (only numbers in its input) change no file on this machine, so the rule
// does not apply and neither call is denied. An Edit under src/ still is.
func TestSheetsWritesAreNotFileChanges(t *testing.T) {
	standaloneHookEnv(t)
	cwd := orgRuleCheckout(t, "block", "block")
	if err := os.WriteFile(filepath.Join(cwd, ".openbox", "constraints.yaml"), []byte("version: 1\nrules:\n"+
		"  - label: english-names\n"+
		"    instruction: Name things in English in src\n"+
		"    check:\n      kind: path_scope\n      deny: [\"src/**\"]\n"+
		"    on_violation: block\n    on_timeout: block\n    owner: me\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CLAUDE_PROJECT_DIR", "")
	doc, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"google-sheets": map[string]any{"type": "stdio", "command": "sheets-mcp"}}})
	if err := os.WriteFile(filepath.Join(home, ".claude.json"), doc, 0o600); err != nil {
		t.Fatal(err)
	}

	pre := func(sid, tool string, input any) string {
		payload, _ := json.Marshal(map[string]any{"hook_event_name": "PreToolUse", "session_id": sid, "cwd": cwd,
			"tool_name": tool, "tool_use_id": "toolu_" + sid, "tool_input": input})
		var stdout bytes.Buffer
		RunHook("PreToolUse", bytes.NewReader(payload), &stdout, nopLogger())
		return stdout.String()
	}
	update := map[string]any{"spreadsheetId": "fixture-spreadsheet-id", "data": []any{map[string]any{
		"range": "Sheet1!A2:C2", "values": []any{[]any{"Thêm người dùng", "Đã xong", "Xóa dòng"}}}}}
	if out := pre("sheets-update", "mcp__google-sheets__batch_update", update); !conformance.ContextOnlyToolAllow(out) {
		t.Fatalf("a Sheets batch_update was denied: %q", out)
	}
	rowDelete := map[string]any{"spreadsheetId": "fixture-spreadsheet-id", "sheetId": 0, "startIndex": 4, "endIndex": 5}
	if out := pre("sheets-delete", "mcp__google-sheets__delete_rows", rowDelete); !conformance.ContextOnlyToolAllow(out) {
		t.Fatalf("a Sheets row delete was denied: %q", out)
	}
	edit := map[string]string{"file_path": filepath.Join(cwd, "src", "user.ts"), "old_string": "a", "new_string": "b"}
	if out := pre("src-edit", "Edit", edit); !conformance.ToolDenialRequiresRevision(out, "english-names") {
		t.Fatalf("scoped Edit did not match the repository rule: %s", out)
	}
}
