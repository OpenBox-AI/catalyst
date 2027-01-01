package hookflow

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
	"github.com/openbox-ai/openbox-shift-left/internal/gitexec"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
)

const (
	lateCheckReason = "The files are checked after the action runs."
	// lateCheckBudget bounds the Git reads of one decision, and lateMaxFiles
	// the files one owed check reads. Over either the check is not decided.
	lateCheckBudget = 3 * time.Second
	lateMaxFiles    = 400
)

// lateChecks decides, for one action, which exact file rules can wait for
// its result. The facts about the action are read once, on first need.
type lateChecks struct {
	in    PerCallInput
	frame perCallFrame
	read  bool
	ok    bool
	base  string
	owed  []constraints.LateRuleCheck
	// publishes is set when a Git commit or push in the command is all that
	// keeps its edits from being checked afterwards.
	publishes bool
	// publishOnly are the rules held only for that reason.
	publishOnly []string
}

// deferRule reports whether a rule that could not read a shell command can be
// checked on the files afterwards instead of holding the command. That needs
// a result that will be observed: files Git lists in the rule's own
// checkout, kept content to compare, a command that runs in the foreground,
// and no commit or upload in it that would come before the check.
func (l *lateChecks) deferRule(ctx context.Context, rule constraints.ActiveRule, err error) bool {
	// An organization's rule keeps its own policy for a check that can't run.
	if rule.Source == constraints.SourceOrg || rule.Source == constraints.SourceGroup {
		return false
	}
	if !errors.Is(err, celcheck.ErrUnreadChange) || l.frame.kind != checkinput.KindCommand || l.frame.native != nil {
		return false
	}
	checker, compileErr := celcheck.Compile(rule.Expr)
	if compileErr != nil {
		return false
	}
	// Only a check that is made of file globs says which files to look at.
	globs := checker.ObservedPathGlobs()
	if len(globs) == 0 || !l.observable(ctx) && !l.publishes || !gitListsMatches(ctx, l.frame.call.Root, globs) {
		return false
	}
	if l.publishes {
		l.publishOnly = append(l.publishOnly, rule.UID)
		return false
	}
	if rule.Action != decide.ActionWarn && rule.Action != decide.ActionAllow && !rule.Probation() {
		l.owed = append(l.owed, constraints.LateRuleCheck{Key: constraints.LateKey(l.in.ToolUseID), Rule: rule.UID,
			Root: l.frame.call.Root, Base: l.base, At: time.Now().UTC().Round(0)})
	}
	return true
}

func (l *lateChecks) observable(ctx context.Context) bool {
	if l.read {
		return l.ok
	}
	l.read = true
	in := l.in
	command, isShell := shellcmd.FromToolInput(in.Input)
	capture, err := devconfig.ResolveContentCaptureFor(in.Scope.Provider)
	if !isShell || err != nil || !capture || !localConstraintsOn() || in.ToolUseID == "" || in.Scope.SessionID == "" ||
		in.Activity.ContentPrivate || in.Scope.RuleDecisionsOnly || !observedShell(in.Tool) || shellIsAsync(WorktreeTool{Tool: in.Tool, Input: in.Input}) {
		return false
	}
	dir, known := constraints.ShellRunDir(in.Tool, in.Input, in.Cwd)
	publishes := known && !leavesResultInFiles(command, dir, false)
	if !known || publishes && !leavesResultInFiles(command, dir, true) {
		return false
	}
	root := l.frame.call.Root
	roots, gap := observationRoots(WorktreeTool{Tool: in.Tool, Input: in.Input, Cwd: in.Cwd}, nil)
	if gap != "" || !slices.Contains(roots, root) {
		return false
	}
	l.base, err = headCommit(ctx, root)
	l.ok, l.publishes = err == nil && !publishes, err == nil && publishes
	return l.ok
}

