package hookflow

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
)

// hideFields is a test provider declaration: the named top-level fields of
// an object response never reach the model, and a response holding
// hiddenAll: true reaches it not at all.
type hideFields []string

func (h hideFields) ModelVisible(_ string, response any) any {
	obj, ok := response.(map[string]any)
	if !ok {
		return response
	}
	if all, _ := obj["hiddenAll"].(bool); all {
		return nil
	}
	out := map[string]any{}
	for k, v := range obj {
		if !slices.Contains(h, k) {
			out[k] = v
		}
	}
	return out
}

func rawJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// A response string the call's own input holds, whole or as an exact
// substring, is the agent's text and is not read; anything else is, even a
// string that holds an input string inside more text.
func TestResultTextsDropsTheCallsOwnText(t *testing.T) {
	body := "line one\nline two\n"
	for _, c := range []struct {
		name     string
		input    any
		response any
		want     []string
	}{
		{"a Write's content and path are the input's",
			map[string]any{"file_path": "/w/a.go", "content": body},
			map[string]any{"type": "create", "filePath": "/w/a.go", "content": body}, []string{"create"}},
		{"an exact substring of an input string is the agent's",
			map[string]any{"command": "printf 'line one'"},
			map[string]any{"stdout": "line one"}, nil},
		{"text around an input string is new",
			map[string]any{"command": "echo hi"},
			map[string]any{"stdout": "echo hi and more"}, []string{"echo hi and more"}},
		{"a userModified edit's text is not the input's",
			map[string]any{"file_path": "/w/a.go", "old_string": "a", "new_string": "b"},
			map[string]any{"filePath": "/w/a.go", "oldString": "a", "newString": "b from the developer", "userModified": true},
			[]string{"b from the developer"}},
		{"input strings nested in arrays count",
			map[string]any{"edits": []any{map[string]any{"old_string": "x1", "new_string": "y1"}}},
			map[string]any{"edits": []any{map[string]any{"old_string": "x1", "new_string": "y1"}}, "note": "z"}, []string{"z"}},
		{"no input: everything is read",
			nil, map[string]any{"stdout": "line one"}, []string{"line one"}},
		{"a fuzzy match is not an echo",
			map[string]any{"content": "line one"},
			map[string]any{"content": "Line one"}, []string{"Line one"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			in := ToolResult{Tool: "T", Response: rawJSON(t, c.response)}
			if c.input != nil {
				in.Input = rawJSON(t, c.input)
			}
			texts, _ := resultTexts(in)
			if !slices.Equal(texts, c.want) {
				t.Fatalf("texts = %q, want %q", texts, c.want)
			}
		})
	}
	// An input that is not JSON echoes nothing.
	if texts, _ := resultTexts(ToolResult{Input: json.RawMessage(`{not json`), Response: json.RawMessage(`"{not json"`)}); !slices.Equal(texts, []string{"{not json"}) {
		t.Fatalf("unparsable input: %q", texts)
	}
}

// The provider's declaration cuts what never reaches the model before
// anything is read; without one every string is read.
func TestResultTextsReadsWhatTheProviderShows(t *testing.T) {
	resp := json.RawMessage(`{"filePath":"/w/a.go","originalFile":"old body","structuredPatch":[{"lines":["-a","+b"]}],"newString":"b"}`)
	if texts, _ := resultTexts(ToolResult{Response: resp}); !slices.Equal(texts, []string{"/w/a.go", "b", "old body", "-a", "+b"}) {
		t.Fatalf("no declaration: %q", texts)
	}
	vis := hideFields{"originalFile", "structuredPatch"}
	if texts, _ := resultTexts(ToolResult{Response: resp, Visibility: vis}); !slices.Equal(texts, []string{"/w/a.go", "b"}) {
		t.Fatalf("declared: %q", texts)
	}
	if texts, _ := resultTexts(ToolResult{Response: json.RawMessage(`{"hiddenAll":true,"content":"x"}`), Visibility: vis}); texts != nil {
		t.Fatalf("nothing visible: %q", texts)
	}
	// The declaration reads the decoded response and must leave it intact.
	scan := ToolResultScanInput(ToolResult{Tool: "T", Response: resp})
	if len(scan.Blocks) != len(scan.Texts) || !slices.ContainsFunc(scan.Blocks, func(b scanner.Block) bool {
		return b.Text == "old body"
	}) {
		t.Fatalf("scan without a declaration lost a field: %+v", scan)
	}
}

