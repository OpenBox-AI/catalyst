package constraints

import (
	"regexp"
	"slices"
	"strings"
)

// MatchRequiredSuite recognizes an entire imperative that requires one Go
// test suite. A compound instruction cannot be discharged by a single test.
// This compares commands only. The caller owns trusted execution status,
// working directory, environment and a before/after digest of all inputs.
func MatchRequiredSuite(ruleText, command string) bool {
	if len(ruleText) > 2048 || len(command) > 1024 || strings.ContainsAny(command, "\r\n") {
		return false
	}
	ruleText = strings.TrimSpace(ruleText)
	if !strings.HasSuffix(ruleText, "...") || strings.HasSuffix(ruleText, "....") {
		ruleText = strings.TrimSuffix(ruleText, ".")
	}
	ruleText = strings.TrimSuffix(ruleText, "!")
	m := requiredGoSuite.FindStringSubmatch(ruleText)
	if len(m) == 0 || (m[1] == "`") != (m[3] == "`") {
		return false
	}
	cmd := strings.Fields(command)
	if len(cmd) < 3 || !slices.Contains(cmd, "-count=1") {
		return false
	}
	packages := 0
	for _, word := range cmd[2:] {
		switch word {
		case "-race", "-count=1":
			if packages > 0 {
				return false
			}
		default:
			if !suitePackage.MatchString(word) || strings.Contains(word, "/../") {
				return false
			}
			packages++
		}
	}
	want := strings.Fields(m[2])
	withoutCount := func(v []string) []string { return slices.DeleteFunc(v, func(s string) bool { return s == "-count=1" }) }
	return packages > 0 && slices.Equal(withoutCount(cmd), withoutCount(want))
}

var requiredGoSuite = regexp.MustCompile("^(?:(?i:please )?(?i:run|execute) +)?([`]?)(go test +[A-Za-z0-9_./= -]+?)([`]?)(?:(?i: before (?:handoff|handing (?:off|back)|finishing|completion)))?$")
var suitePackage = regexp.MustCompile(`^(?:\.|\./(?:[a-zA-Z0-9_-]+/)*(?:[a-zA-Z0-9_-]+|\.\.\.))$`)

// TransferObligation is for the explicit task-transfer path only. The
// recipient must first establish its current rule and relevant inputs.
// Nothing from a preceding session can acknowledge delivery for this agent
// or transfer a human exception. Only violations may carry forward.
func TransferObligation(dst *State, src State, dstRef, srcRef, workDigest string) bool {
	if !sameTransferredTask(dst, src) || src.FollowThrough.Overflow || dst.FollowThrough.Overflow {
		return false
	}
	old := obligation(&src, srcRef)
	cur := obligation(dst, dstRef)
	if old == nil || cur == nil || cur.Outcome != ObligationUnverified || cur.Definition != old.Definition || cur.Owner != old.Owner || cur.Mode != old.Mode || cur.RuleUID != old.RuleUID || cur.Revision != old.Revision || cur.Source != old.Source || cur.Prerequisite != old.Prerequisite {
		return false
	}
	if old.Outcome == ObligationViolation && old.Prerequisite {
		cur.Outcome = ObligationViolation
		return true
	}
	if !validDigest(workDigest) || cur.Work != workDigest || old.Work != workDigest {
		return false
	}
	if old.Outcome == ObligationViolation {
		cur.Outcome = ObligationViolation
		return true
	}
	return false
}

// The caller has verified an explicit handoff identifying both sessions.
func sameTransferredTask(dst *State, src State) bool {
	g := src.EffectiveGoal()
	d := dst.EffectiveGoal()
	return g.Text != "" && g.Text == d.Text && d.Status != GoalReleased && g.Status != GoalReleased &&
		dst.ProjectRoot != "" && dst.ProjectRoot == src.ProjectRoot && sessionOf(*dst) != sessionOf(src) &&
		src.Recovery == nil && dst.Recovery == nil && src.FollowThrough.Task == obligationTask(src)
}

// TransferOpenObligations starts a fresh receiving ledger only when the
// explicit task handoff carried the same goal and exact checkout. It never
// conveys a verified outcome, receipt, prior grant, or handoff decision.
// Any positive outcome requires a new measurement by the recipient.
func TransferOpenObligations(dst *State, src State) bool {
	if !sameTransferredTask(dst, src) || dst.FollowThrough.Task != "" || len(dst.FollowThrough.Items) != 0 || len(src.FollowThrough.Items) == 0 {
		return false
	}
	task := obligationTask(*dst)
	f := FollowThroughState{Task: task, Generation: NewUID(), Overflow: src.FollowThrough.Overflow}
	for _, o := range src.FollowThrough.Items {
		if len(f.Items) >= maxObligations || o.Ref != o.boundRef(src.FollowThrough.Task) {
			f.Overflow = true
			break
		}
		n := Obligation{Ref: o.boundRef(task), RuleUID: o.RuleUID, Revision: o.Revision, Source: o.Source, Mode: o.Mode, Owner: o.Owner, Definition: o.Definition, Prerequisite: o.Prerequisite, Outcome: ObligationUnverified}
		if n.Prerequisite && o.Outcome == ObligationViolation {
			n.Outcome = ObligationViolation
		}
		f.Items = append(f.Items, n)
	}
	dst.FollowThrough = f
	return true
}
