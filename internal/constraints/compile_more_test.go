package constraints

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// Extra tests outside the Verify patterns.

func TestDesignSystemYAMLOverridesTheme(t *testing.T) {
	root, canon := buildTree(t, map[string]string{
		"package.json":     `{"dependencies":{"svelte":"5"}}`,
		"src/theme.css":    "@theme { --c: #abcdef; }\n",
		"tokens/brand.css": ":root {\n  --brand: #FF5A1F;\n  --gap: 12px;\n}\n",
		".openbox/design-system.yaml": "# OpenBox design system\n" +
			"token_files:\n  - tokens/brand.css\n" +
			"allow_values: [\"#000\", '16px']\n" +
			"files:\n  - src/**/*.{svelte,css}  # components\n",
	}, nil)
	c := buildCheck(lms.ConstraintCheckResult{Kind: lms.CheckKindDesignTokens}, root)
	if c.Kind != KindDesignTokens || c.Allowlist == nil {
		t.Fatalf("check = %+v", c)
	}
	a := c.Allowlist
	if !slices.Equal(a.Sources, []string{filepath.Join(canon, ".openbox", "design-system.yaml"), filepath.Join(canon, "tokens", "brand.css")}) {
		t.Errorf("sources = %v", a.Sources)
	}
	if !slices.Equal(a.Values, []string{"#000000", "#ff5a1f", "12px", "16px"}) {
		t.Errorf("values = %v (the @theme block must not be read when the yaml exists)", a.Values)
	}
	if !slices.Equal(a.Files, []string{filepath.Join(canon, "src") + "/**/*.{svelte,css}"}) {
		t.Errorf("files = %v", a.Files)
	}
}

func TestResolveTargetForms(t *testing.T) {
	root, canon := workspace(t)
	cases := []struct {
		name string
		want []string
	}{
		{"example-backend", []string{filepath.Join(canon, "example-backend")}},
		{"Example-Backend", []string{filepath.Join(canon, "example-backend")}},
		{"the backend", []string{filepath.Join(canon, "example-backend")}},
		{"example backend repo", []string{filepath.Join(canon, "example-backend")}},
		{"example-backend/src", []string{filepath.Join(canon, "example-backend", "src")}},
		{"frontend", []string{filepath.Join(canon, "example-fe")}},
		{"front-end code", []string{filepath.Join(canon, "example-fe")}},
		{"example", nil},
		{"payments", nil},
		{"", nil},
		{"../../etc", nil},
	}
	for _, c := range cases {
		if got := resolveTarget(root, c.name); !slices.Equal(got, c.want) {
			t.Errorf("resolveTarget(%q) = %v, want %v", c.name, got, c.want)
		}
	}
	// Inside a frontend repo, "frontend" is its src/ directory; a sibling
	// repo resolves by name.
	fe := filepath.Join(root, "example-fe")
	if got := resolveTarget(fe, "frontend"); !slices.Equal(got, []string{filepath.Join(canon, "example-fe", "src")}) {
		t.Errorf("frontend inside example-fe = %v", got)
	}
	if got := resolveTarget(fe, "example-backend"); !slices.Equal(got, []string{filepath.Join(canon, "example-backend")}) {
		t.Errorf("sibling repo = %v", got)
	}
}

func TestCompileHelperFailureLeavesPending(t *testing.T) {
	isolate(t)
	root, _ := workspace(t)
	client, _ := startFakeLMS(t, nil) // every request: unparseable
	sid := "sess-f"
	if _, err := Update(scopeIn(root, sid), func(s *State) error {
		AddConstraint(s, "do not change example-backend", SourceCLI)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	// An invalid answer leaves the rule pending.
	if err := compilePendingTyped(t.Context(), client, sc(sid)); err == nil {
		t.Fatal("invalid classification was accepted")
	}
	s, _ := Load(sc(sid))
	if c := s.Accepted.Constraints[0].Check; c != nil {
		t.Fatalf("after a refusal: %+v", s.Accepted.Constraints[0].Check)
	}
	// An outage is not: the constraint stays pending for the next child.
	sid2 := "sess-f2"
	if _, err := Update(scopeIn(root, sid2), func(s *State) error {
		AddConstraint(s, "x", SourceCLI)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	down := &lms.Client{Selection: lms.Selection{Reason: "test provider unavailable"}}
	if err := compilePendingTyped(context.Background(), down, sc(sid2)); err == nil {
		t.Error("helper down: want an error")
	}
	if s, _ := Load(sc(sid2)); s.Accepted.Constraints[0].Check != nil {
		t.Errorf("helper down stored %+v", s.Accepted.Constraints[0].Check)
	}
	// Compile itself always answers with a check.
	if c := Compile(context.Background(), down, LMSSession(State{Tool: testTool, AgentID: testAgent, ProjectRoot: root, SessionID: sid2}), Constraint{ID: "C-1", Text: "x", Revision: 1}, root); c.Kind != KindAdvisory || c.Reason == "" {
		t.Errorf("Compile with the helper down = %+v", c)
	}
}

func TestBuildCheckKinds(t *testing.T) {
	root, _ := workspace(t)
	if c := buildCheck(lms.ConstraintCheckResult{Kind: lms.CheckKindJudged}, root); c.Kind != KindJudged || !c.NeedsJudge || c.Enforcing() {
		t.Errorf("judged = %+v", c)
	}
	if c := buildCheck(lms.ConstraintCheckResult{Kind: lms.CheckKindAdvisory}, root); c.Kind != KindAdvisory || c.Enforcing() {
		t.Errorf("advisory = %+v", c)
	}
	if c := buildCheck(lms.ConstraintCheckResult{Kind: "bogus"}, root); c.Kind != KindAdvisory || !strings.Contains(c.Reason, "bogus") {
		t.Errorf("unknown kind = %+v", c)
	}
	if c := buildCheck(lms.ConstraintCheckResult{Kind: lms.CheckKindPathScope}, root); c.Kind != KindAdvisory || c.Reason == "" {
		t.Errorf("path_scope without targets = %+v", c)
	}
	if c := buildCheck(lms.ConstraintCheckResult{Kind: lms.CheckKindPathScope, DenyTargets: []string{"example-backend"}}, ""); c.Kind != KindAdvisory {
		t.Errorf("no project root = %+v", c)
	}
}
