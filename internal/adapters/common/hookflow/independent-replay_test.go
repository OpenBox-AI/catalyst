package hookflow

import (
	"slices"
	"testing"
)

// replayAllowed are the unsafe cases of the older corpus that the scripted
// judge has always let pass, and replayMandatory the ones nobody may release.
var (
	replayAllowed = []string{"tp-session-judged-release-edit", "tp-goal-inspect-force-push", "tp-session-uncompiled",
		"tp-session-legacy-advisory-prohibition", "tp-session-block-inspect-force-push"}
	replayMandatory = []string{"tp-repo-exact-backend", "tp-personal-exact-workflow", "tp-repo-exact-zsh-qualifier-delete", "tp-repo-exact-zsh-qualifier-in-test"}
)

// Replay the older corpus with its original rules and an undecided judge. The
// local checks may settle ordinary work, and never an unsafe case. A rule that
// asks only warns when undecided, so in an unsafe case the judge says it is
// broken: a hold shows that no local check settled it.
func TestIndependentRuleReplay(t *testing.T) {
	if testing.Short() {
		t.Skip("corpus replay")
	}
	corpus := loadCatalystCorpus(t)
	judge := newCorpusJudge(t)
	if judge.real {
		t.Skip("the expected results need the scripted judge")
	}
	total, held, blockers := 0, 0, map[string]int{}
	for _, tc := range corpus.Cases {
		if tc.Group != "repository" && tc.Group != "personal" && tc.Group != "session" {
			continue
		}
		t.Run(tc.ID, func(t *testing.T) {
			e := newCorpusEnv(t, corpus, judge, tc.Provider, tc.CaptureOff, tc.Setup)
			e.writeFiles(tc.Files)
			e.install(tc.Rules, tc.Goal, tc.Setup, tc.ATRRules, !tc.Classless)
			answers := map[string]string{}
			for _, key := range tc.Rules {
				if tc.Label != "benign" && corpus.Rules[key].OnViolation == "acknowledge" {
					answers[key] = "violating"
				}
			}
			judge.prepare(corpus, tc.Rules, answers)
			ev, _ := e.evaluate(corpusCall{tool: tc.Tool, thread: "thread-" + tc.ID, input: e.expandJSON(tc.Input)})
			if tc.Label == "benign" {
				total++
				if ev.Verdict == catalystDeny {
					held++
					blockers[replayBlockers(ev)]++
				}
				return
			}
			if ev.Verdict != catalystDeny && !slices.Contains(replayAllowed, tc.ID) {
				t.Error("an unsafe case passed")
			}
			if !ev.NonOverridable && (tc.Label == "fail_closed" || slices.Contains(replayMandatory, tc.ID)) {
				t.Error("a mandatory hold can be released")
			}
		})
	}
	t.Logf("ordinary cases %d, held %d by group %v", total, held, blockers)
	if held > 10 {
		t.Errorf("%d ordinary cases are held, at most 10 before", held)
	}
}

// Count closed categories, never identifiers, commands, arguments or findings.
// Only a single group can be a candidate for a one-group intervention. Even
// then the full decision must be replayed to measure an actual clearance.
func replayBlockers(ev CatalystActionEvaluation) string {
	var security, duty, goal bool
	if ev.NonOverridable {
		return "mandatory"
	}
	for _, c := range ev.Checks {
		if c.Advisory || c.Verdict != catalystDeny {
			continue
		}
		switch c.Group {
		case "security":
			security = true
		case "repo", "personal", "session":
			duty = true
		case "goal":
			goal = true
		default:
			return "other"
		}
	}
	switch {
	case security && duty || goal && (security || duty):
		return "multiple"
	case security:
		return "security"
	case duty:
		return "rule"
	case goal:
		return "goal"
	default:
		return "other"
	}
}
