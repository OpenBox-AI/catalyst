package hookflow

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

// These forms describe the entire current state of one file. A requirement
// to obtain approval before editing, or run a test later, is not such a duty.
var fileContentDuty = regexp.MustCompile("^(?:File|The file) `([A-Za-z0-9_./-]+)` must (not contain|contain) `([^`\r\n]{1,128})`(?: at handoff)?[.]?$")

func contentDuty(text string) (path, literal string, forbidden bool) {
	m := fileContentDuty.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil || !filepath.IsLocal(filepath.FromSlash(m[1])) || filepath.ToSlash(filepath.Clean(filepath.FromSlash(m[1]))) != m[1] || m[1] == "." {
		return "", "", false
	}
	return m[1], m[3], m[2] == "not contain"
}

// Record only metadata from this measurement. Missing coverage, edited
// redactions and path-only views cannot establish a satisfied content duty.
func refreshContentDuty(s *constraints.State, ref, path, literal string, forbidden bool, snapshot *worktreeSnapshot) {
	if snapshot == nil || snapshot.Gap != "" {
		return
	}
	f, ok := snapshot.Files[filepath.FromSlash(path)]
	work := constraints.TextHash("file-content\x00" + path + "\x00" + f.Mode.String() + "\x00" + f.Digest)
	constraints.ReviseObligationWork(s, ref, work)
	if !ok || !f.Mode.IsRegular() || f.Digest == "" || f.Text == nil || worktreeBytesDigest([]byte(*f.Text)) != f.Digest {
		constraints.ObserveObligation(s, ref, work, constraints.ObligationUnverified)
		return
	}
	result := constraints.ObligationViolation
	if strings.Contains(*f.Text, literal) != forbidden {
		result = constraints.ObligationSatisfied
	}
	constraints.ObserveObligation(s, ref, work, result)
}

func refreshObservedRuleEvidence(s *constraints.State, o constraints.Obligation, r constraints.ActiveRule, authoredText, root string, snapshot *worktreeSnapshot) bool {
	if o.Owner != constraints.TextHash(root) || o.Ref != constraints.ObligationRef(*s, r, root, o.Mode) || r.Probation() {
		return false
	}
	if path, literal, forbidden := contentDuty(authoredText); path != "" {
		refreshContentDuty(s, o.Ref, path, literal, forbidden, snapshot)
		return true
	}
	// A local judge's verdict about one action can contradict a rule. It
	// cannot close arbitrary workflow or historical duties. Keep the normal
	// redacted reason in the existing post-judgement, never copy its body.
	if r.Method != constraints.MethodJudged || o.Outcome != constraints.ObligationUnverified || o.Work == "" || authoredText != r.Text {
		return false
	}
	for _, j := range s.PostJudgements {
		if j.Status != constraints.PostJudgeDone || j.GoalRevision != s.EffectiveGoal().Revision || j.WindowUncertain || j.Inferred || j.Remote || j.Code != "" || j.Verdicts.Code != "" || !j.Request.Changing || judgementWork(o.Ref, j.ID) != o.Work {
			continue
		}
		item, ok := j.Rule(r.UID)
		if !ok || item.Revision != r.RevisionUID || item.Source != r.Source || item.Text != r.Text || (item.OwnerCheckout != root && !(item.OwnerCheckout == "" && root == s.ProjectRoot)) {
			continue
		}
		if slices.ContainsFunc(j.Verdicts.Items, func(v constraints.ItemVerdict) bool {
			return v.ID == r.UID && v.Result == constraints.TextBreaks && strings.TrimSpace(v.Reason) != ""
		}) {
			constraints.ObserveObligation(s, o.Ref, o.Work, constraints.ObligationViolation)
		}
	}
	return false
}

func judgementWork(ref, id string) string {
	return constraints.TextHash("observed-judgement\x00" + ref + "\x00" + id)
}

func (e WorktreeEffect) completeEvidenceWindow() bool {
	return e.Outcome == "verified" && !e.pathGap && !e.failed && e.Window != nil && e.Window.Single && len(e.Window.OtherRunning) == 0 && len(e.Window.Gaps) == 0 && len(e.Window.nativeMembers) == 1 && !e.Window.nativeMembers[0].Rewritten
}

func observeFileDuty(s *constraints.State, item windowCheck, e WorktreeEffect) {
	path, literal, forbidden := contentDuty(item.authored)
	if path == "" || item.rule.Probation() || item.rule.Action == "allow" || !e.capture || !e.completeEvidenceWindow() || item.root != e.Window.Checkout {
		return
	}
	abs := filepath.Join(item.root, filepath.FromSlash(path))
	if !slices.ContainsFunc(item.call.Changes, func(ch constraints.FileChange) bool { return ch.Path == abs || ch.OldPath == abs }) {
		return
	}
	ref := constraints.TrackObligation(s, item.rule, item.root, "enforced")
	refreshContentDuty(s, ref, path, literal, forbidden, e.after)
}

