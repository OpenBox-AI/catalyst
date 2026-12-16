package timeline

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// GoalCheck is where the post-call goal judgement of one tool call stands:
// queued at the call's PostToolUse, then answered or not answered by the
// background runner. Its verdict reaches the agent on the next call, as that
// call's own decision; this only says what became of the judgement.
type GoalCheck struct {
	State string `json:"state"` // queued | answered | not_answered
	// Goal is the model's answer about the goal once answered: ok, breaks or
	// unsure; empty when the judgement held only session rules.
	Goal string `json:"goal,omitempty"`
	// RulesBroken counts the judged session rules the call breaks.
	RulesBroken int `json:"rules_broken,omitempty"`
	// Code says why a judgement, or one of its batches, got no answer.
	Code string `json:"code,omitempty"`
	at   time.Time
}

// judgementStates maps a goal.judgement outcome to the state it reports.
var judgementStates = map[string]string{"queued": "queued", "done": "answered", "failed": "not_answered"}

// judgementKey names the tool call a judgement is about. A tool call id is
// the provider's own, so the provider scopes it.
type judgementKey struct{ provider, call string }

// readGoalJudgement reads one goal.judgement record: content-free structural
// facts only, each checked against the values its writer produces.
func readGoalJudgement(r trace.Record) (judgementKey, GoalCheck, bool) {
	state, known := judgementStates[r.Outcome]
	if r.Stage != trace.StageGoalJudgement || !known {
		return judgementKey{}, GoalCheck{}, false
	}
	var d struct {
		ToolUseID   string `json:"tool_use_id"`
		Goal        string `json:"goal"`
		RulesBroken int    `json:"rules_broken"`
		Code        string `json:"code"`
	}
	raw, err := json.Marshal(r.Detail)
	if err != nil || json.Unmarshal(raw, &d) != nil {
		return judgementKey{}, GoalCheck{}, false
	}
	if d.ToolUseID == "" || len(d.ToolUseID) > 512 || strings.IndexFunc(d.ToolUseID, unsafeRune) >= 0 {
		return judgementKey{}, GoalCheck{}, false
	}
	check := GoalCheck{State: state, at: r.TS}
	if state == "answered" && (d.Goal == "ok" || d.Goal == "breaks" || d.Goal == "unsure") {
		check.Goal = d.Goal
	}
	if state == "answered" && d.RulesBroken > 0 {
		check.RulesBroken = d.RulesBroken
	}
	if state != "queued" && labelPattern.MatchString(d.Code) {
		check.Code = d.Code
	}
	return judgementKey{r.Provider, d.ToolUseID}, check, true
}

// supersedes says whether next replaces old as a call's judgement state: an
// outcome replaces the queued state whatever order the records are read in,
// and otherwise the later record does. Equal times settle on the state name,
// so the result never depends on read order.
func (next GoalCheck) supersedes(old GoalCheck) bool {
	if done, was := next.State != "queued", old.State != "queued"; done != was {
		return done
	}
	if !next.at.Equal(old.at) {
		return next.at.After(old.at)
	}
	return next.State > old.State
}

// addJudgement keeps the latest state of a judgement record's tool call.
func (b *Builder) addJudgement(r trace.Record) error {
	key, check, ok := readGoalJudgement(r)
	if !ok {
		return nil
	}
	b.bytes += 256 + len(key.call)
	if b.bytes > maxProjectionBytes {
		return &Error{Code: "query_budget_exceeded"}
	}
	if old, have := b.judgements[key]; have && !check.supersedes(old) {
		return nil
	}
	if b.judgements == nil {
		b.judgements = map[judgementKey]GoalCheck{}
	}
	b.judgements[key] = check
	return nil
}

// goalCheck is the judgement state of the tool call an activity's rows name.
func (b *Builder) goalCheck(rows []*compactEvidence) *GoalCheck {
	if len(b.judgements) == 0 {
		return nil
	}
	for _, row := range rows {
		r := row.record
		if r.Activity == nil || r.Activity.Kind != "tool" || r.Correlation == nil || r.Correlation.ToolCallID == "" {
			continue
		}
		if check, ok := b.judgements[judgementKey{r.Provider, r.Correlation.ToolCallID}]; ok {
			return &check
		}
	}
	return nil
}
