package hookflow

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

type fixedContextContract struct {
	OutputContract
	line    json.RawMessage
	applied string
}

func (c fixedContextContract) Render(string, string, json.RawMessage) ([]byte, string) {
	return c.line, c.applied
}

func TestContextPreservesGateResponse(t *testing.T) {
	for _, raw := range []string{
		``,
		`{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"organization policy"}}`,
		`{"continue":false,"stopReason":"halted","hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny"}}`,
		`{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow","updatedInput":{"command":"masked"},"additionalContext":"existing"}}`,
		`{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"allow","updatedInput":{"amount":9007199254740993}}}`,
	} {
		t.Run(raw, func(t *testing.T) {
			base := fixedContextContract{OutputContract: denyContract{}, line: json.RawMessage(raw), applied: "sentinel"}
			line, applied := WithContext(base, "PreToolUse", "review this finding").Render("", "", nil)
			if strings.Contains(raw, "9007199254740993") && !strings.Contains(string(line), "9007199254740993") {
				t.Fatalf("rewritten input lost integer precision: %s", line)
			}
			var got map[string]any
			if err := json.Unmarshal(line, &got); err != nil || applied != "sentinel" {
				t.Fatalf("response %s applied %s error %v", line, applied, err)
			}
			hso := got["hookSpecificOutput"].(map[string]any)
			var want map[string]any
			if raw == "" {
				want = map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": "PreToolUse"}}
			} else if err := json.Unmarshal([]byte(raw), &want); err != nil {
				t.Fatal(err)
			}
			original := want["hookSpecificOutput"].(map[string]any)
			text := "review this finding"
			if existing, ok := original["additionalContext"].(string); ok {
				text = existing + "\n\n" + text
			}
			if hso["additionalContext"] != text {
				t.Fatalf("context %v", hso)
			}
			delete(hso, "additionalContext")
			delete(original, "additionalContext")
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("gate fields changed: got %v want %v", got, want)
			}
		})
	}
}
