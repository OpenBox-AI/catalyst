package constraints

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

const (
	SourceDriftReply = "drift_reply"
	maxGoalHistory   = 8
	maxHistoryBytes  = 64 << 10
)

var (
	errUnrecognizedDriftGoal = errors.New("name the repo paths to include in this task")
	errAmbiguousDriftGoal    = errors.New("state the scope change and any path restrictions explicitly")
	driftScopePrefix         = regexp.MustCompile(`(?i)^(?:yes[, ]+)?(?:(?:for )?D-[0-9A-F]{16}[:, ]+)?`)
	driftIncludeClause       = regexp.MustCompile(`(?i)^(?:include|add|allow) (.+) (?:in|to|for) this task(?: and continue)?[.!]?$`)
	driftExtendClause        = regexp.MustCompile(`(?i)^(?:extend|expand) (?:this task|(?:the )?scope) to include (.+?)(?: and continue)?[.!]?$`)
	driftNonGoalClause       = regexp.MustCompile(`(?i)^(?:do not|don't|never) (?:touch|edit|change|modify) (.+?)(?: and continue)?[.!]?$`)
	driftKeepClause          = regexp.MustCompile(`(?i)^keep (.+?) (?:untouched|unchanged)(?: and continue)?[.!]?$`)
	driftRequirementClause   = regexp.MustCompile(`(?i)^(?:you )?must (?:keep|leave) (.+?) unchanged(?: and continue)?[.!]?$`)
	driftPathSeparator       = regexp.MustCompile(`(?i)\s*,\s*(?:and\s+)?|\s+and\s+`)
	driftPathSyntax          = regexp.MustCompile(`^[\pL\pN._-]+(?:/[\pL\pN._-]+)*$`)
)

// DriftGoalPatch is a scope change explicitly authorized in a developer
// reply. Paths and any stated requirements or non-goals are revalidated
// together before widening can take effect.
type DriftGoalPatch struct {
	Text         string
	AreaPaths    []string
	Requirements []string
	NonGoals     []string
	WholeRepo    bool
}

// ParseDriftGoalPatch reads a bounded affirmative task-scope clause. It
// recognizes deterministic path restrictions only when they can be enforced
// with the same path-scope check used for other developer constraints.
func ParseDriftGoalPatch(prompt string) (*DriftGoalPatch, error) {
	if utf8.RuneCountInString(prompt) > MaxAckReason {
		return nil, errAmbiguousDriftGoal
	}
	patch := &DriftGoalPatch{}
	var sawScope bool
	clauses := sentenceEnd.Split(strings.TrimSpace(prompt), -1)
	for i, clause := range clauses {
		clause = strings.Join(strings.Fields(clause), " ")
		if !sawScope {
			clause = driftScopePrefix.ReplaceAllString(clause, "")
		}
		if clause == "" {
			continue
		}
		if sawScope && i == len(clauses)-1 && strings.EqualFold(strings.TrimRight(clause, ".!"), "continue") {
			continue
		}
		included := driftIncludeClause.FindStringSubmatch(clause)
		if included == nil {
			included = driftExtendClause.FindStringSubmatch(clause)
		}
		switch {
		case included != nil && !sawScope:
			sawScope = true
			patch.Text = clause
			switch strings.ToLower(included[1]) {
			case "the whole repo", "the whole repository", "the entire repo", "the entire repository":
				patch.WholeRepo = true
			default:
				var err error
				patch.AreaPaths, err = parseDriftPathList(included[1])
				if err != nil {
					return nil, err
				}
			}
		case driftNonGoalClause.MatchString(clause), driftKeepClause.MatchString(clause):
			patch.NonGoals = append(patch.NonGoals, strings.TrimRight(clause, ".!"))
		case driftRequirementClause.MatchString(clause):
			patch.Requirements = append(patch.Requirements, strings.TrimRight(clause, ".!"))
		default:
			if !sawScope && len(patch.NonGoals)+len(patch.Requirements) == 0 && !restrictionCue.MatchString(clause) {
				return nil, errUnrecognizedDriftGoal
			}
			return nil, errAmbiguousDriftGoal
		}
	}
	if !sawScope {
		return nil, errAmbiguousDriftGoal
	}
	return patch, nil
}

func parseDriftPathList(text string) ([]string, error) {
	paths := driftPathSeparator.Split(strings.TrimSpace(text), -1)
	if len(paths) > maxDriftQuestions {
		return nil, errAmbiguousDriftGoal
	}
	for i, p := range paths {
		p = strings.TrimSpace(p)
		if len(p) > 1 && p[0] == '`' && p[len(p)-1] == '`' {
			p = p[1 : len(p)-1]
		}
		p = strings.TrimPrefix(p, "./")
		withoutSlash := strings.TrimSuffix(p, "/")
		if !driftPathSyntax.MatchString(withoutSlash) {
			return nil, errAmbiguousDriftGoal
		}
		for _, part := range strings.Split(withoutSlash, "/") {
			if part == "." || part == ".." || strings.EqualFold(part, ".git") {
				return nil, errAmbiguousDriftGoal
			}
		}
		paths[i] = p
	}
	return paths, nil
}

