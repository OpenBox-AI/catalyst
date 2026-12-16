package claudecode

import (
	"bytes"
	_ "embed"
	"encoding/json"
	"reflect"
	"slices"
	"sort"
	"testing"
)

// fileWriteResponsesJSON is embedded: this package's TestMain moves the
// working directory, so a relative testdata read would fail.
//
//go:embed testdata/posttooluse-file-write-responses.json
var fileWriteResponsesJSON []byte

// fileWriteResponses decodes the captured Edit and Write response shapes.
func fileWriteResponses(t *testing.T) map[string]any {
	t.Helper()
	raw := fileWriteResponsesJSON
	var doc map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if err := dec.Decode(&doc); err != nil {
		t.Fatal(err)
	}
	return doc
}

func sortedKeys(v any) []string {
	obj, _ := v.(map[string]any)
	keys := make([]string, 0, len(obj))
	for k := range obj {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// Claude Code's declaration, pinned against the real Edit and Write response
// shapes: the model never reads originalFile or structuredPatch, an edit
// marked contentNotInModelContext reaches it as the confirmation only, and
// every other field stays visible.
func TestResponseVisibilityMatchesTheCapturedShapes(t *testing.T) {
	doc := fileWriteResponses(t)
	vis := ResponseVisibility{}
	for _, c := range []struct {
		tool, shape string
		want        []string // visible keys; nil for none
	}{
		{"Edit", "edit", []string{"filePath", "newString", "oldString", "replaceAll", "userModified"}},
		{"MultiEdit", "edit", []string{"filePath", "newString", "oldString", "replaceAll", "userModified"}},
		{"Write", "write", []string{"content", "filePath", "type", "userModified"}},
		{"Edit", "edit_not_in_model_context", nil},
	} {
		resp, ok := doc[c.shape]
		if !ok {
			t.Fatalf("fixture has no %q shape", c.shape)
		}
		before, _ := json.Marshal(resp)
		got := vis.ModelVisible(c.tool, resp)
		if c.want == nil {
			if got != nil {
				t.Errorf("%s %s: visible %v, want nothing", c.tool, c.shape, got)
			}
		} else if keys := sortedKeys(got); !slices.Equal(keys, c.want) {
			t.Errorf("%s %s: visible keys %q, want %q", c.tool, c.shape, keys, c.want)
		}
		if after, _ := json.Marshal(resp); !bytes.Equal(before, after) {
			t.Errorf("%s %s: the declaration modified the response", c.tool, c.shape)
		}
	}
}

// Any tool or shape the declaration does not name is read in full: a Read,
// an MCP result that names the same fields, an unknown built-in, and a
// response that is not an object.
func TestResponseVisibilityLeavesUnknownShapesVisible(t *testing.T) {
	doc := fileWriteResponses(t)
	vis := ResponseVisibility{}
	for _, tool := range []string{"Read", "Bash", "WebFetch", "NotebookEdit", "mcp__files__edit", ""} {
		for _, shape := range []string{"edit", "edit_not_in_model_context", "write"} {
			if got := vis.ModelVisible(tool, doc[shape]); !reflect.DeepEqual(got, doc[shape]) {
				t.Errorf("%q %s: visible %v, want the whole response", tool, shape, got)
			}
		}
	}
	for _, resp := range []any{"File updated", []any{"a"}, nil} {
		if got := vis.ModelVisible("Edit", resp); !reflect.DeepEqual(got, resp) {
			t.Errorf("Edit %v: visible %v, want it unchanged", resp, got)
		}
	}
}
