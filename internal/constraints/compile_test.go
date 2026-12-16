package constraints

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// fakeLMS records classification requests and supplies a normalized answer.
type fakeLMS struct {
	mu       sync.Mutex
	payloads []lms.ExtractPayload
	sids     []string
}

func (f *fakeLMS) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.payloads)
}

func startFakeLMS(t *testing.T, answers map[string]lms.ConstraintCheckResult) (*lms.Client, *fakeLMS) {
	t.Helper()
	f := &fakeLMS{}
	return &lms.Client{Respond: func(_ context.Context, req lms.Request) (lms.Result, error) {
		var p lms.ExtractPayload
		if err := json.Unmarshal(req.Payload, &p); err != nil {
			return nil, err
		}
		f.mu.Lock()
		f.payloads = append(f.payloads, p)
		f.sids = append(f.sids, req.SessionID)
		f.mu.Unlock()
		if len(p.Prompts) > 0 && p.Schema == lms.SchemaConstraintCheck {
			if answer, ok := answers[p.Prompts[0]]; ok {
				return json.Marshal(answer)
			}
		}
		return nil, &lms.Error{Code: lms.CodeUnparseable}
	}}, f
}

// workspace builds the demo workspace: example-fe (React + TS, the real
// globals.css), example-backend (NestJS) and example-document (a React
// docs site, so "frontend" has two React candidates to choose between).
func workspace(t *testing.T) (root, canon string) {
	t.Helper()
	css, err := os.ReadFile(filepath.Join("testdata", "example-fe-legacy", "src", "globals.css"))
	if err != nil {
		t.Fatal(err)
	}
	return buildTree(t, map[string]string{
		"example-fe/package.json":       `{"dependencies":{"react":"19.1.0"}}`,
		"example-fe/tsconfig.json":      `{}`,
		"example-fe/src/globals.css":    string(css),
		"example-fe/src/main.tsx":       "",
		"example-backend/package.json":  `{"dependencies":{"@nestjs/core":"11"}}`,
		"example-backend/src/main.ts":   "",
		"example-document/package.json": `{"dependencies":{"@docusaurus/core":"3","react":"19"}}`,
		"example-document/src/x.tsx":    "",
	}, nil)
}

var demoAnswers = map[string]lms.ConstraintCheckResult{
	"follow the OpenBox design system": {Kind: lms.CheckKindDesignTokens},
	"do not change example-backend":    {Kind: lms.CheckKindPathScope, DenyTargets: []string{"example-backend"}},
	"only work on frontend code":       {Kind: lms.CheckKindPathScope, AllowTargets: []string{"frontend"}},
}

func TestCompile_DemoPromptYieldsThreeChecks(t *testing.T) {
	isolate(t)
	root, canon := workspace(t)
	client, fake := startFakeLMS(t, demoAnswers)

	// The extraction child's path: the demo extraction lands, then every
	// constraint without a check is compiled and stored.
	sid := "sess-compile"
	rev, err := QueuePrompt(scopeIn(root, sid), demoPrompt)
	if err != nil {
		t.Fatal(err)
	}
	if !ApplyExtraction(sc(sid), rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "rework the OpenBox login page",
		NewConstraints: []string{"follow the OpenBox design system", "do not change example-backend", "only work on frontend code"}}) {
		t.Fatal("extraction not applied")
	}
	if err := compilePendingTyped(t.Context(), client, sc(sid)); err != nil {
		t.Fatal(err)
	}
	s, _ := Load(sc(sid))
	if len(s.Extracted.Constraints) != 3 {
		t.Fatalf("constraints = %+v", s.Extracted.Constraints)
	}
	c1, c2, c3 := s.Extracted.Constraints[0].Check, s.Extracted.Constraints[1].Check, s.Extracted.Constraints[2].Check
	if c1 == nil || c2 == nil || c3 == nil {
		t.Fatalf("checks not stored: %+v", s.Extracted.Constraints)
	}
	fe := filepath.Join(canon, "example-fe")
	if c1.Kind != KindDesignTokens || c1.Status != CheckProposed || c1.Allowlist == nil ||
		!slices.Equal(c1.Allowlist.Sources, []string{filepath.Join(fe, "src", "globals.css")}) ||
		!slices.Equal(c1.Allowlist.Files, []string{filepath.Join(fe, "src") + "/**/*.{ts,tsx,css}"}) ||
		!slices.Contains(c1.Allowlist.Values, "#142b57") || !c1.Enforcing() {
		t.Errorf("C-1 = %+v allowlist %+v", c1, c1.Allowlist)
	}
	if c2.Kind != KindPathScope || !slices.Equal(c2.Deny, []string{filepath.Join(canon, "example-backend") + "/**"}) || len(c2.Allow) != 0 || c2.Status != CheckProposed {
		t.Errorf("C-2 = %+v", c2)
	}
	if c3.Kind != KindPathScope || !slices.Equal(c3.Allow, []string{fe + "/**"}) || len(c3.Deny) != 0 || c3.Root != root {
		t.Errorf("C-3 = %+v (the React docs site must not count as the frontend)", c3)
	}

	fake.mu.Lock()
	if len(fake.payloads) != 3 {
		t.Errorf("helper calls = %d, want 3", len(fake.payloads))
	}
	for i, p := range fake.payloads {
		if p.Schema != lms.SchemaConstraintCheck || len(p.Prompts) != 1 || fake.sids[i] != sid {
			t.Errorf("call %d: schema %q prompts %q sid %q", i, p.Schema, p.Prompts, fake.sids[i])
		}
	}
	fake.mu.Unlock()
	// A second pass asks nothing: every constraint already has a check.
	if err := compilePendingTyped(t.Context(), client, sc(sid)); err != nil {
		t.Fatal(err)
	}
	if n := fake.calls(); n != 3 {
		t.Errorf("second pass called the helper again (%d calls)", n)
	}
}

