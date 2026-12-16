package hookflow

import (
	"bytes"
	"encoding/json"
	"io"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestDecisionFindingIsStablePerNativeActionAndCheck(t *testing.T) {
	dir := withTraceDir(t)
	scope := testScope(t, "native", t.TempDir())
	first := NewTraceActivity(scope.Provider, "PreToolUse").WithScope(scope)
	first.Correlation = trace.Correlation{ToolCallID: "action-1", ThreadID: "thread-1"}
	again := first
	again.InvocationID = "new-hook-invocation"
	ref := first.decisionFindingRef("security", "first_check", "loc-1")
	if ref == "" || ref != again.decisionFindingRef("security", "first_check", "loc-1") {
		t.Fatal("redelivery changed finding identity")
	}
	subagent := first
	subagent.Correlation.ThreadID = "thread-2"
	for _, other := range []string{
		first.decisionFindingRef("security", "second_check", "loc-1"),
		first.decisionFindingRef("security", "first_check", "loc-2"),
		subagent.decisionFindingRef("security", "first_check", "loc-1"),
	} {
		if ref == other {
			t.Fatal("distinct finding merged")
		}
	}
	first.decisionFinding(ref, "security", "first_check")
	rows, _, err := trace.Read(dir, nil)
	if err != nil || len(rows) != 1 || rows[0].SessionRef != first.SessionRef ||
		rows[0].Stage != trace.StageDecisionFinding || rows[0].Correlation.ToolCallID != "action-1" ||
		rows[0].Detail["finding_ref"] != ref || rows[0].Detail["category"] != "security" || rows[0].Detail["mode"] != "warn" {
		t.Fatalf("missing or inaccurate structural decision evidence: %+v, %v", rows, err)
	}
}

func TestDecisionResponseRequiresExplicitVisibleReplyAndCapture(t *testing.T) {
	goalEnv(t, true)
	t.Setenv(devconfig.EnvContentCapture, "true")
	dir := withTraceDir(t)
	scope := testScope(t, "native", t.TempDir())
	a := NewTraceActivity(scope.Provider, "Stop").WithScope(scope)
	a.Correlation.ThreadID = "native"
	first := "F-" + strings.Repeat("a", 24)
	second := "W-" + strings.Repeat("b", 24)
	conflicting := "W-" + strings.Repeat("c", 24)
	replies := []string{
		"> I treated finding " + first + " as a false positive.",
		"I did not treat finding " + first + " as a false positive.",
		"I continued after finding " + first + ".",
		"The developer treated finding " + first + " as a false positive.",
		"~~~\nI treated finding " + first + " as a false positive.\n~~~",
		"I treated finding " + first + " as a false positive.",
		"I treated finding " + first + " as a false positive because internal input is a test string.",
		"I changed course in response to finding " + second + " because the source is untrusted.",
		"I changed course in response to finding W-" + strings.Repeat("d", 24) + ".",
		"I treated finding " + conflicting + " as a false positive.",
		"I changed course in response to finding " + conflicting + ".",
	}
	reply := strings.Join(replies, "\n")
	redactor := func(s string) string { return strings.ReplaceAll(s, "internal input", "[redacted]") }
	a.ObserveDecisionResponse(reply, redactor, true)
	a.ObserveDecisionResponse(reply, redactor, false)
	t.Setenv(devconfig.EnvContentCapture, "false")
	a.ObserveDecisionResponse(reply, redactor, false)

	rows, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == trace.StageDecisionResponse })
	if err != nil || len(rows) != 2 {
		t.Fatalf("recorded %d responses, want 2: %v", len(rows), err)
	}
	if rows[0].Outcome != "agent_false_positive" || rows[0].Detail["finding_ref"] != first ||
		rows[1].Outcome != "agent_changed_course" || rows[1].Detail["finding_ref"] != second {
		t.Fatalf("unexpected attribution: %+v", rows)
	}
	raw, err := json.Marshal(rows[0].Detail)
	if err != nil || strings.Contains(string(raw), "internal input") || !strings.Contains(string(raw), "[redacted] is a test string") {
		t.Fatalf("reply excerpt did not preserve redaction: %s, %v", raw, err)
	}
}

