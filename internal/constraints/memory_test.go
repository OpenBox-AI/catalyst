package constraints

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// The developer's constraints are read-only to extraction, including one
// confirmed while a prompt is being read; a goal the developer sets in that
// window outlasts the prompt read before it.
func TestExtractionCannotChangeAcceptedMemoryEvenWhenConfirmedInFlight(t *testing.T) {
	isolate(t)
	scope := sc("accepted-in-flight")
	rev := mustQueue(t, scope.SessionID, "fix wording; keep UI unchanged")
	if !ApplyExtraction(scope, rev, lms.ExtractResult{Revision: rev, Op: lms.GoalReplace,
		Goal: "model task", NewConstraints: []string{"keep UI unchanged"}}) {
		t.Fatal("first extraction failed")
	}
	_, err := Update(scope, func(s *State) error {
		SetGoal(s, "accepted task")
		AddConstraint(s, "keep storefront unchanged", SourceCLI)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	rev = mustQueue(t, scope.SessionID, "continue, and keep the docs")
	var confirmed Constraint
	backend := &fakeExtractor{fn: func(_ string, p lms.ExtractPayload) (lms.ExtractResult, error) {
		if p.CurrentGoal == nil || p.CurrentGoal.Text != "accepted task" || len(p.CurrentGoal.Constraints) != 1 ||
			p.CurrentGoal.Constraints[0].ID != "C-1" || p.AcceptedMemory == nil || p.AcceptedMemory.Text != "" ||
			len(p.AcceptedMemory.Constraints) != 1 || p.AcceptedMemory.Constraints[0].ID != "C-2" {
			t.Fatalf("extraction mixed the two memories: %+v %+v", p.CurrentGoal, p.AcceptedMemory)
		}
		_, err := Update(scope, func(s *State) error {
			var err error
			confirmed, err = EditCheck(s, "C-1", CheckEdit{Kind: KindAdvisory, Confirm: true})
			SetGoal(s, "new accepted task")
			return err
		})
		return lms.ExtractResult{Revision: rev, Op: lms.GoalReplace, Goal: "other model task",
			Released: []string{"C-1", "C-2"}, NewConstraints: []string{"keep UI unchanged", "keep docs"}}, err
	}}
	if err := RunExtraction(t.Context(), backend, scope, rev); err != nil {
		t.Fatal(err)
	}
	s, err := Load(scope)
	if err != nil {
		t.Fatal(err)
	}
	if s.EffectiveGoal().Text != "new accepted task" || s.EffectiveGoal().Source != SourceCLI ||
		len(s.Accepted.Constraints) != 2 || len(s.Extracted.Constraints) != 1 || s.Extracted.Constraints[0].ID != "C-3" {
		t.Fatalf("wrong independent memories: %+v / %+v", s.Accepted, s.Extracted)
	}
	if s.Accepted.Constraints[0].Released || s.Accepted.Constraints[1].Released || s.Accepted.Constraints[1].UID != confirmed.UID {
		t.Fatalf("model released or replaced an accepted constraint: %+v", s.Accepted)
	}
	accepted := s.Accepted
	rev = mustQueue(t, scope.SessionID, "done")
	completion := lms.ExtractResult{Revision: rev, Op: lms.GoalComplete}
	if !ApplyExtraction(scope, rev, completion) || ApplyExtraction(scope, rev, completion) {
		t.Fatal("completion was not applied exactly once")
	}
	s, _ = Load(scope)
	if g := s.EffectiveGoal(); g.Status != GoalComplete || g.Text != "new accepted task" || !reflect.DeepEqual(s.Accepted, accepted) {
		t.Fatalf("completing the task touched the developer's constraints: %+v", s)
	}
}

func TestExistingSessionMemoryRetainsAuthorityAndIDs(t *testing.T) {
	old := []byte(`{"goal":{"text":"manual","source":"cli","revision":5},"constraints":[
		{"id":"C-1","uid":"first","source":"extracted","text":"inferred"},
		{"id":"C-2","uid":"second","source":"extracted","text":"confirmed","check":{"status":"confirmed","kind":"advisory"}},
		{"id":"C-3","uid":"third","source":"cli","released":true},{"id":"C-4","uid":"fourth"}]}`)
	var s State
	if err := json.Unmarshal(old, &s); err != nil {
		t.Fatal(err)
	}
	if g := s.EffectiveGoal(); g.Text != "manual" || g.Source != SourceCLI || g.Revision != 5 || len(s.Extracted.Constraints) != 1 ||
		len(s.Accepted.Constraints) != 3 || s.Accepted.Constraints[0].UID != "second" || !s.Accepted.Constraints[1].Released {
		t.Fatalf("lost memory during migration: %+v", s)
	}
	if c := AddConstraint(&s, "more", SourceExtracted); c.ID != "C-5" {
		t.Fatalf("reused an ID: %+v", c)
	}
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var disk map[string]json.RawMessage
	if err := json.Unmarshal(b, &disk); err != nil {
		t.Fatal(err)
	}
	if disk["goal"] != nil || disk["constraints"] != nil || disk["accepted"] == nil || disk["extracted"] == nil {
		t.Fatalf("storage not separated: %s", b)
	}
	var back State
	if err := json.Unmarshal(b, &back); err != nil || !reflect.DeepEqual(s, back) {
		t.Fatalf("round trip: %v %+v", err, back)
	}
	if err := json.Unmarshal([]byte(`{"goal":{"text":"old model","source":"extracted"}}`), &back); err != nil || back.EffectiveGoal().Source != SourceExtracted || back.EffectiveGoal().Text != "old model" {
		t.Fatal("old extracted goal changed authority")
	}
}

func TestRuleOnlyRefinementPreservesCompletedGoal(t *testing.T) {
	s := State{Extracted: Memory{Goal: Goal{Text: "finished", Status: GoalComplete, Source: SourceExtracted,
		AreaPaths: []string{"ui"}, Requirements: []string{"one page"}, Revision: 3}}}
	c := AddConstraint(&s, "old limit", SourceExtracted)
	applyOp(&s, lms.ExtractResult{Op: lms.GoalRefine, NewConstraints: []string{"new limit"}, Released: []string{c.ID}})
	want := Goal{Text: "finished", Status: GoalComplete, Source: SourceExtracted, AreaPaths: []string{"ui"}, Requirements: []string{"one page"}, Revision: 4}
	if !reflect.DeepEqual(s.Extracted.Goal, want) || len(s.Extracted.Constraints) != 2 || !s.Extracted.Constraints[0].Released {
		t.Fatalf("rule-only refinement changed the goal: %+v", s.Extracted)
	}
}

func TestAcceptedPathPermissionIsScopedToEachEndpoint(t *testing.T) {
	root := Canonical(t.TempDir())
	for _, dir := range []string{"operations", "storefront"} {
		if err := os.Mkdir(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	gate := State{ProjectRoot: root}
	add := func(text, source string, allow, deny []string) {
		c := AddConstraint(&gate, text, source)
		_, err := EditCheck(&gate, c.ID, CheckEdit{Kind: KindPathScope, Allow: allow, SetAllow: len(allow) > 0, Deny: deny, SetDeny: len(deny) > 0})
		if err != nil {
			t.Fatal(err)
		}
	}
	add("keep backend unchanged", SourceCLI, nil, []string{"operations/private/**"})
	add("work in operations", SourceCLI, []string{"operations/**"}, nil)
	add("model forbids all edits", SourceExtracted, nil, []string{"**"})
	gate.Extracted.Goal = Goal{Text: "model task", Source: SourceExtracted, AreaPaths: []string{"storefront/**"}, Status: GoalActive}
	write := func(name string) FileChange {
		p := filepath.Join(root, name)
		return FileChange{Path: p, CanonicalPath: Canonical(p), Coverage: CoverageFull, Op: OpWrite}
	}
	if err := os.Symlink(filepath.Join(root, "storefront"), filepath.Join(root, "operations", "alias")); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		change   FileChange
		inferred bool
	}{
		{"granted", write("operations/messages.ts"), false},
		{"outside grant", write("storefront/messages.ts"), true},
		{"symlink leaves grant", write("operations/alias/messages.ts"), true},
		{"unknown", FileChange{Coverage: CoverageUnavailable}, false}, // a silent note
		{"rename from unpermitted source", FileChange{Path: filepath.Join(root, "operations/new"), OldPath: filepath.Join(root, "storefront/old"), Coverage: CoverageFull, Op: OpRename}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := Decide(gate, []FileChange{tc.change}, Attempt{ID: "check"})
			result.NotifyExtracted()
			if (len(result.Notifications) > 0) != tc.inferred {
				t.Fatalf("unexpected inferred findings: %+v", result)
			}
		})
	}
	if r := EvaluateDrift(gate, []FileChange{write("operations/messages.ts")}, DriftConfig{}); len(r.Signals) != 0 {
		t.Fatalf("explicit permission still caused inferred outside-area drift: %+v", r)
	}
	result := Decide(gate, []FileChange{write("operations/private/secret"), write("operations/messages.ts")}, Attempt{ID: "mixed"})
	result.NotifyExtracted()
	if !result.Deny || len(result.Findings) != 1 || result.Findings[0].DisplayID != "C-1" {
		t.Fatalf("accepted prohibition lost: %+v", result)
	}
	alias := filepath.Join(t.TempDir(), "checkout")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := EditCheck(&gate, "C-2", CheckEdit{SetAllow: true, Allow: []string{filepath.Join(alias, "operations", "**")}}); err != nil {
		t.Fatal(err)
	}
	for _, spelling := range []string{root, alias} {
		path := filepath.Join(spelling, "operations", "messages.ts")
		change := FileChange{Path: path, CanonicalPath: Canonical(path), Coverage: CoverageFull, Op: OpWrite}
		if d := Decide(gate, []FileChange{change}, Attempt{ID: "aliased-checkout"}); d.Deny {
			t.Fatalf("alternate spelling of checkout bypassed accepted permission: %s: %+v", path, d.Findings)
		}
	}
}
