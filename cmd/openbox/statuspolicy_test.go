package main

import (
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func policyReason(doc map[string]any, tool string) map[string]any {
	for _, r := range doc["health_reasons"].([]any) {
		if r.(map[string]any)["code"] == "provider."+tool+".policy_unreachable" {
			return r.(map[string]any)
		}
	}
	return nil
}

func deliverResult(tool, outcome, class string) {
	trace.Emit(trace.Record{Provider: tool, SessionID: "sess-" + tool, Stage: trace.StageDeliverResult, Outcome: outcome, ErrClass: class})
}

// A tool whose last delivery could not reach the control plane reads degraded, and says that what needs an
// organization decision is denied; a refusal (the control plane answered) or a later success does not.
func TestStatusReportsOrganizationPolicyUnreachable(t *testing.T) {
	isolateHome(t)
	statusSeams(t)
	dir := t.TempDir()
	t.Setenv(trace.EnvDir, dir)
	at := time.Now().Add(-5 * time.Minute)
	w := &trace.Writer{Dir: dir, Proc: "hook", Now: func() time.Time {
		at = at.Add(time.Second)
		return at
	}}
	t.Cleanup(trace.SetDefault(w))
	if r := policyReason(statusDoc(t), "claude-code"); r != nil {
		t.Fatalf("no delivery yet, reason = %v", r)
	}

	deliverResult("claude-code", "accepted", "")
	deliverResult("claude-code", "error", "network")
	deliverResult("codex", "error", "401")
	doc := statusDoc(t)
	r := policyReason(doc, "claude-code")
	if r == nil || r["severity"] != "danger" || r["subject"] != "claude-code" || r["summary"] != policyUnreachableSummary {
		t.Fatalf("reason = %v", r)
	}
	if doc["health"] != "error" {
		t.Fatalf("health = %v", doc["health"])
	}
	if r := policyReason(doc, "codex"); r != nil {
		t.Fatalf("a refusal read as unreachable: %v", r)
	}

	deliverResult("claude-code", "accepted", "")
	if r := policyReason(statusDoc(t), "claude-code"); r != nil {
		t.Fatalf("a later accepted delivery did not clear it: %v", r)
	}
}
