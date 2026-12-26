package hookflow

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

// Stop hooks have five seconds. Reserve time for the provider response while
// allowing a cold scan of both the session and its linked checkout.
const handoffTimeout = 4 * time.Second

// RefreshHandoff reads the same local rules and checkout used by native hooks.
// Prior action opportunities remain relevant, but a replaced definition never
// inherits a receipt or a positive result from its predecessor.
func RefreshHandoff(ctx context.Context, s *constraints.State) error {
	return refreshHandoff(ctx, s, false, true)
}

func refreshHandoff(ctx context.Context, s *constraints.State, private bool, capture ...bool) error {
	constraints.BeginHandoffMeasurement(s)
	s.FollowThrough.Snapshot = ""
	if s.Recovery != nil || s.FollowThrough.Overflow {
		return errors.New("handoff has no complete rule inventory")
	}
	root := s.ProjectRoot
	if root == "" || filepath.Clean(root) != root || constraints.Canonical(root) != root {
		return errors.New("handoff checkout identity cannot be verified")
	}
	// A missing checkout can look like an empty rules directory. Never
	// retire the recorded obligations on that basis.
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return errors.New("handoff checkout is unavailable")
	}
	// Stage every owner together. A failed scan must never retire another
	// checkout's obligations or publish a partially refreshed binding.
	ctx, cancel := context.WithTimeout(ctx, handoffTimeout)
	defer cancel()
	roots, err := handoffRoots(ctx, s)
	if err != nil {
		return err
	}
	next := *s
	next.FollowThrough.Items = slices.Clone(s.FollowThrough.Items)
	next.FollowThrough.Retired = slices.Clone(s.FollowThrough.Retired)
	var digests []string
	for _, checkout := range roots {
		next.FollowThrough.Snapshot = ""
		if err := refreshCheckout(ctx, &next, checkout, private, capture...); err != nil {
			return err
		}
		if digest := next.FollowThrough.Snapshot; digest != "" {
			digests = append(digests, constraints.TextHash(checkout)+digest)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if len(roots) > 1 && len(digests) > 0 {
		// Fixed-width pairs bind the owner and its measured tree. Never
		// substitute another checkout's digest, even for identical rules.
		next.FollowThrough.Snapshot = constraints.TextHash(strings.Join(digests, ""))
	}
	s.FollowThrough = next.FollowThrough
	return nil
}

func handoffRoots(ctx context.Context, s *constraints.State) ([]string, error) {
	roots := []string{s.ProjectRoot}
	needed := map[string]bool{}
	for _, o := range s.FollowThrough.Items {
		if o.Owner != constraints.TextHash(s.ProjectRoot) && !(o.Source == constraints.SourcePersonal && o.Owner == constraints.TextHash("")) {
			needed[o.Owner] = true
		}
	}
	if len(needed) == 0 {
		return roots, nil
	}
	registered, err := localcore.RegisteredWorktrees(ctx, s.ProjectRoot)
	if err != nil {
		return nil, errors.New("cannot verify Git worktree registrations")
	}
	for _, candidate := range registered {
		digest := constraints.TextHash(candidate)
		if !needed[digest] {
			continue
		}
		root, err := sessionstate.CanonicalCheckout(candidate)
		if err != nil || root != candidate || strings.TrimSpace(root) != root || !localcore.SharesRuleStore(ctx, s.ProjectRoot, root) {
			return nil, errors.New("tracked worktree identity changed")
		}
		roots = append(roots, root)
		delete(needed, digest)
	}
	if len(needed) != 0 {
		return nil, errors.New("tracked checkout is missing or no longer registered with this repository")
	}
	slices.Sort(roots[1:])
	return roots, nil
}

func refreshCheckout(ctx context.Context, s *constraints.State, root string, private bool, capture ...bool) error {
	scope := constraints.ScopeOf(*s)
	scope.Checkout = root
	g := OrgGate{Scope: scope, Cwd: root}
	owner, rows, err := CatalystRulesFor(&g, scope, root, "", nil)()
	if err != nil {
		return errors.New("cannot read current checkout rules")
	}
	if owner != "" && owner != root {
		return errors.New("handoff selected a different rule checkout")
	}
	in := PerCallInput{Scope: scope, Cwd: root, Rules: rows, ruleCheckout: owner}
	rules := catalystActiveRules(in, *s, perCallFrame{})
	classes := newCatalystClasses(in, *s)

	type key struct{ source, uid string }
	prior := map[key]constraints.Obligation{}
	digest := constraints.TextHash(root)
	owns := func(o constraints.Obligation) bool {
		return o.Owner == digest || root == s.ProjectRoot && o.Owner == constraints.TextHash("") && o.Source == constraints.SourcePersonal
	}
	for _, o := range s.FollowThrough.Items {
		if !owns(o) {
			continue
		}
		if o.Owner != digest && owner != "" {
			return errors.New("personal rule checkout changed")
		}
		switch o.Source {
		case constraints.SourcePersonal, constraints.SourceRepo, constraints.SourceSession:
		default:
			return errors.New("handoff cannot revalidate an external policy")
		}
		prior[key{o.Source, o.RuleUID}] = o
	}
	shape := constraints.CallShape{Kind: constraints.CallChange, UnknownPath: private || s.Drift.CoverageGap}
	for _, path := range s.Drift.FilesInSegment {
		rel, err := filepath.Rel(root, path)
		if err == nil && filepath.IsLocal(rel) {
			shape.Paths = append(shape.Paths, filepath.ToSlash(rel))
		}
	}
	// First resolve the complete set. Keep the prior order for unchanged
	// obligations so a periodic recheck doesn't churn the session envelope.
	type entry struct {
		rule                           constraints.ActiveRule
		mode, ref, text, file, trigger string
	}
	var active []entry
	byRef := map[string]entry{}
	for _, r := range rules {
		if r.Probation() || r.Action == "allow" {
			continue
		}
		k := key{r.Source, r.UID}
		// A file list cannot establish an operation. Preserve prior opportunities
		// and coverage gaps without inventing a transfer from unrelated edits.
		if r.Selector != nil && prior[k].Ref == "" && !shape.UnknownPath {
			continue
		}
		mode := "enforced"
		var class catalystClass
		if r.Method == constraints.MethodJudged {
			class = classes.of(r)
			if class.class == ruleclass.Workflow {
				mode = "reminder"
			}
		}
		text := r.Text
		for _, row := range rows {
			if r.UID == row.RuleUID && ruleSource(row.ScopeType) == r.Source {
				text = row.Instruction
				break
			}
		}
		// An excluded session has no recorded action history. A triggered
		// duty cannot be declared irrelevant just because its receipt was not saved.
		ref := constraints.ObligationRef(*s, r, root, mode)
		prev := prior[k]
		trigger := ""
		if prev.Ref == ref && !intentOnly(prev) {
			trigger = prev.Trigger
			if trigger == "" {
				trigger = "uncertain"
			}
			if prev.Outcome == constraints.ObligationViolation {
				trigger = "observed"
			}
		}
		if shape.UnknownPath && class.commandTriggered() && trigger == "" {
			trigger = "uncertain"
		}
		change := len(shape.Paths) > 0 || shape.UnknownPath
		applies, unchecked := constraints.Applicable([]constraints.ActiveRule{r}, shape)
		inScope := len(r.Scope) == 0 || slices.Contains(r.Scope, "**") || shape.UnknownPath || slices.ContainsFunc(shape.Paths, func(p string) bool {
			return slices.ContainsFunc(r.Scope, func(glob string) bool { return constraints.Match(glob, p) })
		})
		file := requiredHandoffFile(text)
		if inScope && r.Selector == nil && !class.commandTriggered() && class.moment != "first_change" {
			due := intentTrigger(*s, text, class.subject)
			if (mode == "reminder" || due == "completion") && (trigger == "" || trigger == "uncertain") && due != "" {
				trigger = due
			}
		}
		// A successful protection is quiet. An actual finding already has
		// evidence from the observer. An unrelated path is never an operation.
		if change && !class.commandTriggered() && (len(applies) > 0 || len(unchecked) > 0) && handoffActionApplies(r, class, shape, s.EffectiveGoal(), true, false) {
			if shape.UnknownPath || r.Selector != nil {
				if trigger == "" {
					trigger = "uncertain"
				}
			} else if r.Method != constraints.MethodExact && trigger != "completion" {
				trigger = "observed"
			}
		}
		if trigger == "" {
			continue
		}
		if _, dup := byRef[ref]; ref == "" || dup {
			return errors.New("handoff rule identity is ambiguous")
		}
		a := entry{r, mode, ref, text, file, trigger}
		byRef[ref] = a
		active = append(active, a)
	}
	f := &s.FollowThrough
	for _, o := range constraints.OutstandingObligations(*s) {
		if o.Ref == "tracking-gap" {
			return errors.New("handoff rule history is incomplete")
		}
	}
	before := len(f.Items)
	f.Items = slices.DeleteFunc(f.Items, func(o constraints.Obligation) bool {
		if _, keep := byRef[o.Ref]; keep || !owns(o) {
			return false
		}
		if !private {
			f.RetireViolation(o)
		}
		return true
	})
	changed := len(f.Items) != before
	for _, a := range active {
		if constraints.TrackObligation(s, a.rule, root, a.mode, a.text) != a.ref {
			return errors.New("handoff rule inventory exceeds the session bound")
		}
		constraints.MarkTrigger(s, a.ref, a.trigger)
	}
	if changed {
		f.Generation = constraints.NewUID()
		f.Grant = nil
	}
	if len(active) == 0 {
		return nil
	}
	snapshot, err := measureHandoff(ctx, root)
	if err != nil {
		return err
	}
	measured := checkoutDigest(snapshot)
	if measured == "" {
		return errors.New("checkout measurement unavailable")
	}
	var targets []string
	for _, a := range active {
		if path, _, _ := contentDuty(a.text); path != "" {
			name := filepath.FromSlash(path)
			if !slices.Contains(targets, name) {
				targets = append(targets, name)
			}
		}
	}
	if len(targets) > 0 && !private && len(capture) == 1 && capture[0] && handoffContentAllowed(ctx, scope) {
		if err := readHandoffTargets(ctx, root, targets, snapshot); err != nil {
			return err
		}
		defer discardSnapshotText(snapshot)
	}
	s.FollowThrough.Snapshot = measured
	for i, o := range s.FollowThrough.Items {
		a, ok := byRef[o.Ref]
		if !ok {
			continue
		}
		s.FollowThrough.Items[i].Hint = workflowHint(a.text)
		s.FollowThrough.Items[i].RequiredFile = a.file != ""
		if refreshObservedRuleEvidence(s, o, a.rule, a.text, root, snapshot) {
			continue
		}
		if path := a.file; path != "" {
			file, ok := snapshot.Files[path]
			input := constraints.TextHash(path + "\x00" + file.Digest)
			constraints.ReviseObligationWork(s, o.Ref, input)
			if ok && file.Mode.IsRegular() && file.Digest != "" {
				constraints.ObserveObligation(s, o.Ref, input, constraints.ObligationSatisfied)
			}
		} else if (o.SuiteObserved || o.Outcome == constraints.ObligationSatisfied) && o.Work != measured {
			constraints.ReviseObligationWork(s, o.Ref, measured)
		}
	}
	return nil
}

func handoffContentAllowed(ctx context.Context, scope constraints.Scope) bool {
	if TraceActivityFrom(ctx).ContentPrivate || scope.RuleDecisionsOnly {
		return false
	}
	allowed, err := devconfig.ResolveContentCaptureFor(scope.Provider)
	if err != nil || !allowed {
		return false
	}
	if scope.Provider == "codex" {
		st, err := sessionstate.StoreFor(scope.Provider)
		if err != nil {
			return false
		}
		pin, err := st.Recording(scope.SessionID)
		return err == nil && pin == sessionstate.RecordSession
	}
	return scope.Provider == "claude-code" || scope.Provider == "muse"
}

// Compare only the named Git-visible targets. Fresh reads obey the ordinary
// redaction and size budgets. A racing write cannot reuse the prior digest.
func readHandoffTargets(ctx context.Context, checkout string, targets []string, snapshot *worktreeSnapshot) error {
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return errors.New("cannot reopen checkout to measure rule inputs")
	}
	defer root.Close()
	redactor := decision.NewRedactor()
	readBudget, textBudget := maxObservedRead, maxObservedText
	for _, path := range targets {
		if ctx.Err() != nil {
			return errors.New("handoff content measurement timed out")
		}
		before, ok := snapshot.Files[path]
		if !ok || !before.Mode.IsRegular() || before.Size > int64(min(maxObservedFile, textBudget, readBudget)) {
			continue
		}
		info, err := root.Lstat(path)
		if err != nil || !info.Mode().IsRegular() {
			return errors.New("handoff rule input changed while checking it")
		}
		_, changed := worktreeFileID(root, path, info)
		now := measureWorktreeFile(ctx, root, path, info, changed, redactor, true, &readBudget, &textBudget, nil, nil)
		if now.Mode != before.Mode || now.Digest == "" || now.Digest != before.Digest {
			return errors.New("handoff rule input changed or could not be measured")
		}
		snapshot.Files[path] = now
	}
	return ctx.Err()
}

// Match the whole duty. Merely naming a file cannot establish that tests
// passed, that its content is correct, or that it existed before an edit.
var fileAtHandoff = regexp.MustCompile("^(?:The file|File) `([A-Za-z0-9_./-]+)` must exist at handoff[.]?$")

func requiredHandoffFile(text string) string {
	m := fileAtHandoff.FindStringSubmatch(strings.TrimSpace(text))
	if m == nil {
		return ""
	}
	path := filepath.FromSlash(m[1])
	if path == "." || !filepath.IsLocal(path) || filepath.Clean(path) != path {
		return ""
	}
	return path
}