// Reminders intentionally skip the action checker. Reuse the already
// measured file only when a tracked reminder names that exact file.
func observeReminderFiles(s *constraints.State, e WorktreeEffect, rows []orgconstraints.Rule) {
	if !e.capture || !e.completeEvidenceWindow() || e.Window.Checkout != s.ProjectRoot || !slices.ContainsFunc(s.FollowThrough.Items, func(o constraints.Obligation) bool { return o.Mode == "reminder" }) {
		return
	}
	for _, set := range e.sets {
		if set.root == s.ProjectRoot {
			if set.err != nil {
				return
			}
			rows = set.rules
			break
		}
	}
	in := PerCallInput{Scope: constraints.ScopeOf(*s), Cwd: s.ProjectRoot, ruleCheckout: s.ProjectRoot, Rules: rows}
	for _, r := range catalystActiveRules(in, *s, perCallFrame{}) {
		ref := constraints.ObligationRef(*s, r, s.ProjectRoot, "reminder")
		if ref == "" || !slices.ContainsFunc(s.FollowThrough.Items, func(o constraints.Obligation) bool { return o.Ref == ref }) {
			continue
		}
		text := r.Text
		for _, row := range rows {
			if row.RuleUID == r.UID && row.RuleRevisionUID == r.RevisionUID && ruleSource(row.ScopeType) == r.Source {
				text = row.Instruction
				break
			}
		}
		path, literal, forbidden := contentDuty(text)
		if path == "" {
			continue
		}
		abs := filepath.Join(s.ProjectRoot, filepath.FromSlash(path))
		if slices.ContainsFunc(e.Changes, func(ch constraints.FileChange) bool { return ch.Path == abs || ch.OldPath == abs }) {
			refreshContentDuty(s, ref, path, literal, forbidden, e.after)
		}
	}
}

func bindJudgementEvidence(s *constraints.State, item windowCheck, e WorktreeEffect, id string) {
	if !e.capture || !e.completeEvidenceWindow() || item.root != e.Window.Checkout || id == "" || item.rule.Action == "allow" || item.rule.Probation() || item.authored != item.rule.Text {
		return
	}
	if path, _, _ := contentDuty(item.authored); path != "" {
		return
	}
	ref := constraints.TrackObligation(s, item.rule, item.root, "enforced")
	for _, o := range s.FollowThrough.Items {
		if o.Ref == ref && o.Outcome == constraints.ObligationUnverified && !o.SuiteObserved {
			constraints.ReviseObligationWork(s, ref, judgementWork(ref, id))
			return
		}
	}
}

// A verified, paired no-op retires only its own unincurred proposals. Never
// let a late completion cancel another tool's work or erase a finding.
func reconcileProposals(s *constraints.State, t WorktreeTool, e WorktreeEffect, rows []orgconstraints.Rule) {
	if t.ID == "" || !e.attributableWindow() || e.pathGap || e.Outcome != "no_change" && e.Outcome != "verified" {
		return
	}
	root := e.evidenceRoot(s.ProjectRoot)
	for _, set := range e.sets {
		if set.root == root {
			if set.err != nil {
				return
			}
			rows = set.rules
			break
		}
	}
	var paths []string
	for _, ch := range e.Changes {
		paths = append(paths, ch.Path, ch.OldPath)
	}
	settleProposals(s, t.ID, root, paths, rows)
}

func settleProposals(s *constraints.State, toolID, root string, paths []string, rows []orgconstraints.Rule) {
	proposal, owner := constraints.TextHash(toolID), constraints.TextHash(root)
	f := &s.FollowThrough
	paired := func(o constraints.Obligation) bool {
		return o.Trigger == "proposed" && o.Proposal == proposal && o.Owner == owner && o.Work == "" && o.Outcome == constraints.ObligationUnverified
	}
	if toolID == "" || !slices.ContainsFunc(f.Items, paired) {
		return
	}
	scope := constraints.ScopeOf(*s)
	scope.Checkout = root
	in := PerCallInput{Scope: scope, Cwd: root, ruleCheckout: root, Rules: rows}
	classes := newCatalystClasses(in, *s)
	shape := constraints.CallShape{Kind: constraints.CallChange}
	for _, p := range paths {
		if p == "" {
			continue
		}
		rel, err := filepath.Rel(root, p)
		if err != nil || !filepath.IsLocal(rel) {
			return
		}
		shape.Paths = append(shape.Paths, filepath.ToSlash(rel))
	}
	remove := map[string]bool{}
	for _, r := range catalystActiveRules(in, *s, perCallFrame{}) {
		class := classes.of(r)
		mode := "enforced"
		if class.class == ruleclass.Workflow {
			mode = "reminder"
		}
		ref := constraints.ObligationRef(*s, r, root, mode)
		if !slices.ContainsFunc(f.Items, func(o constraints.Obligation) bool { return o.Ref == ref && paired(o) }) {
			continue
		}
		matches, _ := constraints.Applicable([]constraints.ActiveRule{r}, shape)
		if len(shape.Paths) > 0 && len(matches) > 0 && handoffActionApplies(r, class, shape, s.EffectiveGoal(), true, false) {
			constraints.MarkTrigger(s, ref, "observed")
			continue
		}
		due := intentTrigger(*s, r.Text, class.subject)
		if mode == "reminder" && due != "" && class.moment != "first_change" && (len(r.Scope) == 0 || slices.Contains(r.Scope, "**")) {
			for i, o := range f.Items {
				if o.Ref == ref {
					f.Items[i].Trigger = due
					f.Items[i].Proposal = ""
					f.Generation = constraints.NewUID()
					f.Grant = nil
				}
			}
		} else {
			remove[ref] = true
		}
	}
	if len(remove) > 0 {
		f.Items = slices.DeleteFunc(f.Items, func(o constraints.Obligation) bool { return remove[o.Ref] })
		f.Generation = constraints.NewUID()
		f.Grant = nil
	}
}
