package constraints

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// What the judge was shown of the agent's own words, and what it said about
// the call, is dropped once the verdict is delivered: only the outcome stays.
func TestMarkPostJudgementDeliveredDropsTheAgentsWords(t *testing.T) {
	s := &State{PostJudgements: []PostJudgement{{ID: "t1", Status: PostJudgeDone,
		Request:  BatchRequest{Action: "Write a.go", Reasoning: "I will tidy billing", Plan: []string{"tidy billing"}, Goal: "Fix login", Changing: true},
		Verdicts: BatchVerdicts{Goal: &ItemVerdict{ID: GoalItemID, Result: TextBreaks, Reason: "off goal", Observation: "edits billing", Thought: "not login"}}}}}
	MarkPostJudgementDelivered(s, "t1")
	j := s.PostJudgements[0]
	if !j.Delivered || j.Request.Reasoning != "" || j.Request.Plan != nil || j.Request.Action != "" ||
		j.Verdicts.Goal.Observation != "" || j.Verdicts.Goal.Thought != "" || j.Verdicts.Goal.Reason != "" || j.Verdicts.Goal.Result != TextBreaks {
		t.Fatalf("delivered judgement = %+v", j)
	}
}

// The same action judged with a different explanation or plan is judged
// again, not answered from the cache; a rule-only batch ignores both.
func TestVerdictKeyCoversWhatTheJudgeWasShown(t *testing.T) {
	var sel lms.Selection
	base := BatchRequest{Action: "Write a.go", Goal: "Fix login", Changing: true, Fingerprint: "fp"}
	withReasoning := base
	withReasoning.Reasoning = "because billing"
	withPlan := base
	withPlan.Plan = []string{"tidy billing"}
	if verdictKey("", sel, base) == verdictKey("", sel, withReasoning) || verdictKey("", sel, base) == verdictKey("", sel, withPlan) {
		t.Fatal("a different explanation or plan hit the same cache entry")
	}
	ruleOnly := BatchRequest{Action: "Write a.go", Fingerprint: "fp", Items: []BatchItem{{ID: "r", Criterion: "x"}}}
	other := ruleOnly
	other.Reasoning = strings.Repeat("a", 10)
	if verdictKey("", sel, ruleOnly) != verdictKey("", sel, other) {
		t.Fatal("a rule-only batch's key depends on the agent's words")
	}
}
