package hookflow

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"

	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

// OrgGate is org mode on a governed tool call: it checks the call against
// the organization's authored-rule pack and sends what it checked to Core as
// 1.13 facts. Core's constraint leg decides; this side only reports, renders
// the findings Core returns with handles the developer can answer, and
// presents the continuation an acknowledgement earned on the retry of
// exactly that action. Local session constraints are not involved here.
type OrgGate struct {
	Scope           constraints.Scope
	Cwd             string
	ManagedSettings *bool // Claude Code's managed-settings state; nil elsewhere
	// ToolOutcomeUnknown is true on a host whose post-tool event cannot tell
	// success from failure (Codex): a ticket read is then never recorded and
	// a read requirement is reported unprovable.
	ToolOutcomeUnknown bool
	Packs              orgconstraints.Cache
	Store              orgconstraints.Store
	Now                func() time.Time
	// Remote is the checkout's origin identity (host/owner/repo, any case)
	// and Branch its checked-out branch; the adapter supplies both, since
	// the git package already imports this one.
	Remote, Branch func() string
	// Source and Ack replace the server's pack endpoint and acknowledgement
	// endpoint when set (standalone mode: the repo and personal rule files,
	// and the local acknowledgement store). Nil means the escalation client
	// provides both, as in cloud mode.
	Source orgconstraints.Source
	Ack    orgconstraints.Acknowledger
	// RemoteAt and BranchAt read the same identity for any checkout. A
	// session started outside every repository uses them to check a call
	// against the repository of the files it changes.
	RemoteAt, BranchAt func(dir string) string
	// history is the scope whose state keeps the session's earlier calls;
	// Scope when unset. readsHistory reports that a rule of the pack reads
	// them.
	history      constraints.Scope
	readsHistory bool
}

// orgAttempt is one evaluation of the call: the facts it sent and what the
// decision needs to settle.
type orgAttempt struct {
	facts       orgconstraints.Facts
	pack        *orgconstraints.Cached // the pack the facts were checked against
	inputKey    string
	eventSuffix string
	// broken is set instead of facts when a standalone rule file cannot be
	// parsed: the reason every governed call is blocked until it is fixed.
	broken string
}

// standalone reports whether the gate decides the developer's own rule
// files on this machine rather than the organization's pack on the server.
func (o *OrgGate) standalone() bool { return o.Source != nil }

// wording is whose rules the deny and context text name.
func (o *OrgGate) wording() orgconstraints.Wording {
	if o.standalone() {
		return orgconstraints.Standalone
	}
	return orgconstraints.Cloud
}

// currentPack is the pack for repo and ticket. In standalone mode a pack
// the cache could not store is used as read: the rule files are re-read on
// every call, so the cache is only an optimisation there. Cloud mode keeps
// treating any cache error as the pack being unavailable.
func (o *OrgGate) currentPack(ctx context.Context, logger *log.Logger, src orgconstraints.Source, repo, ticket string, force bool) (*orgconstraints.Cached, error) {
	cached, err := o.Packs.Current(ctx, src, repo, ticket, force)
	var cwe *orgconstraints.CacheWriteError
	if err != nil && o.standalone() && errors.As(err, &cwe) && cwe.Fresh != nil {
		logger.Printf("org constraints: pack cache for %s not written (%v); using the rule files as read", repo, cwe.Err)
		return cwe.Fresh, nil
	}
	return cached, err
}

// brokenRules explains an unreadable or unbuildable Personal rule pack.
// Organization tools use the platform's evaluation and return no local reason.
func (o *OrgGate) brokenRules(err error, repo string) string {
	if !o.standalone() || err == nil {
		return ""
	}
	what, why := "your rule files", err.Error()
	if fs, ok := o.Source.(localcore.FileSource); ok && errors.Is(err, orgconstraints.ErrPackUnready) {
		var rfe *localcore.RuleFileError
		if _, perr := fs.Pack(repo); errors.As(perr, &rfe) {
			what, why = "your rule file "+rfe.Path, rfe.Err.Error()
		} else if perr != nil {
			why = perr.Error()
		}
	}
	return what + " could not be parsed (" + why + "). The rule file could not be evaluated."
}

