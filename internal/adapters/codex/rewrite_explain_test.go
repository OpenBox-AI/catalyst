package codex

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
)

// A redacting rewrite on Codex is explained to the agent (additionalContext)
// and to the developer (systemMessage) inside the one answer Codex accepts
// for it: permissionDecision allow with the updatedInput, matching the
// upstream schema and none of the parser's rejections.
func TestRedactionRewriteIsExplainedWithinTheCodexContract(t *testing.T) {
	key := strings.Join([]string{"api", "key"}, "_")
	// A proven category: the local rewrite replaces only those.
	cat := "github" + "_token"
	value := base64.StdEncoding.EncodeToString([]byte("not a real credential, only test bytes 0123456789"))
	orig, _ := json.Marshal(map[string]string{"command": "deploy --" + key + "=" + value})
	dec := decision.Decision{
		Evaluation:          client.Evaluation{Verdict: client.VerdictAllow},
		RedactedContent:     &client.Content{FileText: "deploy --" + key + "=" + decision.Placeholder(cat)},
		RedactionCategories: []string{cat},
	}
	var out bytes.Buffer
	res := hookflow.ApplyDecision(&out, dec, true, orig, contract)
	if !res.Redacted || res.Decision != codexDecisionAllow {
		t.Fatalf("result = %+v, want an allow carrying the rewrite", res)
	}
	line := bytes.TrimSpace(out.Bytes())
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(line))
	if err != nil {
		t.Fatal(err)
	}
	if err := compileUpstreamSchema(t, schemaFileFor(HookPreToolUse)).Validate(inst); err != nil {
		t.Fatalf("%s does not match the upstream schema: %v", line, err)
	}
	var got map[string]any
	if err := json.Unmarshal(line, &got); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"continue", "stopReason", "suppressOutput"} {
		if _, ok := got[k]; ok {
			t.Errorf("carries %s, which Codex rejects on PreToolUse: %s", k, line)
		}
	}
	hso, _ := got["hookSpecificOutput"].(map[string]any)
	if hso["permissionDecision"] != codexDecisionAllow || hso["updatedInput"] == nil {
		t.Fatalf("not an allow with its rewrite: %s", line)
	}
	const agent = "OpenBox changed this call before it ran. Rule: secret-redaction (local secret detection, built in). " +
		"Why: 1 value matched github_token and was replaced with ${OPENBOX_REDACTED_GITHUB_TOKEN}. " +
		"If the real value is needed, the developer must put it in place themselves, outside the governed session."
	if hso["additionalContext"] != agent {
		t.Errorf("additionalContext = %q\nwant %q", hso["additionalContext"], agent)
	}
	const notice = "OpenBox warning: replaced a secret with a placeholder (secret-redaction)\n" +
		"1 value matched github_token. If the real value is needed, put it in place yourself, outside the governed session."
	if got["systemMessage"] != notice {
		t.Errorf("systemMessage = %q\nwant %q", got["systemMessage"], notice)
	}
	if bytes.Contains(line, []byte(value)) {
		t.Errorf("the answer carries the value: %s", line)
	}
}
