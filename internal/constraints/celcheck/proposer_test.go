package celcheck

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func fakeCompileHelper(t *testing.T, answer func(lms.ExtractPayload) lms.RuleCompileResult) *lms.Client {
	t.Helper()
	return &lms.Client{Respond: func(_ context.Context, req lms.Request) (lms.Result, error) {
		var p lms.ExtractPayload
		if err := json.Unmarshal(req.Payload, &p); err != nil {
			return nil, err
		}
		return json.Marshal(answer(p))
	}}
}

func testSession() lms.Session {
	return lms.Session{Provider: "cli", AgentID: "a", CheckoutKey: lms.CheckoutKey("/r"), SessionID: "rules-compile-test"}
}

func TestHelperProposerSendsTextScopeAndFeedback(t *testing.T) {
	var got lms.ExtractPayload
	cl := fakeCompileHelper(t, func(p lms.ExtractPayload) lms.RuleCompileResult {
		got = p
		return lms.RuleCompileResult{Nodes: []lms.ConditionNode{{Op: "call", Call: "changed", Args: []string{"example-backend/**"}}},
			Explanation: "Blocks changes to example-backend/**.",
			Examples:    []lms.CompileExample{{Action: "Edit example-backend/a.ts", Expect: "breaks"}, {Action: "Edit web/a.ts", Expect: "ok"}, {Action: "x", Expect: "maybe"}}}
	})
	prop, err := HelperProposer(cl, testSession())(context.Background(), "Don't change example-backend", []string{"src/**"},
		[]Feedback{{Example: "Edit example-backend/docs/a.md", Expected: ExpectAllow}})
	if err != nil {
		t.Fatal(err)
	}
	if got.Prompts[0] != "Don't change example-backend" || !strings.Contains(got.Prompts[1], "src/**") ||
		!strings.Contains(got.Prompts[2], "example-backend/docs/a.md") || !strings.Contains(got.Prompts[2], "follow the rule") {
		t.Fatalf("prompts = %q", got.Prompts)
	}
	if len(prop.Nodes) != 1 || len(prop.Examples) != 2 || prop.Examples[0].Expect != ExpectBlock || prop.Examples[1].Expect != ExpectAllow {
		t.Fatalf("proposal = %+v", prop)
	}
}

func TestHelperProposerWithoutAHelperIsAnError(t *testing.T) {
	if _, err := HelperProposer(nil, testSession())(context.Background(), "x", nil, nil); err == nil {
		t.Fatal("no helper must be an error")
	}
}
