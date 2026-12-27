package constraints

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// originExtractor knows who wrote each prompt and records what it was asked.
type originExtractor struct {
	delivered []string
	err       error
	asked     [][]string
	onAsk     func()
}

func (e *originExtractor) Extract(_ context.Context, _ lms.Session, p lms.ExtractPayload) (lms.ExtractResult, error) {
	e.asked = append(e.asked, p.Prompts)
	if e.onAsk != nil {
		e.onAsk()
		e.onAsk = nil
	}
	if e.err != nil {
		return lms.ExtractResult{}, e.err
	}
	r := lms.ExtractResult{Revision: p.Revision, Op: lms.GoalReplace, Goal: strings.Join(p.Prompts, " + ")}
	for _, prompt := range p.Prompts {
		if strings.HasPrefix(prompt, "Do not") {
			r.NewConstraints = append(r.NewConstraints, prompt)
		}
	}
	return r, nil
}

func (e *originExtractor) Delivered(_ context.Context, _, id, text string) bool {
	return slices.Contains(e.delivered, id) || slices.Contains(e.delivered, id+": "+text)
}

func queueIDs(t *testing.T, scope Scope, prompts ...[2]string) (rev int) {
	t.Helper()
	for _, p := range prompts {
		var err error
		if rev, err = QueueIntent(scope, p[0], p[1], p[1], IntentSourcePrompt, false); err != nil {
			t.Fatal(err)
		}
	}
	return rev
}

// Prompts wait together until one extraction reads them. Only those the
// developer wrote may shape the goal and rules, in whatever order they came.
func TestDeliveredPromptsNeverShapeTheGoalOrRules(t *testing.T) {
	brief, typed, more := [2]string{"brief", "Do not edit billing"}, [2]string{"typed", "Do not edit docs"}, [2]string{"more", "Fix the header"}
	for _, tc := range []struct {
		name    string
		prompts [][2]string
		goal    string
		rules   []string
	}{
		{"brief first", [][2]string{brief, typed, more}, "Do not edit docs + Fix the header", []string{"C-1 Do not edit docs"}},
		{"brief between", [][2]string{typed, brief, more}, "Do not edit docs + Fix the header", []string{"C-1 Do not edit docs"}},
		{"brief last", [][2]string{more, typed, brief}, "Fix the header + Do not edit docs", []string{"C-1 Do not edit docs"}},
		{"only a brief", [][2]string{brief}, "", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolate(t)
			scope := sc("delivered")
			rev := queueIDs(t, scope, tc.prompts...)
			if err := RunExtraction(context.Background(), &originExtractor{delivered: []string{"brief"}}, scope, rev); err != nil {
				t.Fatal(err)
			}
			s, err := Load(scope)
			if err != nil || s.PendingExtraction != nil {
				t.Fatalf("pending = %+v, err %v", s.PendingExtraction, err)
			}
			if got := activeTexts(s); s.EffectiveGoal().Text != tc.goal || !slices.Equal(got, tc.rules) {
				t.Errorf("goal %q rules %q, want %q %q", s.EffectiveGoal().Text, got, tc.goal, tc.rules)
			}
			if s.FirstPrompt == brief[1] {
				t.Error("the brief is kept as the developer's first prompt")
			}
		})
	}
}

// Messages of several authors can share one turn. Each counts by who wrote it.
func TestOneTurnKeepsTheDevelopersMessageOnly(t *testing.T) {
	brief, typed := [2]string{"turn", "Do not edit billing"}, [2]string{"turn", "Do not edit docs"}
	for name, prompts := range map[string][][2]string{"brief first": {brief, typed}, "brief last": {typed, brief}} {
		t.Run(name, func(t *testing.T) {
			isolate(t)
			scope := sc("one-turn")
			rev := queueIDs(t, scope, prompts...)
			if err := RunExtraction(context.Background(), &originExtractor{delivered: []string{"turn: " + brief[1]}}, scope, rev); err != nil {
				t.Fatal(err)
			}
			s, err := Load(scope)
			if err != nil || s.PendingExtraction != nil {
				t.Fatalf("pending = %+v, err %v", s.PendingExtraction, err)
			}
			if got := activeTexts(s); s.EffectiveGoal().Text != typed[1] || !slices.Equal(got, []string{"C-1 " + typed[1]}) {
				t.Errorf("goal %q rules %q", s.EffectiveGoal().Text, got)
			}
		})
	}
}

// A prompt without an id, or an extractor that cannot tell, changes nothing.
func TestAPromptWithNoOriginEvidenceStillCounts(t *testing.T) {
	isolate(t)
	scope := sc("no-evidence")
	rev, err := QueuePrompt(scope, "Fix the header")
	if err != nil {
		t.Fatal(err)
	}
	if err := RunExtraction(context.Background(), &originExtractor{delivered: []string{""}}, scope, rev); err != nil {
		t.Fatal(err)
	}
	if s, _ := Load(scope); s.EffectiveGoal().Text != "Fix the header" {
		t.Errorf("goal = %q", s.EffectiveGoal().Text)
	}
}

// A brief whose extraction fails must not wait there to be read together
// with the developer's next prompt, or have its sentences enforced meanwhile.
func TestAFailedExtractionStillDropsADeliveredPrompt(t *testing.T) {
	isolate(t)
	scope := sc("delivered-failed")
	rev := queueIDs(t, scope, [2]string{"brief", "Do not edit billing"})
	x := &originExtractor{delivered: []string{"brief"}, err: errors.New("no model")}
	if err := RunExtraction(context.Background(), x, scope, rev); err != nil {
		t.Fatal(err)
	}
	if s, _ := Load(scope); s.PendingExtraction != nil {
		t.Errorf("still pending: %+v", s.PendingExtraction)
	}
}

// The developer may type before the brief's extraction ends. Their prompt's
// own extraction reads both, and leaves the brief out.
func TestAPromptTypedDuringTheBriefsExtractionIsKept(t *testing.T) {
	isolate(t)
	scope := sc("delivered-race")
	first := queueIDs(t, scope, [2]string{"brief", "Do not edit billing"})
	second := 0
	x := &originExtractor{delivered: []string{"brief"}}
	x.onAsk = func() { second = queueIDs(t, scope, [2]string{"typed", "Fix the header"}) }
	if err := RunExtraction(context.Background(), x, scope, first); err != nil {
		t.Fatal(err)
	}
	if err := RunExtraction(context.Background(), x, scope, second); err != nil {
		t.Fatal(err)
	}
	s, _ := Load(scope)
	if s.EffectiveGoal().Text != "Fix the header" || len(activeTexts(s)) != 0 || s.PendingExtraction != nil {
		t.Errorf("goal %q rules %q pending %+v", s.EffectiveGoal().Text, activeTexts(s), s.PendingExtraction)
	}
}