func (o *OrgGate) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

var branchTicketRe = regexp.MustCompile(`[A-Z][A-Z0-9]{0,9}-[0-9]{1,9}`)

func (o *OrgGate) repo() string {
	if o.Remote == nil {
		return ""
	}
	return orgconstraints.CanonicalRepo(o.Remote())
}

func (o *OrgGate) branch() string {
	if o.Branch == nil {
		return ""
	}
	return o.Branch()
}

// prepare builds this call's facts from a ready pack. Even when the pack has
// no rules for this repo, Core needs its repo and policy identity to scope
// the decision. In standalone mode a rule file that does not parse yields an
// attempt carrying only the broken reason.
//
// A session started outside every repository has no pack of its own. Its
// call is checked against the repository holding the files it changes, and
// a call that changes no repository file at all says so with outside-
// repository facts. A call whose changed paths are unknown, or that spans
// two repositories, sends no facts: Core then applies each rule's
// unavailable policy, as for any call it cannot place.
func (o *OrgGate) prepare(ctx context.Context, logger *log.Logger, cl Governor, toolName string, input json.RawMessage, force bool) *orgAttempt {
	src := o.Source
	if src == nil {
		var ok bool
		if src, ok = cl.(orgconstraints.Source); !ok {
			return nil
		}
	}
	changes := classifyCall(o.Scope, o.Cwd, toolName, input).PolicyChanges()
	inputKey := constraints.NewAttempt(toolName, input, o.Cwd, "").Fingerprint
	root, repo, branch := o.Scope.Checkout, o.repo(), o.branch()
	if guard, _ := ctx.Value(personalApprovalKey{}).(*personalApproval); guard != nil && guard.autonomous {
		if fs, ok := o.Source.(localcore.FileSource); ok {
			var err error
			src, root, repo, err = o.actionSource(fs, changes, o.Cwd, toolName, input)
			if err != nil {
				return &orgAttempt{broken: "OpenBox could not determine the repository for this action."}
			}
			if root != o.Scope.Checkout && o.BranchAt != nil {
				branch = o.BranchAt(root)
			}
		}
	}
	if repo == "" && o.outsideEveryRepository() {
		changed, placed := changedCheckout(changes)
		switch {
		case !placed:
			return nil
		case changed == "":
			return &orgAttempt{inputKey: inputKey, facts: orgconstraints.OutsideRepository(
				orgconstraints.NewID(), orgconstraints.NewID(), o.ManagedSettings)}
		case o.RemoteAt == nil || o.BranchAt == nil:
			return nil
		}
		root, repo, branch = changed, orgconstraints.CanonicalRepo(o.RemoteAt(changed)), o.BranchAt(changed)
	}
	if repo == "" {
		return nil
	}
	st := o.Store.Load(o.Scope)
	ticket := st.TicketKey
	if ticket == "" {
		ticket = branchTicketRe.FindString(branch)
	}
	cached, err := o.currentPack(ctx, logger, src, repo, ticket, force)
	if err != nil {
		if broken := o.brokenRules(err, repo); broken != "" {
			logger.Printf("org constraints: %s", broken)
			return &orgAttempt{broken: broken}
		}
		if !errors.Is(err, orgconstraints.ErrPackUnready) {
			logger.Printf("org constraints: pack for %s unavailable: %v", repo, err)
		}
		return nil
	}
	if cached.Pack.Readiness != "ready" {
		if o.standalone() && cached.Pack.Readiness != "ready-empty" {
			return &orgAttempt{broken: "The local rule pack is not ready to check this action."}
		}
		return nil
	}
	var earlier, running []checkinput.Call
	if o.readsHistory = packReadsHistory(cached.Pack.Rules); o.readsHistory {
		scope := o.history
		if scope.SessionID == "" {
			scope = o.Scope
		}
		state, err := constraints.Load(scope)
		if err != nil {
			state.Calls.Lost = true
		}
		earlier, running = sessionCalls(state, root, "")
	}
	in := orgconstraints.Input{
		Pack: cached, RepoRoot: root, Changes: changes, Tool: toolName, ToolInput: input,
		ActionID: orgconstraints.NewID(), AttemptID: orgconstraints.NewID(),
		Continuation:    o.Store.ContinuationFor(o.Scope, inputKey, o.now()),
		ManagedSettings: o.ManagedSettings,
		Session: orgconstraints.Session{Branch: branch, TicketKey: ticket,
			TicketRead: st.TicketRead && st.TicketKey == ticket, FirstMutation: st.Mutations == 0 && len(changes) > 0,
			ReadUnprovable: o.ToolOutcomeUnknown, History: earlier, Running: running},
	}
	return &orgAttempt{facts: orgconstraints.Evaluate(in), pack: cached, inputKey: inputKey}
}