// leavesResultInFiles reports a command whose only lasting effect that can be
// read is on files: no Git ref moves, nothing it names uploads, publishes or
// deploys, and no part keeps running after it. With besidesPublishing it sets
// aside the command's own Git commits and pushes, and reports on the rest.
func leavesResultInFiles(command, dir string, besidesPublishing bool) bool {
	home, _ := os.UserHomeDir()
	p := shellcmd.Parse(command, constraints.Canonical(dir), home)
	if p.Unavailable || p.Background {
		return false
	}
	for _, c := range p.Calls {
		switch c.Name {
		case "git":
			plan := shellcmd.GitInvocation(c.Argv[1:])
			if besidesPublishing && (plan.Verb == "commit" || plan.Verb == "push") {
				continue
			}
			if plan.Verb == "" || plan.Refs || plan.Network || plan.Helper {
				return false
			}
		case "", "gh", "glab", "hub", "ssh", "scp", "sftp", "rsync", "curl", "wget", "nohup", "setsid", "disown", "at", "batch":
			return false
		default:
			if safety.ReachesOutside(c, dir, home) {
				return false
			}
		}
	}
	return true
}

// publishesWork reports a command with a Git commit or push in it.
func publishesWork(command, dir string) bool {
	home, _ := os.UserHomeDir()
	return slices.ContainsFunc(shellcmd.Parse(command, constraints.Canonical(dir), home).Calls, func(c shellcmd.Call) bool {
		if c.Name != "git" {
			return false
		}
		verb := shellcmd.GitInvocation(c.Argv[1:]).Verb
		if verb == "" {
			// Options before the verb that the plan does not read.
			return slices.Contains(c.Argv, "commit") || slices.Contains(c.Argv, "push")
		}
		return verb == "commit" || verb == "push"
	})
}

func gitOutput(ctx context.Context, root string, args ...string) (string, error) {
	cmd := gitexec.CommandContext(ctx, append([]string{"--no-optional-locks", "-C", root}, args...)...)
	cmd.Env = slices.DeleteFunc(cmd.Env, func(v string) bool { return strings.HasPrefix(strings.ToUpper(v), "GIT_") })
	var out boundedPathOutput
	cmd.Stdout = &out
	err := cmd.Run()
	return out.String(), err
}

func gitExit(err error, code int) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == code
}

// headCommit is the current commit, "" before the first one.
func headCommit(ctx context.Context, root string) (string, error) {
	out, err := gitOutput(ctx, root, "rev-parse", "--verify", "--quiet", "HEAD^{commit}")
	if gitExit(err, 1) {
		return "", nil
	}
	return strings.TrimSpace(out), err
}

var globSample = strings.NewReplacer("**", "x", "*", "x", "?", "x")

// gitListsMatches reports that Git would list a file each glob names. A rule
// about ignored files, or about Git's own, has nothing to look at later.
func gitListsMatches(ctx context.Context, root string, globs []string) bool {
	for _, glob := range globs {
		sample := strings.TrimPrefix(filepath.ToSlash(globSample.Replace(glob)), "./")
		if sample == "" || !filepath.IsLocal(sample) || slices.Contains(strings.Split(strings.ToLower(sample), "/"), ".git") {
			return false
		}
		for _, name := range constraints.ExpandBraces(sample) {
			if _, err := gitOutput(ctx, root, "check-ignore", "--quiet", "--", name); !gitExit(err, 1) {
				return false
			}
		}
	}
	return true
}

// recheckRules decides owed checks from the files as they are now. A check
// whose rule is not among rules stays undecided.
func recheckRules(ctx context.Context, scope constraints.Scope, s constraints.State, root string, rules []constraints.ActiveRule, owed []constraints.LateRuleCheck) (kept, broken []constraints.LateRuleCheck, unknown map[string]bool) {
	ctx, cancel := context.WithTimeout(ctx, lateCheckBudget)
	defer cancel()
	unknown = map[string]bool{}
	for _, l := range owed {
		if l.Root != root {
			continue
		}
		i := slices.IndexFunc(rules, func(r constraints.ActiveRule) bool {
			return r.UID == l.Rule && r.Method == constraints.MethodExact
		})
		if i < 0 {
			continue
		}
		breaks, err := breaksNow(ctx, scope, s, l, rules[i])
		switch {
		case err != nil:
			unknown[l.Rule] = true
		case len(breaks) > 0:
			l.Paths = breaks
			broken = append(broken, l)
		default:
			kept = append(kept, l)
		}
	}
	return kept, broken, unknown
}