func TestDecisionPostToolDistinctMatchesInOneCategory(t *testing.T) {
	safetyHome(t, devconfig.ModeStandalone)
	dir := withTraceDir(t)
	scope := testScope(t, "sess-safety", t.TempDir())
	a := NewTraceActivity(scope.Provider, "PostToolUse").WithScope(scope)
	a.Correlation = trace.Correlation{ToolCallID: "post-fixture", ThreadID: scope.SessionID}

	first := "AK" + "IA" + strings.Repeat("X7", 8)
	second := "AK" + "IA" + strings.Repeat("Q2", 8)
	note := EvaluateToolResultSafety(WithTraceActivity(t.Context(), a), discard(), ToolResult{
		Provider: scope.Provider, SessionRef: scope.SessionID, Tool: "Bash", ToolUseID: "post-fixture",
		Response: bashResponse(strings.Join([]string{first, second, first}, "\n")),
	})
	var out bytes.Buffer
	if !note.Write(&out, discard(), "PostToolUse", func(w io.Writer) bool { return false }) {
		t.Fatal("advisory context was not written")
	}
	rows, _, err := trace.Read(dir, func(r trace.Record) bool { return r.Stage == trace.StageDecisionFinding })
	if err != nil || len(rows) != 2 {
		t.Fatalf("wanted one record per distinct match, got %d: %v", len(rows), err)
	}
	left, right := rows[0].Detail["finding_ref"].(string), rows[1].Detail["finding_ref"].(string)
	if left == right || rows[0].Detail["rule_id"] != rows[1].Detail["rule_id"] ||
		!strings.Contains(out.String(), left) || !strings.Contains(out.String(), right) {
		t.Fatal("distinct matches in one safety check did not retain their own stable references")
	}
	if strings.Contains(out.String(), first) || strings.Contains(out.String(), second) {
		t.Fatal("the advisory exposed protected values")
	}
}

func TestDecisionNoticeRequiresCompleteWriteAndPreservesRecipient(t *testing.T) {
	dir := withTraceDir(t)
	scope := testScope(t, "native", t.TempDir())
	a := NewTraceActivity(scope.Provider, "PreToolUse").WithScope(scope)
	a.Correlation = trace.Correlation{ToolCallID: "action-1", ThreadID: "native"}
	ref := a.decisionFindingRef("security", "check", "")
	line := attachContext(nil, "PreToolUse", decisionRefNote(warningText("check", "the action", "Documentation data", "Review the example."), ref))
	out := &bytes.Buffer{}
	if _, err := a.ObserveDecisionOutput(timelineShortWriter{}).Write(line); err != nil {
		t.Fatal(err)
	}
	if _, err := a.ObserveDecisionOutput(out).Write([]byte(`{"systemMessage":"Finding ` + ref + `."}`)); err != nil {
		t.Fatal(err)
	}
	var combined map[string]json.RawMessage
	if err := json.Unmarshal(line, &combined); err != nil {
		t.Fatal(err)
	}
	combined["systemMessage"] = json.RawMessage(`"Finding ` + ref + `."`)
	if body, err := json.Marshal(combined); err != nil {
		t.Fatal(err)
	} else if _, err := a.ObserveDecisionOutput(out).Write(body); err != nil {
		t.Fatal(err)
	}
	rows, _, err := trace.Read(dir, nil)
	if err != nil || len(rows) != 2 {
		t.Fatalf("expected receipts only for the two complete writes: %+v, %v", rows, err)
	}
	for i, want := range []string{"developer", "model"} {
		if rows[i].Stage != trace.StageDecisionNotice || rows[i].Outcome != want || rows[i].Detail["finding_ref"] != ref {
			t.Fatalf("notice receipt did not retain recipient %q: %+v", want, rows[i])
		}
	}
}