func TestCompilePendingSurvivesForegroundQueueBudget(t *testing.T) {
	isolate(t)
	sid := "sess-contended"
	scope := scopeIn(t.TempDir(), sid)
	rev, err := QueuePrompt(scope, "Review the docs. Keep the examples.")
	if err != nil {
		t.Fatal(err)
	}
	if !ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "Review the docs", NewConstraints: []string{"Keep the examples."}}) {
		t.Fatal("extraction not applied")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	client := &lms.Client{Respond: func(_ context.Context, req lms.Request) (lms.Result, error) {
		// Replay a lane that has no dispatch slot for the entire 15s ordinary
		// request window, but can return a result within the worker's budget.
		if req.BudgetMS <= int(lms.DefaultDeadline.Milliseconds()) {
			return nil, &lms.Error{Code: lms.CodeQueuePressure, Message: "expired before dispatch"}
		}
		return json.Marshal(lms.ConstraintCheckResult{Kind: lms.CheckKindJudged})
	}}
	if err := compilePendingTyped(ctx, client, scope, rev); err != nil {
		t.Fatal(err)
	}
	s, err := Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	rules := s.AllConstraints()
	if s.PromptRevision != rev || len(rules) != 1 || rules[0].Check == nil || rules[0].Check.Kind != KindJudged {
		t.Fatalf("classification did not persist at revision %d: %+v", rev, rules)
	}
}

func TestCompilePendingDoesNotPersistCanceledOrSupersededAnswer(t *testing.T) {
	for _, superseded := range []bool{false, true} {
		name := "canceled"
		if superseded {
			name = "superseded"
		}
		t.Run(name, func(t *testing.T) {
			isolate(t)
			scope := scopeIn(t.TempDir(), "sess-discard-answer")
			rev, err := QueuePrompt(scope, "Review the docs. Keep the examples.")
			if err != nil {
				t.Fatal(err)
			}
			if !ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "Review the docs", NewConstraints: []string{"Keep the examples."}}) {
				t.Fatal("extraction not applied")
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			client := &lms.Client{Respond: func(_ context.Context, _ lms.Request) (lms.Result, error) {
				if superseded {
					if _, err := QueuePrompt(scope, "Switch to the release summary."); err != nil {
						t.Fatal(err)
					}
				} else {
					cancel()
				}
				return json.Marshal(lms.ConstraintCheckResult{Kind: lms.CheckKindJudged})
			}}
			want := error(context.Canceled)
			if superseded {
				want = nil
			}
			if err := compilePendingTyped(ctx, client, scope, rev); !errors.Is(err, want) {
				t.Fatalf("CompilePending returned %v, want %v", err, want)
			}
			s, err := Load(scope)
			if err != nil {
				t.Fatal(err)
			}
			if rules := s.AllConstraints(); len(rules) != 1 || rules[0].Check != nil {
				t.Fatalf("stale classification was applied: %+v", rules)
			}
		})
	}
}