func checkoutDriftPath(root, p string) (string, error) {
	canonicalRoot, err := filepath.EvalSymlinks(root)
	if err != nil || !filepath.IsAbs(canonicalRoot) {
		return "", errAmbiguousDriftGoal
	}
	directory := strings.HasSuffix(p, "/")
	p = strings.TrimSuffix(p, "/")
	if !driftPathSyntax.MatchString(p) {
		return "", errAmbiguousDriftGoal
	}
	parts := strings.Split(p, "/")
	for _, part := range parts {
		if part == "." || part == ".." || strings.EqualFold(part, ".git") {
			return "", errAmbiguousDriftGoal
		}
	}
	current := canonicalRoot
	for i, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if errors.Is(err, fs.ErrNotExist) {
			// A missing single word can be a path or an incidental noun.
			if len(parts) == 1 && !directory && !strings.Contains(p, ".") {
				return "", errAmbiguousDriftGoal
			}
			current = filepath.Join(current, filepath.Join(parts[i+1:]...))
			break
		}
		if err != nil {
			return "", errAmbiguousDriftGoal
		}
		if info.Mode()&os.ModeSymlink != 0 {
			// Resolve even a symlink at the nearest existing ancestor of a
			// missing leaf. Broken links and links outside the checkout fail.
			current, err = filepath.EvalSymlinks(current)
			if err != nil || !under(current, canonicalRoot) {
				return "", errAmbiguousDriftGoal
			}
			info, err = os.Stat(current)
		}
		if err != nil || ((i < len(parts)-1 || directory) && !info.IsDir()) {
			return "", errAmbiguousDriftGoal
		}
	}
	rel := relativeTo(current, canonicalRoot)
	if !driftPathSyntax.MatchString(rel) || rel == "." {
		return "", errAmbiguousDriftGoal
	}
	for _, part := range strings.Split(rel, "/") {
		if strings.EqualFold(part, ".git") {
			return "", errAmbiguousDriftGoal
		}
	}
	return rel, nil
}

func applyDriftGoalPatch(s *State, patch DriftGoalPatch, pending DriftResult) (string, error) {
	root, err := filepath.EvalSymlinks(s.ProjectRoot)
	if err != nil || !filepath.IsAbs(root) || strings.ContainsAny(root, "*?[]{}\\") ||
		patch.WholeRepo == (len(patch.AreaPaths) > 0) ||
		len(patch.AreaPaths)+len(patch.Requirements)+len(patch.NonGoals) > maxDriftQuestions {
		return "", errAmbiguousDriftGoal
	}
	goal := s.EffectiveGoal()
	var approved []string
	if patch.WholeRepo {
		approved = []string{"."}
	}
	for _, p := range patch.AreaPaths {
		rel, err := checkoutDriftPath(root, p)
		if err != nil {
			return "", fmt.Errorf("could not verify %q inside this checkout", cleanText(p, 120))
		}
		if !slices.Contains(approved, rel) {
			approved = append(approved, rel)
		}
	}
	absolute := make([]string, 0, len(approved))
	for _, p := range approved {
		absolute = append(absolute, filepath.ToSlash(filepath.Join(root, filepath.FromSlash(p))))
	}
	goal.AreaPaths, err = appendDriftAreas(goal.AreaPaths, absolute)
	if err != nil {
		return "", err
	}
	goal.CheckoutAreaPaths, err = appendDriftAreas(goal.CheckoutAreaPaths, approved)
	if err != nil {
		return "", err
	}
	goal.Requirements, err = appendDriftAreas(goal.Requirements, patch.Requirements)
	if err != nil {
		return "", err
	}
	goal.NonGoals, err = appendDriftAreas(goal.NonGoals, patch.NonGoals)
	if err != nil {
		return "", err
	}
	restrictions, err := driftPatchRestrictions(root, patch)
	if err != nil {
		return "", err
	}
	startDriftTask(s, goal, patch.Text)
	for _, restriction := range restrictions {
		if slices.ContainsFunc(s.Accepted.Constraints, func(c Constraint) bool {
			return !c.Released && strings.EqualFold(c.Text, restriction.Text) && c.Check != nil &&
				slices.Equal(c.Check.Deny, restriction.Check.Deny)
		}) {
			continue
		}
		AddConstraint(s, restriction.Text, SourceDriftReply)
		s.Accepted.Constraints[len(s.Accepted.Constraints)-1].Check = restriction.Check
	}
	// Scope approval also covers the held action's non-path signals, but
	// only when every affected file belongs to the explicitly added scope.
	covered := len(pending.Files) > 0
	for _, file := range pending.Files {
		if !inArea(pathForms(file, root), file, absolute) {
			covered = false
			break
		}
	}
	now := time.Now().UTC().Round(0)
	var add []DriftConfirmation
	if covered {
		for _, signal := range pending.Signals {
			confirmation := DriftConfirmation{Scope: ScopeTask, Kind: signal.Kind, GoalRevision: s.EffectiveGoal().Revision, Segment: s.Drift.Segment, Reason: patch.Text, At: now}
			if dirKeyed(signal.Kind) {
				confirmation.Dir = signal.Dir
			}
			add = append(add, confirmation)
		}
	}
	// The widened goal is confirmed with the answer's records, once,
	// whether or not the held action is covered.
	summary := "Widen the task to " + strings.Join(approved, ", ") + ": " + quoted(patch.Text)
	if len(add) > 0 {
		summary += "; drift (" + describeSignals(pending) + ") there is not asked again in it"
	}
	if err := addDriftTaskConfirmations(s, summary, add...); err != nil {
		return "", err
	}
	if covered && pending.Unavailable {
		if err := recordDriftOnce(s, pending.ActionKey, patch.Text, now); err != nil {
			return "", err
		}
	}
	return fmt.Sprintf("OpenBox: task scope updated (goal rev %d)", s.EffectiveGoal().Revision), nil
}

