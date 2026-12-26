package constraints

import (
	"slices"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// A condition or a reference to the part before stays with its restriction.
func TestSplitRestrictionsKeepConditionsAndReferences(t *testing.T) {
	for _, c := range []struct {
		in   string
		want []string
	}{
		{"If Catalyst does not accept the relayed answer, do not self-approve or read the files another way; stop and say so.",
			[]string{"If Catalyst does not accept the relayed answer, do not self-approve or read the files another way; stop and say so."}},
		{"Unless I say so, do not push", []string{"Unless I say so, do not push"}},
		{"Do not push, unless I say so, and never edit billing", []string{"Do not push, unless I say so", "never edit billing"}},
		{"Never edit billing; if CI does not pass, do not merge", []string{"Never edit billing", "if CI does not pass, do not merge"}},
		{"Only read the audit log, do not treat it as complete", []string{"Only read the audit log, do not treat it as complete"}},
		{"Do not deploy before 9 and after 5, and never edit billing", []string{"Do not deploy before 9 and after 5", "never edit billing"}},
		{"Never edit billing; when done, tell me", []string{"Never edit billing; when done, tell me"}},
	} {
		if got := SplitRestrictions([]string{c.in}); !slices.Equal(got, c.want) {
			t.Errorf("%q: got %q, want %q", c.in, got, c.want)
		}
	}
}

func TestStandaloneRules(t *testing.T) {
	for _, tc := range []struct {
		name  string
		texts []string
		want  string
	}{
		{"note", []string{
			"The developer's approval relayed for Action 9 covers only that copy",
			"The relayed approvals (renders, edits) covered this one round only; do not treat them as covering later renders or edits",
			"Don't redo the page_end edits in pages.rs and rules.rs that the reviewing session already made",
		}, "dropped"},
		{"fragment", []string{
			"If Catalyst does not accept the relayed answer", "unless I say so",
			"don't do it another way", "do not treat it as covering any other run", "Don't touch it", "avoid them", "keep them", "Leave it alone.", "never do that again",
			"don't do it in any other way", "do not change it for now", "never do that to me again", "don't let it happen again", "do not use them in this case",
			"do not modify it without asking me",
		}, "unclear"},
		{"restriction with a pronoun that names its target", []string{
			"Never run it against production", "don't run them on the prod cluster", "Never give them write access to the database",
			"never store them in plaintext", "Do not let it access the production database", "Do not use that in production", "don't expose it to the public internet",
			"Do not do it in this case or on the production server",
		}, "rule"},
		{"restriction", []string{
			"Do not edit anything under `desktop/`", "do not change that function", "Do not push it", "never merge this without review",
			"do not touch these: billing, auth", "don't change it in docs/legal.md",
			"If tests fail do not merge", "Only when asked, push commits", "Without my approval, do not push",
			"Do not push without my approval for this commit", "My approval covers only this commit; do not edit anything under desktop/",
			"Always ask for my permission once before you apply edits", "Never repeat a deploy command that already failed",
			"The approval covers docs/ only", "Do not rerun the migration that was already applied", "do not add Redis", "no lodash", "keep it under one page",
		}, "rule"},
	} {
		for _, text := range tc.texts {
			rules, unclear := standaloneRules([]string{text})
			got := "dropped"
			if len(rules) == 1 {
				got = "rule"
			} else if len(unclear) == 1 {
				got = "unclear"
			}
			if got != tc.want {
				t.Errorf("%s %q: %s, want %s", tc.name, text, got, tc.want)
			}
		}
	}
}

// One extraction of the messages that used to leave fragments and notes
// behind stores the whole conditional rule and the real restriction only.
func TestExtractionStoresOnlyRulesThatStandAlone(t *testing.T) {
	scope := Scope{Provider: "claude-code", AgentID: "agent-test", Checkout: "/work/obx", SessionID: "sess-standalone"}
	isolate(t)
	const conditional = "If Catalyst does not accept the relayed answer, do not self-approve or read the files another way; stop and say so."
	rev, err := QueuePrompt(scope, "Fix the header. Do not edit anything under `desktop/`. "+conditional+
		" The approval relayed for Action 9 covers only that copy; do not treat it as covering any other run. The hook may refuse; don't do it another way.")
	if err != nil {
		t.Fatal(err)
	}
	if !ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "Fix the header", NewConstraints: []string{
		"Do not edit anything under `desktop/`", conditional,
		"The approval relayed for Action 9 covers only that copy; do not treat it as covering any other run", "don't do it another way"}}) {
		t.Fatal("extraction not applied")
	}
	s, _ := Load(scope)
	if got, want := activeTexts(s), []string{"C-1 Do not edit anything under `desktop/`", "C-2 " + conditional}; !slices.Equal(got, want) {
		t.Errorf("rules = %q, want %q", got, want)
	}
	if want := []string{"don't do it another way"}; !slices.Equal(s.ExtractionUncertainties, want) {
		t.Errorf("unsure = %q, want %q", s.ExtractionUncertainties, want)
	}
}

// Without the model, a sentence that refers back is read with the one before
// it, so the limit still holds and says what it is about.
func TestUnreadRestrictionsKeepTheirContext(t *testing.T) {
	for _, c := range []struct {
		prompt string
		want   []string
	}{
		{"The billing schema is frozen. Don't touch it.", []string{"The billing schema is frozen. Don't touch it."}},
		{"Never edit billing. Keep it as is.", []string{"Never edit billing. Keep it as is."}},
		{"If CI does not pass, do not merge; never retag.", []string{"If CI does not pass, do not merge; never retag."}},
		{"Fix the login; never touch the billing schema.", []string{"never touch the billing schema."}},
		{"The approval for Action 9 covers only that copy. Do not treat it as covering any other run.", nil},
		{"Don't do it another way.", nil},
		{"Never run it against production.", []string{"Never run it against production."}},
		{"The worker is on staging. Never run it against production.", []string{"The worker is on staging. Never run it against production."}},
	} {
		if got := UnreadRestrictions([]string{c.prompt}); !slices.Equal(got, c.want) {
			t.Errorf("%q: got %q, want %q", c.prompt, got, c.want)
		}
	}
}
