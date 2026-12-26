package timeline

import (
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// DecisionSummary counts what Catalyst did about a session's actions. A nil
// number was not recorded, which is not the same as 0. One action can be in
// more than one number: an action that led to a question or a correction is
// also a stopped action, unless it was allowed later.
type DecisionSummary struct {
	// Questions are the distinct questions about a held action that were put
	// to the developer. A question that is shown again under the same number is
	// the same question. One that the agent may settle itself, or that only the main
	// agent can ask, counts when the developer answered it.
	Questions *int `json:"questions,omitempty"`
	// Corrected are the distinct problems for which the agent got a safe way
	// to continue and then went on with a different action that changes
	// something or runs a program, with no question about the problem, no
	// question of its own to the developer first, and no release of the held
	// action.
	Corrected *int `json:"corrected,omitempty"`
	// Stopped are the distinct actions that were held and that never ran.
	Stopped *int `json:"stopped,omitempty"`
	// Private is set when a held action was private. Only counts are shown.
	Private bool `json:"private,omitempty"`
}

// The values of Filters.Outcome. Each keeps one activity for each thing that
// the matching number counts, so a list has as many lines as the number says.
const (
	OutcomeAsked     = "asked"
	OutcomeCorrected = "corrected"
	OutcomeStopped   = "stopped"
)

var outcomes = []string{OutcomeAsked, OutcomeCorrected, OutcomeStopped}

// outcomeSets has, for each outcome, the activities that stand for its number.
type outcomeSets map[string]map[string]bool

var holdDigest = regexp.MustCompile(`^[0-9a-f]{32}$`)

// decisionFacts is what the summary needs of one activity.
type decisionFacts struct {
	// exact and action identify the action, with and without the parts of its
	// input that only describe it.
	exact, action string
	acts          bool
	// denied is set when Catalyst denied the action. Without recorded, an
	// older version wrote the record, which does not say what followed.
	denied, recorded bool
	hold             *trace.HoldEvidence
	heldAt           time.Time
}

// readDecisionFacts reads one record, before its detail is dropped.
func readDecisionFacts(r trace.Record) *decisionFacts {
	a := r.Activity
	if a == nil || a.Source != "hook" || a.Kind != "tool" {
		return nil
	}
	if r.Stage == trace.StagePerCall && r.Outcome == "catalyst" {
		f := &decisionFacts{denied: r.Detail["verdict"] == "DENY", recorded: a.Hold != nil && r.Detail["verdict"] == "DENY"}
		if exact, _ := r.Detail["action_digest"].(string); holdDigest.MatchString(exact) {
			f.exact = exact
		}
		if a.Hold != nil {
			f.acts = a.Hold.Acts
			if holdDigest.MatchString(a.Hold.Action) {
				f.action = a.Hold.Action
			}
		}
		return f
	}
	if a.Hold == nil || a.Governance == nil || !a.Governance.Refused || a.Governance.WriteState != "complete" {
		return nil
	}
	h := *a.Hold
	h.Problems = slices.DeleteFunc(slices.Clone(h.Problems), func(id string) bool { return !holdDigest.MatchString(id) })
	return &decisionFacts{hold: &h, heldAt: r.TS}
}

func (f *decisionFacts) merge(next *decisionFacts) {
	if next == nil {
		return
	}
	if f.exact == "" {
		f.exact = next.exact
	}
	if f.action == "" {
		f.action = next.action
	}
	f.acts = f.acts || next.acts
	f.denied, f.recorded = f.denied || next.denied, f.recorded || next.recorded
	if next.hold != nil {
		f.hold, f.heldAt = next.hold, next.heldAt
	}
}

func (f decisionFacts) key() string {
	if f.action != "" {
		return f.action
	}
	return f.exact
}

func (f decisionFacts) asked() string {
	if f.hold == nil {
		return ""
	}
	return f.hold.Asked
}

func (a *Activity) executed() bool {
	return slices.Contains([]string{"succeeded", "failed", "cancelled", "result_received"}, a.Item.Execution)
}

// awaitsApproval reports a hold that the developer answers in the coding
// agent's own prompt or in an approval queue.
func (a *Activity) awaitsApproval() bool {
	return a.Item.Status == "held" && slices.ContainsFunc(a.Item.Governance, func(g trace.GovernanceEvidence) bool { return decisionKind(g.Verdict) == "hold" })
}

func (a *Activity) stopped() bool {
	return a.Item.Status == "blocked" || a.Item.Status == "halted" || a.awaitsApproval() && !a.executed()
}

// wentAhead reports that this attempt was let through.
func (a *Activity) wentAhead() bool {
	switch a.Item.Status {
	case "blocked", "halted", "denied", "conflicting":
		return false
	case "held":
		return a.executed()
	case "allowed":
		return true
	}
	return a.executed() || slices.ContainsFunc(a.Item.Governance, func(g trace.GovernanceEvidence) bool {
		return !g.Refused && slices.Contains([]string{"allow", "warn"}, decisionKind(g.Verdict))
	})
}

func (a *Activity) developerAnswered() bool {
	h := a.Item.HoldOutcome
	return h != nil && h.Decision != nil && h.Decision.Actor == "developer"
}

// olderHold reports a hold whose record does not say what followed.
func (a *Activity) olderHold() bool {
	if a.decision.denied && !a.decision.recorded {
		return true
	}
	return a.decision.hold == nil && !a.decision.recorded && slices.ContainsFunc(a.Item.Governance, func(g trace.GovernanceEvidence) bool {
		return g.Refused && (g.Source == "catalyst" || g.Source == "personal_warn")
	})
}

// asksNatively reports the coding agent's own question to the developer.
func (a *Activity) asksNatively() bool {
	tool := strings.ToLower(a.tool)
	return strings.Contains(tool, "askuserquestion") || strings.Contains(tool, "request_user_input") || strings.Contains(tool, "ask_user")
}

// summarizeDecisions counts over every activity of the session, which arrange
// has put in time order. It returns nil when nothing was held, and when an
// older version recorded a hold.
func summarizeDecisions(activities []Activity) (*DecisionSummary, outcomeSets) {
	var tools []*Activity
	var out DecisionSummary
	held, recorded, unguided := false, false, false
	// ran has both identities of every action that went ahead.
	ran := map[string]bool{}
	for i := range activities {
		a := &activities[i]
		if a.Item.Kind != "tool" || !isLine(a) || a.decision.hold != nil && a.decision.hold.Reply {
			continue
		}
		if a.olderHold() {
			return nil, nil
		}
		tools = append(tools, a)
		f := a.decision
		held = held || a.stopped() || f.denied || f.asked() != ""
		recorded = recorded || f.recorded || f.hold != nil || a.awaitsApproval()
		if h := f.hold; h != nil {
			unguided = unguided || !h.Guided || h.Corrected && len(h.Problems) == 0
			out.Private = out.Private || h.Private
		}
		if a.wentAhead() {
			ran[f.exact], ran[f.action] = true, true
		}
	}
	if !held {
		return nil, nil
	}
	delete(ran, "")
	sets := outcomeSets{}
	add := func(outcome string, a *Activity) {
		if sets[outcome] == nil {
			sets[outcome] = map[string]bool{}
		}
		sets[outcome][a.Item.ID] = true
	}
	count := func(outcome string) *int { n := len(sets[outcome]); return &n }

	askedAbout := map[string]bool{}
	if recorded {
		waiting := map[string]bool{}
		// The number of the last question about each action. A session that
		// starts its numbers again can use one for two actions.
		numbers := map[string]uint64{}
		for _, a := range tools {
			answered, asked := a.developerAnswered(), a.decision.asked()
			if !answered && asked != trace.AskedDeveloper && !a.awaitsApproval() {
				continue
			}
			key := a.decision.key()
			if key == "" {
				key = a.Item.ID
			}
			var number uint64
			if a.decision.hold != nil {
				number = a.decision.hold.Question
			}
			known := numbers[key]
			if number > 0 && known > 0 && number != known || !waiting[key] && (number == 0 || number != known) {
				add(OutcomeAsked, a)
			}
			if number > 0 {
				numbers[key] = number
			}
			waiting[key], askedAbout[key] = !answered, true
		}
		out.Questions = count(OutcomeAsked)
	}
	if recorded && !unguided && slices.ContainsFunc(tools, func(a *Activity) bool { return a.decision.hold != nil }) {
		for _, a := range correctedProblems(tools, ran, askedAbout) {
			add(OutcomeCorrected, a)
		}
		out.Corrected = count(OutcomeCorrected)
	}
	unknown := false
	seen := map[string]bool{}
	for _, a := range tools {
		f := a.decision
		switch {
		case !a.stopped() || ran[f.exact] || ran[f.action] || seen[f.key()]:
		case f.key() == "":
			// Repeats of this action cannot be told apart.
			unknown = true
		default:
			seen[f.key()] = true
			add(OutcomeStopped, a)
		}
	}
	if unknown {
		delete(sets, OutcomeStopped)
	} else {
		out.Stopped = count(OutcomeStopped)
	}
	if out.Questions == nil && out.Corrected == nil && out.Stopped == nil {
		return nil, nil
	}
	return &out, sets
}

// correctedProblems returns the first corrected attempt of each problem that
// the agent got past without the developer. A problem is left out when its
// record cannot show that.
func correctedProblems(tools []*Activity, ran, askedAbout map[string]bool) []*Activity {
	type problem struct {
		first *Activity
		last  time.Time
		out   bool
	}
	problems := map[string]*problem{}
	var order []*problem
	for _, a := range tools {
		if h := a.decision.hold; h != nil && h.Corrected && len(h.Problems) > 0 && problems[h.Problems[0]] == nil {
			p := &problem{first: a, out: a.Item.ThreadID == ""}
			problems[h.Problems[0]], order = p, append(order, p)
		}
	}
	for _, a := range tools {
		f := a.decision
		if f.hold == nil {
			continue
		}
		for _, id := range f.hold.Problems {
			p := problems[id]
			if p == nil {
				continue
			}
			if f.heldAt.After(p.last) {
				p.last = f.heldAt
			}
			p.out = p.out || f.key() == "" || askedAbout[f.key()] || ran[f.exact] || ran[f.action] || f.hold.Asked == trace.AskedMainAgent
		}
	}
	var corrected []*Activity
	for _, p := range order {
		// The agent asked the developer by itself, before or after a later
		// refusal of the same problem.
		p.out = p.out || slices.ContainsFunc(tools, func(a *Activity) bool {
			return a.asksNatively() && a.Item.ThreadID == p.first.Item.ThreadID && a.Item.RecordedAt.After(p.first.Item.RecordedAt) &&
				!a.Item.RecordedAt.After(p.last) && a.wentAhead()
		})
		if p.out {
			continue
		}
		for _, a := range tools {
			// An action that started before the last refusal was not a
			// response to it.
			if a.Item.ThreadID != p.first.Item.ThreadID || !a.Item.RecordedAt.After(p.last) || !a.wentAhead() || a.decision.denied {
				continue
			}
			if a.asksNatively() {
				break // the developer was asked after all
			}
			if a.decision.acts {
				corrected = append(corrected, p.first)
				break
			}
		}
	}
	return corrected
}
