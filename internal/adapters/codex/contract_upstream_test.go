package codex

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
)

// The Codex output contracts are checked against Codex's own published output
// schemas, pinned at the release the adapter is supported on
// (testdata/upstream-rust-v0.166.0, see SOURCE.txt there). The schema alone is
// not the whole contract: Codex's output parser (codex-rs/hooks/src/engine/
// output_parser.rs at the same tag) additionally treats as INVALID -- and an
// invalid output means the tool runs, i.e. fails open -- a PreToolUse
// `permissionDecision:"ask"`, an `allow` without `updatedInput`, a `deny`
// without a non-empty reason, and a UserPromptSubmit `decision:"block"`
// without a non-empty reason. (A PermissionRequest deny with a blank message
// is not invalid: Codex substitutes its own default message.) TestOutputContract_NeverEmitsAskOrBareAllow
// holds those parser rules; TestOutputContract_MatchesUpstreamSchema holds
// the schema.

const upstreamSchemaDir = "upstream-rust-v0.166.0"

// contractRow is one renderer input. Rows beyond the generated matrix (the
// local constraint deny and the local acknowledge reply, which are rendered
// through these same contracts) are appended to extraContractRows from their
// own test file's init, so both tests below cover them without this file
// changing.
type contractRow struct {
	name         string
	hook         HookName // which contract renders it
	decision     string
	reason       string
	updatedInput json.RawMessage
}

// extraContractRows is the extension point for renders produced outside the
// core verdict path (local constraint deny, local acknowledge result). Empty
// until those renders exist.
var extraContractRows []contractRow

func renderContractFor(hook HookName) hookflow.OutputContract {
	switch hook {
	case HookPreToolUse:
		return contract
	case HookPermissionRequest:
		return permissionContract
	}
	return promptContract
}

func schemaFileFor(hook HookName) string {
	switch hook {
	case HookPreToolUse:
		return "pre-tool-use.command.output.schema.json"
	case HookPermissionRequest:
		return "permission-request.command.output.schema.json"
	}
	return "user-prompt-submit.command.output.schema.json"
}

// contractRows is decision x updatedInput x reason for every gated contract,
// plus extraContractRows.
func contractRows() []contractRow {
	decisions := []string{"", codexDecisionDeny, codexDecisionAllow, "ask", "block", hookflow.DecisionHalt}
	inputs := map[string]json.RawMessage{
		"nil":          nil,
		"string-cmd":   json.RawMessage(`{"command":"x"}`),
		"array-cmd":    json.RawMessage(`{"command":["x"]}`),
		"empty-object": json.RawMessage(`{}`),
	}
	reasons := []string{"", "r", "   "}
	var rows []contractRow
	for _, hook := range []HookName{HookPreToolUse, HookUserPromptSubmit, HookPermissionRequest} {
		ds := append([]string{renderContractFor(hook).ApprovalDecision()}, decisions...)
		for _, d := range ds {
			for inName, in := range inputs {
				for _, r := range reasons {
					rows = append(rows, contractRow{
						name:         string(hook) + "/" + d + "/" + inName + "/reason=" + strings.TrimSpace(r),
						hook:         hook,
						decision:     d,
						reason:       r,
						updatedInput: in,
					})
				}
			}
		}
	}
	return append(rows, extraContractRows...)
}

// TestOutputContract_NeverEmitsAskOrBareAllow every rendered line is either
// nothing, a refusal with a non-empty reason, or (PreToolUse only) an allow
// carrying a string updatedInput.command. Anything else is an output Codex
// discards, and a discarded output lets the tool run.
func TestOutputContract_NeverEmitsAskOrBareAllow(t *testing.T) {
	for _, row := range contractRows() {
		line, applied := renderContractFor(row.hook).Render(row.decision, row.reason, row.updatedInput)
		if len(bytes.TrimSpace(line)) == 0 {
			if applied != "" {
				t.Errorf("%s: empty output but applied = %q", row.name, applied)
			}
			continue
		}
		if bytes.Count(line, []byte("\n")) > 0 {
			t.Errorf("%s: output is not one line: %q", row.name, line)
		}
		var out map[string]any
		if err := json.Unmarshal(line, &out); err != nil {
			t.Errorf("%s: output is not JSON: %v (%q)", row.name, err, line)
			continue
		}
		switch row.hook {
		case HookPreToolUse:
			checkPreToolUseLine(t, row.name, out)
		case HookUserPromptSubmit:
			checkPromptLine(t, row.name, out)
		case HookPermissionRequest:
			checkPermissionLine(t, row.name, out)
		}
	}
}