// outsideEveryRepository reports whether the session's checkout is a plain
// directory rather than a repository: CanonicalCheckout falls back to the
// directory itself when no ancestor holds a .git entry.
func (o *OrgGate) outsideEveryRepository() bool {
	_, err := os.Lstat(filepath.Join(o.Scope.Checkout, ".git"))
	return errors.Is(err, os.ErrNotExist)
}

// changedCheckout returns the one repository checkout holding every changed
// file that lies in any repository, "" when none does. placed is false when
// a change's path is unknown or the changes span two checkouts: the call
// then cannot be checked against a single repository's rules.
func changedCheckout(changes []constraints.FileChange) (root string, placed bool) {
	root, err := ruleTargetCheckout(changes, "", nil)
	return root, err == nil
}

// A non-Git directory with its own .openbox/constraints.yaml is a rule scope
// for paths inside it. A nested Git checkout always owns its own rules.
//
// A change whose path cannot be resolved (a command that does not parse, a
// write to a variable, git apply of its input) is placed in the directories
// the action runs in (runDirs, from constraints.WriteDirs), so the rules of that
// checkout still apply to it. With no run directories it cannot be placed.
func ruleTargetCheckout(changes []constraints.FileChange, directory string, runDirs []string) (root string, err error) {
	var sawTarget bool
	for _, fc := range changes {
		locations := []string{firstNonEmptyPath(fc.CanonicalPath, fc.Path), firstNonEmptyPath(fc.OldCanonicalPath, fc.OldPath)}
		unresolved := fc.Path == "" && fc.CanonicalPath == ""
		if unresolved {
			if len(runDirs) == 0 {
				return "", errUnknownLocation
			}
			locations = runDirs
		}
		for _, p := range locations {
			if p == "" {
				continue
			}
			dir := filepath.Dir(filepath.Clean(p))
			if unresolved {
				dir = p
			}
			c, err := checkoutAt(dir)
			if err != nil {
				return "", err
			}
			if directory != "" {
				if c == "" && check.Within(p, directory) {
					c = directory
				}
				if sawTarget && root != c {
					return "", errConflictingRoots
				}
				root, sawTarget = c, true
				continue
			}
			switch {
			case c == "":
			case root == "":
				root = c
			case c != root:
				return "", errConflictingRoots
			}
		}
	}
	return root, nil
}