func TestCompile_UnresolvedTargetIsAdvisory(t *testing.T) {
	root, _ := workspace(t)
	client, _ := startFakeLMS(t, map[string]lms.ConstraintCheckResult{
		"do not touch the payments service": {Kind: lms.CheckKindPathScope, DenyTargets: []string{"payments-service"}},
	})
	k := Constraint{UID: "u", ID: "C-4", Text: "do not touch the payments service", Revision: 1}
	c := Compile(t.Context(), client, LMSSession(State{Tool: testTool, AgentID: testAgent, ProjectRoot: root, SessionID: "sess-u"}), k, root)
	if c.Kind != KindAdvisory || !strings.Contains(c.Reason, "payments-service") || c.Enforcing() || len(c.Deny) != 0 {
		t.Errorf("unresolved target: %+v", c)
	}
}

func TestCompile_ThemeAllowlistFromGlobalsCSS(t *testing.T) {
	css, err := os.ReadFile(filepath.Join("testdata", "example-fe-legacy", "src", "globals.css"))
	if err != nil {
		t.Fatal(err)
	}
	// The repo is the session root itself; a :root value outside @theme is
	// not part of the design system's allowlist, nor is a dependency's CSS.
	root, canon := buildTree(t, map[string]string{
		"package.json":             `{"dependencies":{"react":"19.1.0"}}`,
		"tsconfig.json":            `{}`,
		"src/globals.css":          string(css) + "\n:root {\n  --legacy: #123456;\n}\n",
		"node_modules/x/theme.css": "@theme { --c: #abcdef; }\n",
	}, nil)
	client, _ := startFakeLMS(t, map[string]lms.ConstraintCheckResult{"follow the OpenBox design system": {Kind: lms.CheckKindDesignTokens}})
	c := Compile(t.Context(), client, LMSSession(State{Tool: testTool, AgentID: testAgent, ProjectRoot: root, SessionID: "sess-t"}), Constraint{UID: "u", ID: "C-1", Text: "follow the OpenBox design system", Revision: 1}, root)
	if c.Kind != KindDesignTokens || c.Allowlist == nil {
		t.Fatalf("check = %+v", c)
	}
	a := c.Allowlist
	if !slices.Equal(a.Sources, []string{filepath.Join(canon, "src", "globals.css")}) {
		t.Errorf("sources = %v", a.Sources)
	}
	for _, v := range []string{"#eef8ff", "#142b57", "#19468f", "#1750b6", "#32d583", "#d92d20", "4px"} {
		if !slices.Contains(a.Values, v) {
			t.Errorf("allowlist lacks %s: %v", v, a.Values)
		}
	}
	for _, v := range []string{"#123456", "#abcdef"} {
		if slices.Contains(a.Values, v) {
			t.Errorf("allowlist has %s, which is outside every repo @theme block", v)
		}
	}
	if !slices.Equal(a.Files, []string{filepath.Join(canon, "src") + "/**/*.{ts,tsx,css}"}) {
		t.Errorf("files = %v", a.Files)
	}
}

func TestCompile_NoAllowlistNeedsJudge(t *testing.T) {
	root, _ := buildTree(t, map[string]string{
		"package.json": `{"dependencies":{"vue":"3"}}`,
		"src/app.css":  ".a { color: #fff; }\n",
		"src/App.vue":  "",
	}, nil)
	client, _ := startFakeLMS(t, map[string]lms.ConstraintCheckResult{"follow the design system": {Kind: lms.CheckKindDesignTokens}})
	c := Compile(t.Context(), client, LMSSession(State{Tool: testTool, AgentID: testAgent, ProjectRoot: root, SessionID: "sess-n"}), Constraint{UID: "u", ID: "C-1", Text: "follow the design system", Revision: 1}, root)
	if c.Kind != KindAdvisory || !c.NeedsJudge || c.Allowlist != nil || c.Enforcing() || !strings.Contains(c.Reason, "design-system.yaml") {
		t.Errorf("no allowlist: %+v", c)
	}
}

func compilePendingTyped(ctx context.Context, client *lms.Client, scope Scope, revision ...int) error {
	return CompilePending(ctx, scope, func(ctx context.Context, sess lms.Session, rule Constraint, root string) (Check, error) {
		return compile(ctx, client, sess, rule, root)
	}, revision...)
}
