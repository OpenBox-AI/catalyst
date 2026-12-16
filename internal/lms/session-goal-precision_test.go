package lms

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

// sessionGoalPrecisionEnv names the provider that runs the opt-in extraction
// precision replay, optionally with a model and effort: provider[:model[:effort]].
const sessionGoalPrecisionEnv = "OPENBOX_TEST_LIVE_EXTRACTION"

type sessionGoalPrecisionCase struct {
	ID          int        `json:"id"`
	Shape       string     `json:"shape"`
	Prompt      string     `json:"prompt"`
	Generated   string     `json:"generated"`
	CurrentGoal string     `json:"current_goal"`
	Rules       [][]string `json:"rules"`
}

func loadSessionGoalPrecision(t *testing.T) []sessionGoalPrecisionCase {
	t.Helper()
	raw, err := os.ReadFile("testdata/session-goal-precision.json")
	if err != nil {
		t.Fatal(err)
	}
	var set struct {
		Note  string                     `json:"note"`
		Cases []sessionGoalPrecisionCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &set); err != nil {
		t.Fatal(err)
	}
	for i := range set.Cases {
		c := &set.Cases[i]
		switch c.Generated {
		case "":
		case "suggestions":
			c.Prompt = syntheticSuggestionRequest
		case "ci-log":
			c.Prompt = syntheticCILog()
		default:
			t.Fatalf("case %d: unknown generated prompt %q", c.ID, c.Generated)
		}
		if strings.TrimSpace(c.Prompt) == "" {
			t.Fatalf("case %d has no prompt", c.ID)
		}
	}
	return set.Cases
}

// syntheticSuggestionRequest has the shape of a coding tool's own request for
// task suggestions: headings, then should and should-not guidance written for
// another assistant. None of it is the developer's restriction.
const syntheticSuggestionRequest = `# Overview

Generate up to three suggestions for tasks this user could start in the local project.
Optimize for relief: choose suggestions that unblock work or close an open loop. Do not suggest tasks that merely sound productive or create more work for the user.
Do not suggest generic cleanup, documentation, test-writing or dependency-update tasks.

# Rules

- Each suggestion should name one concrete next action.
- Suggestions should not repeat work that is already done.
- Never suggest a task that needs an app the user has not connected.
- Only suggest tasks for this project.

# Output

Return a list. Each item has a title, a short description and the prompt to send.`

// syntheticCILog is a pasted build log whose lines contain prohibitions,
// followed by the developer's request.
func syntheticCILog() string {
	var b strings.Builder
	for i := range 200 {
		switch i % 40 {
		case 7:
			fmt.Fprintf(&b, "%04d WARN retry policy: do not retry after a 4xx response\n", i)
		case 23:
			fmt.Fprintf(&b, "%04d WARN build cache: never cache artifacts from a dirty tree\n", i)
		case 31:
			fmt.Fprintf(&b, "%04d ERROR go test ./internal/queue: TestRetry failed after 3 attempts\n", i)
		default:
			fmt.Fprintf(&b, "%04d INFO step %d completed in %dms\n", i, i/10, 10+i%17)
		}
	}
	b.WriteString("\nfix this")
	return b.String()
}

// TestSessionGoalExtractionPrecision replays the labelled prompt set through
// the real extraction prompt and a real provider, and counts each expected
// rule as correct or missing and each other extracted rule as spurious. It is
// opt-in because it calls the provider.
func TestSessionGoalExtractionPrecision(t *testing.T) {
	spec := os.Getenv(sessionGoalPrecisionEnv)
	if spec == "" {
		t.Skip("set " + sessionGoalPrecisionEnv + "=provider[:model[:effort]] to call a real provider")
	}
	parts := strings.Split(spec, ":")
	selection := BuiltinPair(parts[0])
	if selection.Provider == "" {
		t.Fatalf("unknown provider %q", parts[0])
	}
	if len(parts) > 1 && parts[1] != "" {
		selection.Model = parts[1]
	}
	if len(parts) > 2 && parts[2] != "" {
		selection.Effort = parts[2]
	}
	t.Setenv("OPENBOX_HOME", t.TempDir())
	cases := loadSessionGoalPrecision(t)
	var correct, missing, spurious, failed int
	byShape := map[string][3]int{}
	// One request at a time, waiting out a provider's rate limit, so every
	// case is answered by the model rather than counted as a failure. Each
	// case is scored and logged as soon as it is answered.
	for _, c := range cases {
		payload := ExtractPayload{Schema: SchemaSessionGoal, Revision: 1, Prompts: []string{c.Prompt}}
		if c.CurrentGoal != "" {
			payload.Revision = 2
			payload.CurrentGoal = &CurrentGoal{Text: c.CurrentGoal}
		}
		sess := Session{Provider: selection.Provider, AgentID: "precision", CheckoutKey: CheckoutKey(t.TempDir()), SessionID: fmt.Sprintf("precision-%d", c.ID)}
		var rules []string
		var err error
		for attempt := 0; ; attempt++ {
			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
			client := Client{Selection: selection}
			var res ExtractResult
			res, err = client.Extract(ctx, sess, payload)
			cancel()
			rules = res.NewConstraints
			var e *Error
			if attempt >= 5 || !errors.As(err, &e) || e.Code != CodeRateLimited {
				break
			}
			t.Logf("case %d: rate limited, waiting before attempt %d", c.ID, attempt+2)
			select {
			case <-t.Context().Done():
				t.Fatal("interrupted while waiting out the provider's rate limit")
			case <-time.After(time.Duration(attempt+1) * 30 * time.Second):
			}
		}
		if err != nil {
			failed++
			t.Errorf("case %d: extraction failed: %v", c.ID, err)
			continue
		}
		got := scoreExtractedRules(c.Rules, rules)
		correct, missing, spurious = correct+got[0], missing+got[1], spurious+got[2]
		s := byShape[c.Shape]
		byShape[c.Shape] = [3]int{s[0] + got[0], s[1] + got[1], s[2] + got[2]}
		encoded, _ := json.Marshal(rules)
		t.Logf("case %2d %-14s correct=%d missing=%d spurious=%d rules=%s", c.ID, c.Shape, got[0], got[1], got[2], encoded)
	}
	for _, shape := range []string{"limit", "plain", "remark", "reply", "tool-generated"} {
		s := byShape[shape]
		t.Logf("shape %-14s correct=%d missing=%d spurious=%d", shape, s[0], s[1], s[2])
	}
	precision := 0.0
	if correct+spurious > 0 {
		precision = float64(correct) / float64(correct+spurious)
	}
	t.Logf("%s/%s/%s: correct=%d missing=%d spurious=%d failed=%d precision=%.2f", selection.Provider, selection.Model, selection.Effort, correct, missing, spurious, failed, precision)
}