func appendDriftAreas(base, added []string) ([]string, error) {
	out := slices.Clone(base)
	for _, area := range added {
		if !slices.Contains(out, area) {
			out = append(out, area)
		}
	}
	if len(out) > maxListItems {
		return nil, errors.New("the task has reached its scope field limit")
	}
	return out, nil
}

func driftPatchRestrictions(root string, patch DriftGoalPatch) ([]Constraint, error) {
	var restrictions []Constraint
	compile := func(clause string, pattern *regexp.Regexp) error {
		m := pattern.FindStringSubmatch(clause)
		if m == nil || len(StatedRestrictions([]string{clause}, []string{clause})) != 1 {
			return errAmbiguousDriftGoal
		}
		paths, err := parseDriftPathList(m[1])
		if err != nil {
			return err
		}
		check := &Check{Kind: KindPathScope, Status: CheckConfirmed, Root: root}
		for _, p := range paths {
			rel, err := checkoutDriftPath(root, p)
			if err != nil {
				return err
			}
			check.Deny = append(check.Deny, path.Join(filepath.ToSlash(root), p)+"/**")
			if rel != strings.TrimSuffix(p, "/") {
				check.Deny = append(check.Deny, path.Join(filepath.ToSlash(root), rel)+"/**")
			}
		}
		restrictions = append(restrictions, Constraint{Text: cleanText(clause, MaxConstraintRunes), Check: check})
		return nil
	}
	for _, clause := range patch.NonGoals {
		pattern := driftNonGoalClause
		if driftKeepClause.MatchString(clause) {
			pattern = driftKeepClause
		}
		if err := compile(clause, pattern); err != nil {
			return nil, err
		}
	}
	for _, clause := range patch.Requirements {
		if err := compile(clause, driftRequirementClause); err != nil {
			return nil, err
		}
	}
	return restrictions, nil
}

func startDriftTask(s *State, goal Goal, direction string) {
	d := &s.Drift
	if previous := s.EffectiveGoal(); previous.Text != "" {
		d.GoalHistory = append(d.GoalHistory, previous)
		if n := len(d.GoalHistory); n > maxGoalHistory {
			d.GoalHistory = d.GoalHistory[n-maxGoalHistory:]
		}
		for len(d.GoalHistory) > 0 {
			b, _ := json.Marshal(d.GoalHistory)
			if len(b) <= maxHistoryBytes {
				break
			}
			d.GoalHistory = d.GoalHistory[1:]
		}
	}
	if text := cleanText(direction, MaxGoalRunes); text != "" {
		goal.Text = text
	}
	// The answer is the developer's statement of the task, kept as the
	// session goal until a later prompt refines or replaces it.
	goal.Source, goal.Status = SourceDriftReply, GoalActive
	setDeveloperGoal(s, goal, lms.GoalRefine)
	d.Segment++
	d.DecisionRevision++
	d.FilesInSegment, d.Deferred, d.Confirmations = nil, nil, nil
	ClearDriftQuestions(s)
	s.InjectionPending = true
}
