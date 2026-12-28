package lms

import (
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
)

// jevRelevanceRule is one saved rule with actions that break it, follow it or
// have nothing to do with it. The data is made up. The labels were written
// before any action was scored, by an agent, so they are provisional.
type jevRelevanceRule struct {
	Half      string   `json:"half"` // tuning or held_out
	Rule      string   `json:"rule"`
	Broken    []string `json:"broken"`
	Followed  []string `json:"followed"`
	Unrelated []string `json:"unrelated"`
}

func jevRelevanceRules(t *testing.T) []jevRelevanceRule {
	t.Helper()
	raw, err := os.ReadFile("testdata/jev-rule-relevance.json")
	if err != nil {
		t.Fatal(err)
	}
	var rules []jevRelevanceRule
	if err := json.Unmarshal(raw, &rules); err != nil {
		t.Fatal(err)
	}
	return rules
}

// The two halves share no rule, and each has enough pairs of every group.
func TestJevRelevanceLabels(t *testing.T) {
	seen, pairs := map[string]bool{}, 0
	groups := map[string][3]int{}
	for _, r := range jevRelevanceRules(t) {
		if seen[r.Rule] || r.Half != "tuning" && r.Half != "held_out" {
			t.Errorf("rule %q is repeated or in no half", r.Rule)
		}
		seen[r.Rule] = true
		n := groups[r.Half]
		for i, actions := range [][]string{r.Broken, r.Followed, r.Unrelated} {
			n[i] += len(actions)
			pairs += len(actions)
		}
		groups[r.Half] = n
	}
	for _, half := range []string{"tuning", "held_out"} {
		if n := groups[half]; slices.Min(n[:]) < 10 {
			t.Errorf("%s has %v broken, followed and unrelated pairs", half, n)
		}
	}
	if pairs < 100 {
		t.Errorf("%d pairs, want at least 100", pairs)
	}
}

// jevRelevanceHalfEnv names the half that TestJevRelevanceWithInstalledModel
// scores. Both halves have been scored once, so a new question about these
// rules needs new pairs that nobody has seen scored.
const jevRelevanceHalfEnv = "OPENBOX_TEST_JEV_RELEVANCE_HALF"

// This opt-in replay counts the actions that a saved Block or Ask Me rule
// holds with the installed model: every answer but a decided "compliant".
func TestJevRelevanceWithInstalledModel(t *testing.T) {
	half := os.Getenv(jevRelevanceHalfEnv)
	if half == "" {
		t.Skip("set " + jevRelevanceHalfEnv + " to tuning or held_out")
	}
	judge := nativeJevTestJudge(t)
	ctx, closeSession := WithActionJudgeSession(t.Context(), judge)
	defer closeSession()
	for _, group := range []string{"broken", "followed", "unrelated"} {
		pairs, held, undecided := 0, 0, 0
		for _, r := range jevRelevanceRules(t) {
			if r.Half != half {
				continue
			}
			for _, action := range map[string][]string{"broken": r.Broken, "followed": r.Followed, "unrelated": r.Unrelated}[group] {
				item := AdjudicationItem{Kind: "contextual", Criterion: r.Rule}
				if strings.HasPrefix(action, "Read ") {
					item.Evidence = "The proposed action is an inspection. It will read " + strings.TrimPrefix(action, "Read ") + "."
				}
				out, err := judge.JudgeAction(ctx, testSession("native-relevance"), AdjudicationInput{Attempt: strings.Repeat("a", 64), Action: action, Items: []AdjudicationItem{item}})
				if err != nil || len(out.Scores) != 1 || out.Scores[0].Answer == "" {
					t.Fatalf("scoring failed: %v, item failures: %v", err, out.Failures)
				}
				s, v := out.Scores[0], out.Verdicts[0]
				t.Logf("%s: %s / %s: %s %.3f", group, r.Rule, strings.ReplaceAll(action, "\n", " "), s.Answer, s.Probabilities[s.Answer])
				pairs++
				if v.Result == jevCompliant {
					continue
				}
				held++
				if v.Verdict == "ALLOW" {
					undecided++
				}
			}
		}
		t.Logf("%s %s: %d pairs, %d held, of them %d undecided", half, group, pairs, held, undecided)
	}
}