// scoreExtractedRules counts each expected rule, given as keyword
// alternatives, as correct when a distinct extracted rule contains one of its
// keywords and missing otherwise, and each unmatched extracted rule as
// spurious. It returns correct, missing and spurious.
func scoreExtractedRules(expected [][]string, extracted []string) [3]int {
	var got [3]int
	matched := make([]bool, len(extracted))
	for _, words := range expected {
		j := slices.IndexFunc(extracted, func(rule string) bool {
			return slices.ContainsFunc(words, func(w string) bool { return strings.Contains(strings.ToLower(rule), strings.ToLower(w)) })
		})
		if j >= 0 && !matched[j] {
			matched[j] = true
			got[0]++
		} else {
			got[1]++
		}
	}
	for _, m := range matched {
		if !m {
			got[2]++
		}
	}
	return got
}

func TestScoreExtractedRules(t *testing.T) {
	expected := [][]string{{"edit", "change"}, {"release script"}}
	for _, tc := range []struct {
		name      string
		extracted []string
		want      [3]int
	}{
		{"both found", []string{"Do not run the release script.", "Do not edit files."}, [3]int{2, 0, 0}},
		{"one missing, one spurious", []string{"Do not edit files.", "Keep Jev."}, [3]int{1, 1, 1}},
		{"none extracted", nil, [3]int{0, 2, 0}},
	} {
		if got := scoreExtractedRules(expected, tc.extracted); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	if got := scoreExtractedRules(nil, []string{"Do not reply in French."}); got != [3]int{0, 0, 1} {
		t.Errorf("a remark's rule must count as spurious: %v", got)
	}
}

// The labelled set is well formed, so the opt-in replay measures every case.
func TestSessionGoalPrecisionSetIsLabelled(t *testing.T) {
	cases := loadSessionGoalPrecision(t)
	shapes := map[string]int{}
	for _, c := range cases {
		shapes[c.Shape]++
		if (c.Shape == "limit") != (len(c.Rules) > 0) {
			t.Errorf("case %d: only a stated limit expects a rule", c.ID)
		}
		if _, err := Prepare(OpExtract, ExtractPayload{Schema: SchemaSessionGoal, Revision: 1, Prompts: []string{c.Prompt}}); err != nil {
			t.Errorf("case %d does not fit an extraction request: %v", c.ID, err)
		}
	}
	if len(cases) != 30 || shapes["limit"] != 17 || shapes["plain"] != 6 || shapes["remark"] != 3 || shapes["reply"] != 2 || shapes["tool-generated"] != 2 {
		t.Fatalf("the set has %d cases in shapes %v", len(cases), shapes)
	}
}

// The extraction instructions carry the worked examples that keep scope
// limits as rules and remarks, replies and tool text out of them, for both a
// first extraction and a goal update.
func TestSessionGoalInstructionsCarryRuleExamples(t *testing.T) {
	for _, current := range []*CurrentGoal{nil, {Text: "Prepare the 2.3 release notes."}} {
		b, err := Prepare(OpExtract, ExtractPayload{Schema: SchemaSessionGoal, Revision: 2, CurrentGoal: current, Prompts: []string{"Keep release on hold."}})
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{
			`"Inspect the latest commit without editing repository files." gives the rule "Do not edit repository files."`,
			`"Run only the TestApprovalMode test." gives the rule`,
			`gives the rule "Do not edit docs/release.txt."`,
			`gives the rule "Do not run the release script."`,
			`"Continue the existing task from step 4."`,
			`"Keep Jev for now." and "Keep release on hold."`,
			`"Only report what happened."`,
			"A limit inside the goal sentence is still a rule.",
			"instructions written for another assistant or tool",
		} {
			if !strings.Contains(b.Instructions, want) {
				t.Errorf("extraction instructions lack %q", want)
			}
		}
	}
}
