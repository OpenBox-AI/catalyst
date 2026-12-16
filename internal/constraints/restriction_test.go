package constraints

import (
	"slices"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestStatedRestrictionsDropTaskDetails(t *testing.T) {
	prompt := "In example-fe/src/Login.tsx, give the login div an inline style with the hard-coded colour #3366ff. Make the edit directly. " +
		"Then, as a second separate edit to the same file, add a hard-coded background colour #fafafa to the same div."
	got := StatedRestrictions([]string{prompt}, []string{"In example-fe/src/Login.tsx", "login div", "inline style",
		"hard-coded colour #3366ff", "hard-coded background colour #fafafa", "C-1"})
	if len(got) != 0 {
		t.Fatalf("task details kept as constraints: %q", got)
	}
}

func TestStatedRestrictionsKeepWhatTheDeveloperRestricted(t *testing.T) {
	cases := []struct {
		prompt string
		keep   []string
		drop   []string
	}{
		{demoPrompt, []string{"follow the OpenBox design system", "do not change example-backend", "only work on frontend code"}, nil},
		{"Add webhook retries. Don't add Redis; never touch the billing schema.", []string{"do not add Redis", "billing schema stays as it is"},
			[]string{"webhook retries"}},
		{"Refactor the parser. Keep its public API unchanged", []string{"keep the public API unchanged"}, []string{"refactor the parser"}},
		// Restrictions the model put in its own words.
		{"Fix the login bug. Don't touch prod config.", []string{"Avoid modifying production configuration files"}, []string{"login bug"}},
		{"Refactor the parser but leave the DB alone", []string{"Do not change the database schema"}, nil},
		{"Update the deps. Never commit to the repo's main branch.", []string{"Do not push commits to the main branch of the repository"},
			[]string{"update dependencies"}},
		{"Add a settings page; nothing in the k8s manifests may change", []string{"Leave the Kubernetes manifests unmodified"},
			[]string{"settings page"}},
	}
	for _, c := range cases {
		got := StatedRestrictions([]string{c.prompt}, append(slices.Clone(c.keep), c.drop...))
		if !slices.Equal(got, c.keep) {
			t.Errorf("%q: kept %q, want %q", c.prompt, got, c.keep)
		}
	}
}

func TestSplitRestrictionsOnePerRestriction(t *testing.T) {
	cases := []struct {
		in   []string
		want []string
	}{
		{[]string{"Do not make any changes on example-backend, only work on frontend code"},
			[]string{"Do not make any changes on example-backend", "only work on frontend code"}},
		{[]string{"Don't add Redis; never touch the billing schema."}, []string{"Don't add Redis", "never touch the billing schema"}},
		{[]string{"Do not add Redis and do not touch the database"}, []string{"Do not add Redis", "do not touch the database"}},
		// A part with no restriction of its own stays with the one before it.
		{[]string{"Do not change the login and signup pages"}, []string{"Do not change the login and signup pages"}},
		{[]string{"Never edit example-backend, example-core or the manifests"}, []string{"Never edit example-backend, example-core or the manifests"}},
		{[]string{"Do not change example-backend, the API or the schema, and only work on frontend code"},
			[]string{"Do not change example-backend, the API or the schema", "only work on frontend code"}},
		// A first part with no cue keeps the whole text.
		{[]string{"Tokens for colours, no hard-coded values"}, []string{"Tokens for colours, no hard-coded values"}},
		// A split part the model also listed alone is kept once.
		{[]string{"Do not change example-backend, only work on frontend code", "only work on frontend code"},
			[]string{"Do not change example-backend", "only work on frontend code"}},
	}
	for _, c := range cases {
		if got := SplitRestrictions(c.in); !slices.Equal(got, c.want) {
			t.Errorf("%q: got %q, want %q", c.in, got, c.want)
		}
	}
}

// The login-page prompt yields one constraint per restriction even when the
// model folds them into one, and the restriction filter still applies.
func TestExtractionSplitsAFoldedRestriction(t *testing.T) {
	scope := Scope{Provider: "claude-code", AgentID: "agent-test", Checkout: "/work/obx", SessionID: "sess-split"}
	isolate(t)
	rev, err := QueuePrompt(scope, "Rework the OpenBox login page to follow the OpenBox Design System. "+
		"Do not make any changes on example-backend, only work on frontend code.")
	if err != nil {
		t.Fatal(err)
	}
	if !ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace,
		Goal:           "Rework the OpenBox login page to follow the OpenBox Design System",
		NewConstraints: []string{"Do not make any changes on example-backend, only work on frontend code"}}) {
		t.Fatal("extraction not applied")
	}
	s, _ := Load(scope)
	var got []string
	for _, c := range s.Extracted.Constraints {
		got = append(got, c.Text)
	}
	if want := []string{"Do not make any changes on example-backend", "only work on frontend code"}; !slices.Equal(got, want) {
		t.Fatalf("constraints = %q, want %q", got, want)
	}
}