// breaksNow evaluates one owed check on what its files changed since the
// commit before the action, and returns the files that break the rule.
func breaksNow(ctx context.Context, scope constraints.Scope, s constraints.State, l constraints.LateRuleCheck, rule constraints.ActiveRule) ([]constraints.LatePath, error) {
	checker, err := celcheck.Compile(rule.Expr)
	if err != nil {
		return nil, err
	}
	paths := l.Paths
	if len(paths) == 0 {
		if paths, err = changedSince(ctx, l.Root, l.Base); err != nil {
			return nil, err
		}
	}
	globs := checker.ObservedPathGlobs()
	paths = slices.DeleteFunc(slices.Clone(paths), func(p constraints.LatePath) bool {
		return len(globs) > 0 && !slices.ContainsFunc(globs, func(g string) bool { return constraints.Match(g, p.Path) })
	})
	if len(paths) > lateMaxFiles {
		return nil, errors.New("too many changed files")
	}
	var changed []constraints.LatePath
	var changes []constraints.FileChange
	for _, p := range paths {
		change, err := changeSince(ctx, l, p)
		if err != nil {
			return nil, err
		}
		if change != nil {
			changed, changes = append(changed, p), append(changes, *change)
		}
	}
	scope.Checkout = l.Root
	eval := func(changes []constraints.FileChange) celcheck.Result {
		return checker.Eval(observedRuleFrame(scope, s, WorktreeTool{Tool: "Write"}, changes, nil).call.ScopedEndpoints(scopeOrAll(rule.Scope)))
	}
	res := eval(changes)
	if res.Err != nil || !res.Breaks {
		return nil, res.Err
	}
	var out []constraints.LatePath
	for i, p := range changed {
		if one := eval(changes[i : i+1]); one.Breaks {
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		out = changed // Only together do they break the rule.
	}
	return out, nil
}

func changedSince(ctx context.Context, root, base string) ([]constraints.LatePath, error) {
	list := []string{"ls-files", "-z", "--cached", "--others", "--exclude-standard"}
	var out string
	if base != "" {
		tracked, err := gitOutput(ctx, root, "diff", "--name-only", "--no-renames", "--no-ext-diff", "-z", base, "--")
		if err != nil {
			return nil, err
		}
		out, list = tracked, []string{"ls-files", "-z", "--others", "--exclude-standard"}
	}
	rest, err := gitOutput(ctx, root, list...)
	if err != nil {
		return nil, err
	}
	var paths []constraints.LatePath
	for name := range strings.SplitSeq(out+rest, "\x00") {
		if name != "" {
			paths = append(paths, constraints.LatePath{Path: name})
		}
	}
	return paths, nil
}

// changeSince is what one file changed since the base commit, nil when it is
// unchanged or back to what it was before the action.
func changeSince(ctx context.Context, l constraints.LateRuleCheck, p constraints.LatePath) (*constraints.FileChange, error) {
	file := filepath.Join(l.Root, filepath.FromSlash(p.Path))
	now, err := devconfig.ReadRegularNoFollow(file, maxObservedFile)
	gone := errors.Is(err, fs.ErrNotExist)
	if err != nil && !gone {
		return nil, err
	}
	if len(l.Paths) > 0 && (gone && p.Before == "" || !gone && p.Before == worktreeBytesDigest(now)) {
		return nil, nil
	}
	before, had := "", false
	if l.Base != "" {
		listed, err := gitOutput(ctx, l.Root, "ls-tree", "--name-only", "-z", l.Base, "--", ":(literal)"+p.Path)
		if err != nil {
			return nil, err
		}
		if had = listed != ""; had {
			if before, err = gitOutput(ctx, l.Root, "show", "--no-textconv", l.Base+":"+p.Path); err != nil {
				return nil, err
			}
		}
	}
	if had && !gone && before == string(now) || !had && gone {
		return nil, nil
	}
	op := constraints.OpEdit
	switch {
	case gone:
		op = constraints.OpDelete
	case !had:
		op = constraints.OpWrite
	}
	change := constraints.ObservedChange(file, "", op, "", before, string(now))
	return &change, nil
}

// checkOwed holds a commit or a push while a rule that was to be checked
// after an earlier action is still broken, or could not be checked.
func (e *CatalystActionEvaluation) checkOwed(ctx context.Context, l *lateChecks, s constraints.State, rules []constraints.ActiveRule) {
	command, ok := shellcmd.FromToolInput(l.in.Input)
	if len(s.LateChecks) == 0 || !ok || l.frame.kind != checkinput.KindCommand || !publishesWork(command, l.in.Cwd) {
		return
	}
	kept, broken, unknown := recheckRules(ctx, l.in.Scope, s, l.frame.call.Root, rules, s.LateChecks)
	if len(kept) > 0 {
		// Failing to forget a kept check only repeats it at the next commit.
		_, _ = constraints.UpdateCtx(ctx, l.in.Scope, func(s *constraints.State) error {
			constraints.SettleRuleChecks(s, kept)
			return nil
		})
	}
	for _, rule := range rules {
		reason, unevaluated := "", unknown[rule.UID]
		if files := brokenFiles(broken, rule.UID); files != "" {
			reason = "An earlier command broke this rule in " + files + ". Fix the files before you commit or push."
			unevaluated = false
		} else if unevaluated {
			reason = "An earlier command's changes could not be checked against this rule."
		} else {
			continue
		}
		e.add(rule.Source, rule.UID, "cel", catalystDeny, ruleReason(rule, e.denialDetail(reason, rule.Text, "")))
		e.Checks[len(e.Checks)-1].unevaluated = unevaluated
		if rule.Action == decide.ActionBlock {
			e.NonOverridable = true
		}
	}
}

// repairsOwed reports an action whose files, as far as the rule reads them,
// all broke that rule in an earlier command. Without this the rule would
// also refuse the change that puts such a file back. A commit still waits.
func repairsOwed(s constraints.State, f perCallFrame, rule constraints.ActiveRule) bool {
	return len(s.LateChecks) > 0 && f.native == nil && onlyBrokenPaths(s.LateChecks, f.call.Root, rule, f.call.Changes)
}

func onlyBrokenPaths(owed []constraints.LateRuleCheck, root string, rule constraints.ActiveRule, changes []constraints.FileChange) bool {
	checker, err := celcheck.Compile(rule.Expr)
	if err != nil {
		return false
	}
	globs, found := checker.ObservedPathGlobs(), false
	for _, c := range changes {
		if c.Path == "" || c.OldPath != "" {
			return false
		}
		rel, err := filepath.Rel(root, c.Path)
		if err != nil || !filepath.IsLocal(rel) {
			continue
		}
		rel = filepath.ToSlash(rel)
		if !slices.ContainsFunc(globs, func(g string) bool { return constraints.Match(g, rel) }) {
			continue
		}
		if !slices.ContainsFunc(owed, func(l constraints.LateRuleCheck) bool {
			return l.Rule == rule.UID && l.Root == root && slices.ContainsFunc(l.Paths, func(p constraints.LatePath) bool { return p.Path == rel })
		}) {
			return false
		}
		found = true
	}
	return found
}

func brokenFiles(broken []constraints.LateRuleCheck, uid string) string {
	var files []string
	for _, l := range broken {
		if l.Rule != uid {
			continue
		}
		for _, p := range l.Paths {
			if name := constraints.Quoted(redact(p.Path)); !slices.Contains(files, name) && len(files) < 5 {
				files = append(files, name)
			}
		}
	}
	return strings.Join(files, ", ")
}

// owe records the checks this action leaves for later. An action whose
// checks cannot be recorded is held, as one that cannot be checked.
func (e *CatalystActionEvaluation) owe(ctx context.Context, l *lateChecks, rules []constraints.ActiveRule) {
	if len(l.owed) == 0 || slices.ContainsFunc(e.Checks, func(c CatalystActionCheck) bool { return c.Verdict == catalystDeny && !c.probation }) {
		return
	}
	recorded := false
	_, err := constraints.UpdateCtx(ctx, l.in.Scope, func(s *constraints.State) error {
		recorded = constraints.OweRuleChecks(s, l.owed)
		return nil
	})
	if err == nil && recorded {
		return
	}
	for i := range e.Checks {
		c := &e.Checks[i]
		if c.Method != "cel" || !strings.Contains(c.Reason, lateCheckReason) || !slices.ContainsFunc(l.owed, func(o constraints.LateRuleCheck) bool { return o.Rule == c.RuleUID }) {
			continue
		}
		j := slices.IndexFunc(rules, func(r constraints.ActiveRule) bool { return r.UID == c.RuleUID && r.Source == c.Group })
		if j < 0 {
			continue
		}
		c.Verdict, c.unevaluated = catalystDeny, true
		c.Reason = ruleReason(rules[j], e.denialDetail("The CEL check could not evaluate the action.", rules[j].Text, ""))
		if rules[j].Action == decide.ActionBlock {
			e.NonOverridable = true
		}
	}
}

// lateOutcome is what an observed result says about one rule.
type lateOutcome struct {
	outcome string
	changes []constraints.FileChange
}

// settleLate closes the checks this action owed, from the files it was seen
// to change. What the observation did not cover stays owed. It returns the
// lines that tell the agent what to fix.
func (e *WorktreeEffect) settleLate(s *constraints.State, t WorktreeTool, outcomes map[string]lateOutcome) (lines []string) {
	key := constraints.LateKey(t.ID)
	if key == "" || e.Outcome != "verified" && e.Outcome != "no_change" || e.pathGap || slices.ContainsFunc(e.sets, func(w windowRuleSet) bool { return w.err != nil }) {
		return nil
	}
	root := e.evidenceRoot(s.ProjectRoot)
	for _, l := range slices.Clone(s.LateChecks) {
		if l.Key != key || l.Root != root {
			continue
		}
		// A rule with no outcome names none of the changed files.
		switch got, seen := outcomes[l.Rule]; {
		case !seen || got.outcome == celcheck.OutcomeOK:
			constraints.SettleRuleChecks(s, []constraints.LateRuleCheck{l})
		case got.outcome == outcomeBreaks:
			for _, c := range got.changes {
				rel, err := filepath.Rel(root, c.Path)
				if err != nil || !filepath.IsLocal(rel) {
					continue
				}
				p := constraints.LatePath{Path: filepath.ToSlash(rel)}
				if e.before != nil {
					p.Before = e.before.Files[rel].Digest
				}
				l.Paths = append(l.Paths, p)
			}
			if len(l.Paths) > constraints.MaxLatePaths {
				l.Paths = nil // Every change since the base counts.
			}
			constraints.BreakRuleCheck(s, l)
			lines = append(lines, "This command broke rule "+l.Rule+" in "+brokenFiles([]constraints.LateRuleCheck{l}, l.Rule)+
				". Undo or fix that change now. OpenBox holds git commit and git push until the files follow the rule.")
		}
	}
	return lines
}

// keptSince are the broken checks that a later action's changes repaired.
func (e *WorktreeEffect) keptSince(scope constraints.Scope, rules []orgconstraints.Rule) []constraints.LateRuleCheck {
	if len(e.Changes) == 0 {
		return nil
	}
	s, err := constraints.Load(scope)
	if err != nil {
		return nil
	}
	root := e.evidenceRoot(scope.Checkout)
	owed := slices.DeleteFunc(slices.Clone(s.LateChecks), func(l constraints.LateRuleCheck) bool {
		return !slices.ContainsFunc(l.Paths, func(p constraints.LatePath) bool {
			return slices.ContainsFunc(e.Changes, func(c constraints.FileChange) bool {
				return c.Path == filepath.Join(root, filepath.FromSlash(p.Path))
			})
		})
	})
	if len(owed) == 0 {
		return nil
	}
	for _, set := range e.sets {
		rules = append(slices.Clone(rules), set.rules...)
	}
	kept, _, _ := recheckRules(context.Background(), scope, s, root, activeRules(rules, s), owed)
	return kept
}
