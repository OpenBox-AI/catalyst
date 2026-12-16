package claudecode

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
)

// A redacting rewrite on Claude Code carries the rule that made it: the
// reason and the agent's context name it, and the developer is warned in
// systemMessage. The rewrite itself still rides alone, with no decision.
func TestRedactionRewriteIsExplainedOnClaudeCode(t *testing.T) {
	key := strings.Join([]string{"api", "key"}, "_")
	// A proven category: the local rewrite replaces only those.
	cat := "github" + "_token"
	value := base64.StdEncoding.EncodeToString([]byte("not a real credential, only test bytes 0123456789"))
	orig, _ := json.Marshal(map[string]string{"file_path": "/repo/app.txt", "content": key + "=" + value})
	dec := decision.Decision{
		Evaluation:          client.Evaluation{Verdict: client.VerdictAllow},
		RedactedContent:     &client.Content{FileText: key + "=" + decision.Placeholder(cat)},
		RedactionCategories: []string{cat},
	}
	var out bytes.Buffer
	res := hookflow.ApplyDecision(&out, dec, true, orig, contract)
	if !res.Redacted || res.Decision != "" {
		t.Fatalf("result = %+v, want a proceed carrying the rewrite", res)
	}
	var got map[string]any
	if err := json.Unmarshal(bytes.TrimSpace(out.Bytes()), &got); err != nil {
		t.Fatalf("%q: %v", out.String(), err)
	}
	hso, _ := got["hookSpecificOutput"].(map[string]any)
	const agent = "OpenBox changed this call before it ran. Rule: secret-redaction (local secret detection, built in). " +
		"Why: 1 value matched github_token and was replaced with ${OPENBOX_REDACTED_GITHUB_TOKEN}. " +
		"If the real value is needed, the developer must put it in place themselves, outside the governed session."
	if hso["permissionDecisionReason"] != agent || hso["additionalContext"] != agent {
		t.Errorf("reason = %q\ncontext = %q\nwant %q", hso["permissionDecisionReason"], hso["additionalContext"], agent)
	}
	const notice = "OpenBox warning: replaced a secret with a placeholder (secret-redaction)\n" +
		"1 value matched github_token. If the real value is needed, put it in place yourself, outside the governed session."
	if got["systemMessage"] != notice {
		t.Errorf("systemMessage = %q\nwant %q", got["systemMessage"], notice)
	}
	if _, ok := hso["permissionDecision"]; ok || hso["updatedInput"] == nil {
		t.Errorf("want the rewrite alone, with no decision: %v", got)
	}
	if strings.Contains(out.String(), value) {
		t.Errorf("the answer carries the value: %s", out.String())
	}
}
