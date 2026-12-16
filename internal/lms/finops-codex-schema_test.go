package lms

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

// The provider accepts a subset of JSON Schema. Local output validation must
// retain the full contract even when the request omits local-only constraints.
func TestFinopsCodexOutputSchema(t *testing.T) {
	fixtureCLI(t, Codex, "exit 0")
	b, err := Prepare(OpFinops, finopsPayload())
	if err != nil {
		t.Fatal(err)
	}
	original := bytes.Clone(b.Schema)
	cmd, err := cliCommand(t.Context(), BuiltinPair(Codex), b, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var wire []byte
	for i, arg := range cmd.Args {
		if arg == "--output-schema" && i+1 < len(cmd.Args) {
			wire, err = os.ReadFile(cmd.Args[i+1])
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	if len(wire) == 0 {
		t.Fatal("no output schema sent to Codex")
	}
	var schema map[string]any
	if err := json.Unmarshal(wire, &schema); err != nil {
		t.Fatal(err)
	}
	var check func(map[string]any, string)
	check = func(node map[string]any, path string) {
		t.Helper()
		if node["type"] == nil {
			t.Errorf("%s: explicit type missing", path)
		}
		for _, key := range []string{"maxLength", "uniqueItems"} {
			if _, exists := node[key]; exists {
				t.Errorf("%s: local-only keyword %s sent to provider", path, key)
			}
		}
		if properties, ok := node["properties"].(map[string]any); ok {
			if node["additionalProperties"] != false {
				t.Errorf("%s: object is not closed", path)
			}
			required, _ := node["required"].([]any)
			if len(required) != len(properties) {
				t.Errorf("%s: all fields must be required", path)
			}
			for name, value := range properties {
				check(value.(map[string]any), path+"."+name)
			}
		}
		if item, ok := node["items"].(map[string]any); ok {
			check(item, path+"[]")
		}
	}
	check(schema, "answer")
	if !bytes.Equal(original, b.Schema) {
		t.Fatal("provider conversion changed local validation schema")
	}
	for _, answer := range []string{
		strings.Replace(finopsAnswer, "Repair login", strings.Repeat("a", 161), 1),
		strings.Replace(finopsAnswer, "Verifying the same login repair", strings.Repeat("a", 241), 1),
		strings.Replace(finopsAnswer, `["turn-1"]`, `["turn-1","turn-1"]`, 1),
	} {
		if _, err := b.Normalize([]byte(answer)); err == nil {
			t.Error("local output constraint was weakened")
		}
	}
	if _, err := b.Normalize([]byte(finopsAnswer)); err != nil {
		t.Fatal(err)
	}
}
