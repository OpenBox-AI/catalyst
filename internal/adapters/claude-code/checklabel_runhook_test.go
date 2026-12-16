package claudecode

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Strings that must never reach a check.label record: the developer's reply
// words and the edit's file content. The record keeps the answer's form and
// a shape of the action, nothing typed or written.
const (
	labelPromptSentinel = "SENTINEL_PROMPT"
	labelFileSentinel   = "SENTINEL_FILE"
)

// labelDetailKeys is everything a check.label record's detail may hold, and
// labelShapeKeys everything its shape may. A key outside them is a field
// nobody reviewed for content.
var (
	labelDetailKeys = []string{"check", "rule", "tool", "answer", "label", "grade", "shape", "occurrence_id"}
	labelShapeKeys  = []string{"path", "remote"}
)

// TestDriftWrongAnswerWritesOneCheckLabel_Claude answers a drift question
// "wrong" through the hook, as a developer does, and reads the label the
// answer traced: one record, under the signal the question asked about,
// with no reply words and no file content in it.
func TestDriftWrongAnswerWritesOneCheckLabel_Claude(t *testing.T) {
	// The developer confirmed each lasting answer (the confirmation
	// process itself is covered by cmd/openbox and hookflow tests).
	approvalsigtest.Confirmed(t, false)
	alignEnv(t)
	traceDir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: traceDir}))
	const sid = "sess-check-label"
	fe := driftRepo(t, sid)
	auth := filepath.Join(fe, "src/api/auth.ts")
	editAuth := func(id string) string {
		return preToolPayload(sid, fe, "Edit", id, map[string]string{"file_path": auth,
			"old_string": "'/login'", "new_string": "'/v2/login' // " + labelFileSentinel + " body"})
	}
	seedModelGoalBreak(t, goalScope(t, sid, fe), "src/api/auth.ts")
	hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, editAuth("toolu_l0"), sid, "") // the first signal reminds
	seedModelGoalBreak(t, goalScope(t, sid, fe), "src/api/auth.ts")
	if decision, _ := denyOf(t, hookflowtest.PreviousPreTool(t, goalScope(t, sid, fe), outputContract{}, editAuth("toolu_l1"), sid, "")); decision != ccDecisionDeny {
		t.Fatal("the repeated drift signal did not ask")
	}
	ack := strings.TrimSuffix(promptPayload(sid, "ack drift wrong "+labelPromptSentinel+" the api client is part of this task"), "}") +
		`,"prompt_id":"developer-wrong"}`
	lines := hookLines(t, runHookOut(t, "UserPromptSubmit", ack))
	if len(lines) != 1 || !strings.Contains(lines[0]["systemMessage"].(string), "marked wrong") {
		t.Fatalf("wrong answer = %v", lines)
	}

	recs, _, err := trace.Read(traceDir, func(r trace.Record) bool { return r.Stage == trace.StageCheckLabel })
	if err != nil {
		t.Fatalf("read trace: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("check.label records = %d, want 1: %+v", len(recs), recs)
	}
	l, ok := constraints.CheckLabelOf(recs[0])
	if !ok {
		t.Fatalf("undecodable label: %+v", recs[0])
	}
	if l.Provider != provider || l.SessionID != sid || l.Check != constraints.LabelCheckDrift ||
		l.Rule != constraints.SignalGoalJudge || l.Answer != constraints.DriftAckWrong ||
		l.Label != constraints.LabelFalse || l.Grade != "proven" || !strings.HasSuffix(l.Shape.Path, "src/api/auth.ts") {
		t.Fatalf("label = %+v", l)
	}
	if strings.HasPrefix(l.Shape.Path, "/") {
		t.Fatalf("label kept an absolute path: %q", l.Shape.Path)
	}
	occurrences, _, err := trace.Read(traceDir, func(r trace.Record) bool {
		o, ok := constraints.CheckOccurrenceOf(r)
		return ok && o.ID == l.OccurrenceID && o.SessionID == sid && o.Rule == l.Rule
	})
	if err != nil || l.OccurrenceID == "" || len(occurrences) != 1 {
		t.Fatal("drift feedback did not correlate to one issued outcome")
	}

	raw, err := json.Marshal(recs[0])
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{labelPromptSentinel, labelFileSentinel, "the api client", fe} {
		if strings.Contains(string(raw), s) {
			t.Fatalf("check.label record carries %q: %s", s, raw)
		}
	}
	for k, v := range recs[0].Detail {
		if !slices.Contains(labelDetailKeys, k) {
			t.Fatalf("check.label detail key %q is not on the reviewed list", k)
		}
		if k == "shape" {
			for sk := range v.(map[string]any) {
				if !slices.Contains(labelShapeKeys, sk) {
					t.Fatalf("check.label shape key %q is not on the reviewed list", sk)
				}
			}
		}
	}
}

// TestSafetyAllowAnswersWriteCheckLabels_Claude replies allow once, then
// allow always with a reason, to a safety block through the hook: each
// recorded grant traces one unclear label for the rule that blocked, and the
// always reason stays out of it.
func TestATRDoesNotWriteHumanSafetyLabels_Claude(t *testing.T) {
	isolateConfig(t)
	settingstest.LockAtBlock(t, settingstest.PreviousDefaultBlocks...)
	t.Setenv("OPENBOX_MODE", "cloud")
	t.Setenv("OPENBOX_SPOOL_DIR", t.TempDir())
	t.Setenv("OPENBOX_SESSION_DIR", t.TempDir())
	url, _ := serveEvaluate(t, `{"verdict":"allow"}`, 200, 0)
	evalCreds(t, url)
	traceDir := t.TempDir()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: traceDir}))
	cwd := t.TempDir()
	const sid = "safety-check-label"
	assertSafetyDenyLine(t, "block", runHookOut(t, "PreToolUse", bashPreTool(sid, cwd, atrTestCommand, "toolu_s1")))
	for _, prompt := range []string{"allow s-1 once", "allow s-1 always " + labelPromptSentinel} {
		out := runHookOut(t, "UserPromptSubmit", promptAt(sid, cwd, prompt))
		if strings.Contains(out, "is allowed") {
			t.Fatalf("retired safety reply granted approval: %q", out)
		}
	}
	recs, _, err := trace.Read(traceDir, func(r trace.Record) bool { return r.Stage == trace.StageCheckLabel })
	if err != nil || len(recs) != 0 {
		t.Fatalf("ATR denial produced legacy human safety labels: %+v (%v)", recs, err)
	}
}