func checkPreToolUseLine(t *testing.T, name string, out map[string]any) {
	t.Helper()
	if _, has := out["decision"]; has {
		t.Errorf("%s: legacy top-level decision emitted: %v", name, out)
	}
	hso, _ := out["hookSpecificOutput"].(map[string]any)
	switch hso["permissionDecision"] {
	case codexDecisionDeny:
		if r, _ := hso["permissionDecisionReason"].(string); strings.TrimSpace(r) == "" {
			t.Errorf("%s: deny without a non-empty reason (Codex discards it): %v", name, out)
		}
		if _, has := hso["updatedInput"]; has {
			t.Errorf("%s: deny carries updatedInput (Codex discards it): %v", name, out)
		}
	case codexDecisionAllow:
		in, _ := hso["updatedInput"].(map[string]any)
		if cmd, ok := in["command"].(string); !ok || cmd == "" {
			t.Errorf("%s: allow without a string updatedInput.command: %v", name, out)
		}
	default:
		t.Errorf("%s: permissionDecision = %v, want deny or allow (never ask): %v", name, hso["permissionDecision"], out)
	}
}

func checkPromptLine(t *testing.T, name string, out map[string]any) {
	t.Helper()
	if out["decision"] != codexPromptDecisionBlock {
		t.Errorf("%s: prompt decision = %v, want block: %v", name, out["decision"], out)
	}
	if r, _ := out["reason"].(string); strings.TrimSpace(r) == "" {
		t.Errorf("%s: block without a non-empty reason (Codex discards it): %v", name, out)
	}
}

func checkPermissionLine(t *testing.T, name string, out map[string]any) {
	t.Helper()
	hso, _ := out["hookSpecificOutput"].(map[string]any)
	dec, _ := hso["decision"].(map[string]any)
	if dec["behavior"] != codexDecisionDeny {
		t.Errorf("%s: permission behavior = %v, want deny: %v", name, dec["behavior"], out)
	}
	// A blank message is not checked: Codex substitutes its own default denial
	// message for it (permission_request_decision), so it cannot fail open.
}

// TestOutputContract_MatchesUpstreamSchema every non-empty line validates
// against the pinned upstream output schema of its event.
func TestOutputContract_MatchesUpstreamSchema(t *testing.T) {
	schemas := map[HookName]*jsonschema.Schema{}
	for _, hook := range []HookName{HookPreToolUse, HookUserPromptSubmit, HookPermissionRequest} {
		schemas[hook] = compileUpstreamSchema(t, schemaFileFor(hook))
	}
	// Negative control: a validator that accepts everything proves nothing.
	bad, _ := jsonschema.UnmarshalJSON(strings.NewReader(`{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"maybe"}}`))
	if schemas[HookPreToolUse].Validate(bad) == nil {
		t.Fatal("pinned PreToolUse schema accepted an unknown permissionDecision; it is not being enforced")
	}
	validated := 0
	for _, row := range contractRows() {
		line, _ := renderContractFor(row.hook).Render(row.decision, row.reason, row.updatedInput)
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(line))
		if err != nil {
			t.Errorf("%s: output is not JSON: %v", row.name, err)
			continue
		}
		if err := schemas[row.hook].Validate(inst); err != nil {
			t.Errorf("%s: %q does not match the upstream %s schema: %v", row.name, line, row.hook, err)
		}
		validated++
	}
	if validated == 0 {
		t.Fatal("no rendered line was validated; the matrix proves nothing")
	}
}

func compileUpstreamSchema(t *testing.T, file string) *jsonschema.Schema {
	t.Helper()
	// TestMain moves cwd into a sentinel dir, so locate testdata from this file.
	_, self, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed")
	}
	path := filepath.Join(filepath.Dir(self), "testdata", upstreamSchemaDir, file)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("pinned upstream schema: %v", err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	c := jsonschema.NewCompiler()
	url := "file:///upstream/" + file
	if err := c.AddResource(url, doc); err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	sch, err := c.Compile(url)
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return sch
}