func firstNonEmptyPath(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// checkoutAt is the nearest directory at or above dir holding a .git entry,
// "" when there is none.
func checkoutAt(dir string) (string, error) {
	for dir = filepath.Clean(dir); ; {
		if _, err := os.Lstat(filepath.Join(dir, ".git")); err == nil {
			return dir, nil
		} else if !errors.Is(err, os.ErrNotExist) {
			return "", err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", nil
		}
		dir = parent
	}
}

// attach puts the facts on the event: 1.13 and metadata.openbox_constraints.
// A second attempt in the same call (after a pack refresh) is a new
// delivery, so it gets its own idempotency key.
func (a *orgAttempt) attach(ev *client.DevEvent) {
	if a == nil {
		return
	}
	if ev.Metadata == nil {
		ev.Metadata = map[string]any{}
	}
	ev.Metadata[orgconstraints.FactsKey] = a.facts.Marshal()
	ev.SchemaVersion = client.SchemaVersionConstraintFacts
	if a.eventSuffix != "" {
		ev.EventID += "-" + a.eventSuffix
	}
}

// retryableConstraintDeny is a deny Core says a fresh attempt on a
// refreshed pack may clear.
func retryableConstraintDeny(dec decision.Decision) bool {
	cd := dec.Evaluation.ConstraintDecision
	v := dec.Evaluation.Verdict
	return dec.Source == SourceEvaluate && cd != nil && cd.Retryable &&
		(v == client.VerdictRequireApproval || v == client.VerdictBlock || v == client.VerdictHalt)
}

// settle renders Core's constraint findings and updates the session's
// continuation bookkeeping. A self approval is rendered entirely by the
// findings; any other verdict keeps its reason and lists the findings after
// it.
func (o *OrgGate) settle(ctx context.Context, logger *log.Logger, a *orgAttempt, dec *decision.Decision) {
	cd := dec.Evaluation.ConstraintDecision
	if a == nil || cd == nil || dec.Source != SourceEvaluate {
		return
	}
	if a.facts.Continuation != "" && !cd.Retryable {
		// Core decided the attempt that carried it: spent, or not needed.
		if err := o.Store.ClearContinuation(ctx, o.Scope, a.inputKey); err != nil {
			logger.Printf("org constraints: clear continuation: %v", err)
		}
	}
	if dec.Evaluation.Verdict == client.VerdictAllow || (len(cd.Unresolved) == 0 && !cd.Retryable) {
		return
	}
	handles, _, err := o.Store.RecordFindings(ctx, o.Scope, cd, a.inputKey, o.now())
	if err != nil {
		logger.Printf("org constraints: record findings: %v", err)
	}
	text := orgconstraints.DenyText(cd, handles, o.wording())
	if dec.Evaluation.SelfApproval() || dec.Evaluation.Reason == "" {
		dec.Evaluation.Reason = text
		dec.Evaluation.PolicyID = ""
		return
	}
	dec.Evaluation.Reason += "\n" + text
}

// NewOrgGate returns the org gate for one governed call, or nil when org
// mode is off (org_constraints) or the session has no usable scope. remote
// and branch read the checkout's git identity; managed is Claude Code's
// managed-settings state (nil for other providers).
func NewOrgGate(provider, sessionID, projectDir, cwd string, managed *bool, remote, branch func(dir string) string) *OrgGate {
	if !devconfig.ResolveOrgConstraints() {
		return nil
	}
	scope, err := GoalScopeFor(provider, sessionID, projectDir)
	if err != nil {
		return nil
	}
	standalone := devconfig.Standalone()
	// Cloud org mode needs a registered developer agent. Standalone keys its
	// rule files on the local identity instead, so a dev.json that names no
	// agent still has its rules applied.
	if !standalone && (scope.AgentID == "" || scope.AgentID == sessionstate.UnregisteredAgent) {
		return nil
	}
	dir := scope.Checkout
	home, err := devconfig.Home()
	if err != nil {
		return nil
	}
	store, err := orgconstraints.StoreFor(provider)
	if err != nil {
		return nil
	}
	g := &OrgGate{
		Scope: scope, Cwd: cwd, ManagedSettings: managed,
		Packs:    orgconstraints.Cache{Dir: filepath.Join(home, "constraint-packs", provider), Provider: provider, AgentID: scope.AgentID},
		Store:    store,
		Remote:   func() string { return remote(dir) },
		Branch:   func() string { return branch(dir) },
		RemoteAt: remote,
		BranchAt: branch,
	}
	if standalone {
		return standaloneOrgGate(g, home, remote)
	}
	return g
}

// standaloneOrgGate points an org gate at the developer's own rule files
// and the local acknowledgement store, keyed on the local identity. A
// checkout with no usable remote is known by its local repo name, so the
// repo is never empty and the rules always apply. The local identity is
// minted on demand (a corrupt one is moved aside), so the rules apply even
// when it was missing; nil only when it cannot be written at all.
func standaloneOrgGate(g *OrgGate, home string, remote func(dir string) string) *OrgGate {
	id, err := ensureLocalIdentity(home)
	if err != nil {
		return nil
	}
	dir := g.Scope.Checkout
	g.Remote = func() string {
		if r := orgconstraints.CanonicalRepo(remote(dir)); r != "" {
			return r
		}
		return localcore.CheckoutRepo(osUserName(), dir)
	}
	g.Packs.AgentID = id.AgentID
	g.Source = localcore.FileSource{RepoRoot: dir, Home: home, AgentID: id.AgentID, Repo: g.repo()}
	g.Ack = localcore.OpenAckStore(home, devconfig.RetentionWindow())
	return g
}

// osUserName is the login name the local repo fallback is keyed on.
func osUserName() string {
	if u := os.Getenv("USER"); u != "" {
		return u
	}
	if u := os.Getenv("USERNAME"); u != "" {
		return u
	}
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return ""
}

// ticket is the session's lineage ticket: the one its prompts referenced,
// else the one its branch names.
func (o *OrgGate) ticket() string {
	if t := o.Store.Load(o.Scope).TicketKey; t != "" {
		return t
	}
	return branchTicketRe.FindString(o.branch())
}

// PerCallRules are the authored rules the per-call evaluation checks: in
// standalone mode the repo and personal rule files as they are now, in org
// mode the pack already cached for this repository (never fetched here, so
// the evaluation adds no round trip). In standalone mode the rules not
// compiled yet come too, with no check, so a call they apply to is reported
// as not checked. Nil when there are none to read.
func (o *OrgGate) PerCallRules() []orgconstraints.Rule {
	if o == nil {
		return nil
	}
	repo := o.repo()
	if repo == "" {
		return nil
	}
	if fs, ok := o.Source.(localcore.FileSource); ok {
		p, err := fs.Pack(repo)
		if err != nil {
			return nil
		}
		return append(p.Rules, fs.Unchecked(repo)...)
	}
	if c := o.Packs.Load(repo, o.ticket()); c != nil {
		return c.Pack.Rules
	}
	return nil
}

// AutonomousRules reads private repository and user rules from the
// action's checkout. Organization policies remain with the control plane.
func (o *OrgGate) AutonomousRulesFor(tool string, input json.RawMessage) func() (string, []orgconstraints.Rule, error) {
	return func() (string, []orgconstraints.Rule, error) {
		return o.autonomousRules(tool, input)
	}
}
func ruleTargetPaths(scope constraints.Scope, cwd, tool string, input json.RawMessage) []constraints.FileChange {
	changes := classifyCall(scope, cwd, tool, input).PolicyChanges()
	if len(changes) != 0 {
		return changes
	}
	// Read paths select the governing checkout, without being recorded as edits.
	switch tool {
	case "Read", "NotebookRead", "Glob", "Grep":
		home, _ := os.UserHomeDir()
		paths, _ := (check.DirectPaths{Home: home}).Changes(tool, tool, input, cwd)
		for _, p := range paths {
			changes = append(changes, constraints.FileChange{Path: p.Path, CanonicalPath: p.CanonicalPath})
		}
	}
	return changes
}

func (o *OrgGate) autonomousRules(tool string, input json.RawMessage) (string, []orgconstraints.Rule, error) {
	if o == nil {
		return "", nil, nil
	}
	fs, ok := o.Source.(localcore.FileSource)
	if !ok {
		return "", nil, nil
	}
	effective, root, repo, err := o.actionSource(fs, ruleTargetPaths(o.Scope, o.Cwd, tool, input), o.Cwd, tool, input)
	if err != nil {
		return "", nil, err
	}
	rules, err := effective.AutonomousRules(repo)
	return root, rules, err
}

// actionSource uses resolved shell locations only to select a rule owner.
// The original changes still supply the policy evidence.
func (o *OrgGate) actionSource(fs localcore.FileSource, changes []constraints.FileChange, cwd, tool string, input json.RawMessage) (localcore.FileSource, string, string, error) {
	if cleanup := constraints.CleanupForRules(tool, input, cwd, changes); cleanup != nil {
		if cleanup.Target == "" {
			return fs, "", "", errUnknownCleanupLocation
		}
		root, ok := cleanupCheckout(o.Scope.Checkout, changes, *cleanup)
		if !ok {
			return fs, "", "", errUnverifiedCleanup
		}
		return o.sourceForTarget(fs, root)
	}
	dirs, _ := constraints.WriteDirs(tool, input, cwd)
	for i, d := range dirs {
		dirs[i] = constraints.Canonical(d)
	}
	return o.autonomousSource(fs, changes, dirs)
}

func (o *OrgGate) autonomousSource(fs localcore.FileSource, changes []constraints.FileChange, runDirs []string) (localcore.FileSource, string, string, error) {
	directory := ""
	outsideGit := o.outsideEveryRepository()
	if outsideGit && o.Scope.Checkout != "" {
		if _, err := os.Lstat(filepath.Join(o.Scope.Checkout, localcore.RepoRuleFile)); !errors.Is(err, os.ErrNotExist) {
			directory = o.Scope.Checkout
		}
	}
	target, err := ruleTargetCheckout(changes, directory, runDirs)
	if err != nil {
		return fs, "", "", err
	}
	if target == "" && (!outsideGit || (directory != "" && len(changes) == 0)) {
		target = o.Scope.Checkout
	}
	return o.sourceForTarget(fs, target)
}

func (o *OrgGate) sourceForTarget(fs localcore.FileSource, target string) (localcore.FileSource, string, string, error) {
	repo := o.repo()
	if repo == "" {
		repo = fs.Repo
	}
	if target != o.Scope.Checkout {
		if target == "" {
			// A user rule applies even outside every repository. The pack
			// needs a local identity, but has no repository file to load.
			repo = localcore.CheckoutRepo(osUserName(), o.Scope.Checkout)
		} else {
			repo = ""
			if o.RemoteAt != nil {
				repo = orgconstraints.CanonicalRepo(o.RemoteAt(target))
			}
			if repo == "" {
				repo = localcore.CheckoutRepo(osUserName(), target)
			}
		}
	}
	fs.RepoRoot, fs.Repo = target, repo
	return fs, target, repo, nil
}

// CatalystRulesFor resolves private repository and personal rules independently
// of the organization's server-side pack or registration state.
func CatalystRulesFor(g *OrgGate, scope constraints.Scope, cwd, tool string, input json.RawMessage) func() (string, []orgconstraints.Rule, error) {
	if g == nil {
		g = &OrgGate{Scope: scope, Cwd: cwd}
	}
	if _, ok := g.Source.(localcore.FileSource); ok {
		return g.AutonomousRulesFor(tool, input)
	}
	return func() (string, []orgconstraints.Rule, error) {
		home, err := devconfig.Home()
		if err != nil {
			return "", nil, err
		}
		repo := g.repo()
		if repo == "" {
			repo = localcore.CheckoutRepo(osUserName(), scope.Checkout)
		}
		source := localcore.FileSource{Home: home, AgentID: scope.AgentID, Repo: repo, RepoRoot: scope.Checkout}
		fs, root, repo, err := g.actionSource(source, ruleTargetPaths(scope, cwd, tool, input), cwd, tool, input)
		if err != nil {
			return "", nil, err
		}
		rules, err := fs.AutonomousRules(repo)
		return root, rules, err
	}
}

// catalystRulesAt uses the same repository identity and private source as
// pre-action resolution for an already identified checkout.
func (g *OrgGate) catalystRulesAt(root string) ([]orgconstraints.Rule, error) {
	fs, ok := g.Source.(localcore.FileSource)
	if !ok {
		home, err := devconfig.Home()
		if err != nil {
			return nil, err
		}
		fs = localcore.FileSource{Home: home, AgentID: g.Scope.AgentID, Repo: localcore.CheckoutRepo(osUserName(), g.Scope.Checkout)}
	}
	source, _, repo, err := g.autonomousSource(fs, []constraints.FileChange{{}}, []string{root})
	if err != nil {
		return nil, err
	}
	return source.AutonomousRules(repo)
}
