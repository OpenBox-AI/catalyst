package hookflow

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// denyOnly is a contract with no native prompt, as Codex's and Muse's are.
type denyOnly struct{}

func (denyOnly) ApprovalDecision() string   { return DecisionDeny }
func (denyOnly) ContentFieldKeys() []string { return nil }
func (denyOnly) Render(decision, reason string, _ json.RawMessage) ([]byte, string) {
	if decision == "" {
		return nil, ""
	}
	b, _ := json.Marshal(map[string]string{"decision": decision, "reason": reason})
	return b, decision
}

// native is a contract with a native prompt.
type native struct{ denyOnly }

func (native) RenderAsk(a Ask) ([]byte, string) {
	b, _ := json.Marshal(map[string]string{"decision": "ask", "reason": a.Reason})
	return b, DecisionAsk
}

func TestAskFallsBackToDenyWithTheQuestion(t *testing.T) {
	var out bytes.Buffer
	res := ApplyAsk(&out, Ask{ID: "Q-3", Reason: "This edit may add an endpoint without input validation."}, denyOnly{})
	if !res.Emitted || res.Decision != DecisionDeny {
		t.Fatalf("result = %+v", res)
	}
	var got map[string]string
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["decision"] != DecisionDeny || !strings.HasSuffix(got["reason"], "Reply `continue Q-3` to go ahead or `stop Q-3`.") ||
		!strings.HasPrefix(got["reason"], "This edit may add an endpoint") {
		t.Fatalf("fallback = %+v", got)
	}
}

func TestAskRendersNativelyWhenTheContractCan(t *testing.T) {
	var out bytes.Buffer
	res := ApplyAsk(&out, Ask{ID: "Q-1", Reason: "why"}, native{})
	if res.Decision != DecisionAsk || !strings.Contains(out.String(), `"ask"`) {
		t.Fatalf("native ask: %+v %s", res, out.String())
	}
	// A provider mode that cannot show the prompt falls back.
	out.Reset()
	res = ApplyAsk(&out, Ask{ID: "Q-1", Reason: "why", NoNativePrompt: true}, native{})
	if res.Decision != DecisionDeny || !strings.Contains(out.String(), "continue Q-1") {
		t.Fatalf("forced fallback: %+v %s", res, out.String())
	}
}

func TestAskThroughAContextWrapperKeepsTheNativePrompt(t *testing.T) {
	var out bytes.Buffer
	res := ApplyAsk(&out, Ask{ID: "Q-1", Reason: "why"}, WithContext(native{}, "PreToolUse", "note"))
	if res.Decision != DecisionAsk {
		t.Fatalf("a wrapped native contract lost its prompt: %+v %s", res, out.String())
	}
}

func TestAskNilWriterIsFailOpen(t *testing.T) {
	if res := ApplyAsk(nil, Ask{ID: "Q-1", Reason: "r"}, native{}); res.Emitted {
		t.Fatalf("result = %+v", res)
	}
}

func TestAskReplyParses(t *testing.T) {
	cases := []struct {
		in     string
		id, op string
		ok     bool
	}{
		{"continue Q-3", "Q-3", AnswerContinue, true},
		{"  Stop q-12 ", "Q-12", AnswerStop, true},
		{"keep-asking Q-2", "Q-2", AnswerKeepAsking, true},
		{"continue C-1", "", "", false},
		{"please continue Q-1", "", "", false},
	}
	for _, tc := range cases {
		id, op, ok := ParseAskReply(tc.in)
		if ok != tc.ok || id != tc.id || op != tc.op {
			t.Errorf("ParseAskReply(%q) = %q %q %v", tc.in, id, op, ok)
		}
	}
}

// A developer's typed `continue Q-n` is consumed locally, never sent on,
// and records the answer that lets the identical call through for the session.
func TestAskReplyIsConsumedAndRecorded(t *testing.T) {
	// The lasting answers here model the developer's out-of-band confirmation.
	approvalsigtest.Confirmed(t, false)
	goalEnv(t, true)
	root := t.TempDir()
	scope := testScope(t, "sess-ask", root)
	var rec constraints.AskRecord
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		rec = constraints.OpenAsk(s, constraints.AskRecord{RuleUID: "r", RuleRevisionUID: "v", Label: "validate-inputs",
			Path: "src/api/a.ts", Fingerprint: "fp", InputDigest: "in", Reason: "why"}, time.Now())
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if !LocalAck(&out, log.New(io.Discard, "", 0), denyContract{}, scope, "continue "+strings.ToLower(rec.ID)) {
		t.Fatal("the answer was not consumed")
	}
	if !strings.Contains(out.String(), rec.ID+" answered continue") {
		t.Fatalf("line = %s", out.String())
	}
	var took bool
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		id, _ := constraints.FindAskGrant(*s, "r", "v", "in", "src/api/a.ts", "fp")
		took = id != ""
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if !took {
		t.Fatal("continue did not write the grant")
	}
	out.Reset()
	if !LocalAck(&out, log.New(io.Discard, "", 0), denyContract{}, scope, "stop Q-99") || !strings.Contains(out.String(), "no open question Q-99") {
		t.Fatalf("unknown id: %s", out.String())
	}
}