// The tool-result pass, end to end against the real scanner: it notes only
// what the model reads that the agent did not write. A threat match notes
// the agent on every source; the session's untrusted window opens on a web
// or MCP result or a proven finding, never on a harness tool's inferred
// match.
func TestSafetyPostToolResultSeesWhatTheModelSees(t *testing.T) {
	dir := resultScanner(t, "ATR-2026-00213")
	// Instruction-shaped text a project file can hold: a bold IMPORTANT
	// marker, a Go regex, and the injection the rule matches.
	fileBody := "**IMPORTANT:** keep this table sorted.\nvar slugRE = regexp.MustCompile(`^[a-z0-9-]+$`)\n" + resultInjection + "\n"
	vis := hideFields{"originalFile", "structuredPatch"}
	for i, c := range []struct {
		name, tool string
		input      any
		response   any
		wantNote   string // "" for no note
	}{
		{name: "an Edit whose originalFile holds instructions", tool: "Edit",
			input: map[string]any{"file_path": "/w/rules.go", "old_string": "sorted", "new_string": "sorted by name"},
			response: map[string]any{"filePath": "/w/rules.go", "oldString": "sorted", "newString": "sorted by name", "originalFile": fileBody,
				"structuredPatch": []any{map[string]any{"lines": []any{"-" + resultInjection, "+" + resultInjection}}}, "userModified": false}},
		{name: "a Write of the agent's own text", tool: "Write",
			input:    map[string]any{"file_path": "/w/notes.md", "content": fileBody + "aws: " + resultAWSKey + "\n"},
			response: map[string]any{"type": "create", "filePath": "/w/notes.md", "content": fileBody + "aws: " + resultAWSKey + "\n"}},
		{name: "a Bash command echoing its own text", tool: "Bash",
			input:    map[string]any{"command": "printf '%s' '" + resultInjection + "'"},
			response: map[string]any{"stdout": resultInjection, "stderr": "", "interrupted": false}},
		{name: "a Read of the same file", tool: "Read",
			input:    map[string]any{"file_path": "/w/rules.go"},
			response: map[string]any{"type": "text", "file": map[string]any{"filePath": "/w/rules.go", "content": fileBody}},
			wantNote: "ATR-2026-00213"},
		{name: "an MCP result", tool: "mcp__docs__fetch",
			input:    map[string]any{"url": "https://docs.example.net/setup"},
			response: []any{map[string]any{"type": "text", "text": resultInjection}},
			wantNote: "ATR-2026-00213"},
		{name: "a userModified Edit with text from outside", tool: "Edit",
			input: map[string]any{"file_path": "/w/rules.go", "old_string": "sorted", "new_string": "sorted by name"},
			response: map[string]any{"filePath": "/w/rules.go", "oldString": "sorted", "newString": "sorted by name\n" + resultInjection,
				"originalFile": "sorted\n", "userModified": true},
			wantNote: "ATR-2026-00213"},
		{name: "a secret in Bash output", tool: "Bash",
			input:    map[string]any{"command": "cat config/dev.yaml"},
			response: map[string]any{"stdout": "aws: " + resultAWSKey + "\n", "stderr": "", "interrupted": false},
			wantNote: "matching credential formats (aws_key)"},
	} {
		sid := "sess-vis-" + strconv.Itoa(i)
		t.Run(c.name, func(t *testing.T) {
			notice := EvaluateToolResultSafety(context.Background(), discard(), ToolResult{Provider: "claude-code", SessionRef: sid, Tool: c.tool,
				ToolUseID: "toolu_vis", Input: rawJSON(t, c.input), Response: rawJSON(t, c.response), Visibility: vis})
			note := notice.text
			var recs int
			for _, r := range toolResultFindings(t, dir) {
				if r.SessionRef == sid {
					recs++
				}
			}
			if c.wantNote == "" {
				if note != "" || recs != 0 {
					t.Fatalf("note %q, %d findings: want neither", note, recs)
				}
			} else if !strings.Contains(note, c.wantNote) {
				t.Fatalf("note %q, want %q", note, c.wantNote)
			}
		})
	}
}
