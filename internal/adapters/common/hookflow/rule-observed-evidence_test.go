package hookflow

import (
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

func TestObservedRuleEvidenceChangesOnlyWithNamedFile(t *testing.T) {
	r := constraints.ActiveRule{UID: "one", RevisionUID: "v1", Source: constraints.SourceRepo, Method: constraints.MethodJudged, Text: "File `api/report.md` must contain `Verified` at handoff.", Action: "acknowledge"}
	s := constraints.State{ProjectRoot: t.TempDir()}
	constraints.TrackObligation(&s, r, s.ProjectRoot, "enforced")
	path := filepath.FromSlash("api/report.md")
	view := &worktreeSnapshot{Files: map[string]worktreeFile{}}
	set := func(body string) {
		t.Helper()
		view.Files[path] = worktreeFile{Mode: 0600, Digest: worktreeBytesDigest([]byte(body)), Text: &body}
	}
	check := func(want string) {
		t.Helper()
		constraints.BeginHandoffMeasurement(&s)
		if !refreshObservedRuleEvidence(&s, s.FollowThrough.Items[0], r, r.Text, s.ProjectRoot, view) || s.FollowThrough.Items[0].Outcome != want {
			t.Fatalf("got %#v want %s", s.FollowThrough.Items[0], want)
		}
	}
	set("no result")
	check(constraints.ObligationViolation)
	set("Verified")
	check(constraints.ObligationSatisfied)
	view.Files["not-related.txt"] = worktreeFile{Digest: "other"}
	check(constraints.ObligationSatisfied)
	if len(constraints.OutstandingObligations(s)) != 0 {
		t.Fatal("fresh reading of corrected file did not resolve this handoff")
	}
	view.Files[path] = worktreeFile{Mode: 0600, Digest: worktreeBytesDigest([]byte("Verified"))}
	check(constraints.ObligationUnverified)
	hidden := "Verified"
	view.Files[path] = worktreeFile{Digest: worktreeBytesDigest([]byte("different")), Text: &hidden}
	check(constraints.ObligationUnverified)
	view.Files[path] = worktreeFile{Digest: worktreeBytesDigest([]byte("Verified"))}
	check(constraints.ObligationUnverified)
	for _, text := range []string{"Before editing, file `api/report.md` must contain `Verified`.", "File `../escape` must contain `Verified`.", "File `a` must contain `b` and pass tests."} {
		if p, _, _ := contentDuty(text); p != "" {
			t.Errorf("accepted partial or unsafe duty %q", text)
		}
	}
}

func TestObservedJudgeContradictionNeverTreatsPassingActionAsCompliance(t *testing.T) {
	s := constraints.State{ProjectRoot: t.TempDir()}
	r := constraints.ActiveRule{UID: "quality", RevisionUID: "v1", Source: constraints.SourceRepo, Method: constraints.MethodJudged, Action: "acknowledge", Text: "Use meaningful names"}
	e := WorktreeEffect{Outcome: "verified", capture: true, Window: &WindowEffect{Checkout: s.ProjectRoot, Single: true, nativeMembers: []windowMember{{}}}}
	item := windowCheck{authored: r.Text, root: s.ProjectRoot, rule: r}
	bindJudgementEvidence(&s, item, e, "action-id")
	if len(s.FollowThrough.Items) != 1 {
		t.Fatal("missing measured opportunity")
	}
	j := constraints.PostJudgement{ID: "action-id", GoalRevision: s.EffectiveGoal().Revision, Status: constraints.PostJudgeDone, Request: constraints.BatchRequest{Changing: true}, Rules: []constraints.JudgedItem{item.judgedItem()}, Verdicts: constraints.BatchVerdicts{Items: []constraints.ItemVerdict{{ID: r.UID, Result: constraints.TextOK, Reason: "The changed identifier describes its input."}}}}
	check := func(want string) {
		t.Helper()
		s.PostJudgements = []constraints.PostJudgement{j}
		refreshObservedRuleEvidence(&s, s.FollowThrough.Items[0], r, r.Text, s.ProjectRoot, nil)
		if s.FollowThrough.Items[0].Outcome != want {
			t.Fatalf("got %+v; want %s", s.FollowThrough.Items[0], want)
		}
	}
	check(constraints.ObligationUnverified)
	j.Verdicts.Items[0].Result = constraints.TextBreaks
	j.WindowUncertain = true
	check(constraints.ObligationUnverified)
	j.WindowUncertain = false
	j.ID = "other"
	check(constraints.ObligationUnverified)
	j.ID = "action-id"
	j.Verdicts.Items[0].Reason = "The new helper argument is named x despite holding the retry deadline."
	check(constraints.ObligationViolation)
}
