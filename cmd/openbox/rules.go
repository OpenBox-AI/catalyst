package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
)

const rulesUsage = "usage: openbox rules show --provider <claude-code|codex|muse> [--json]\n" +
	"       openbox rules show --local [--repo <root>] [--json]   (the default in standalone mode)\n" +
	"       openbox rules compile --json < {text, scope?, feedback?}   (prints how OpenBox would check it)\n" +
	"       openbox rules compile --all          (compiles every rule not checked yet)\n" +
	"       openbox rules set --json [--personal] [--dry-run] < {id?, text, scope?, ...}\n" +
	"       openbox rules test <rule-id> | --draft <sentence> [--paths <globs>] [--since 7d] [--json]   (replays a rule over recorded history)\n" +
	"       openbox rules verify-legacy --input <migrated-rules.json>\n" +
	"       " + modeUsage + " [--personal] [--repo <root>] [--json]\n" +
	"       openbox rules arm <rule-id> [--personal] [--repo <root>] [--json]   (enforces a rule in probation)\n" +
	"       openbox rules confirm-real <rule-id> <action-id> [--personal] [--repo <root>] [--json]   (an action it should have stopped)"

// rulesView contains only authored rules and their suppressions. Session goals,
// local constraints and shared-context records belong to other views.
type rulesView struct {
	Provider     string                       `json:"provider"`
	Repo         string                       `json:"repo"`
	AgentID      string                       `json:"agent_id"`
	FetchedAt    time.Time                    `json:"fetched_at"`
	Generation   int64                        `json:"generation"`
	Rules        []orgconstraints.Rule        `json:"rules"`
	Suppressions []orgconstraints.Suppression `json:"suppressions"`
}

func (a *app) runRules(args []string) int {
	if len(args) > 0 && args[0] == "candidates" {
		return a.runRuleCandidates(args[1:])
	}
	if len(args) == 1 && (args[0] == "--help" || args[0] == "-h" || args[0] == "help") {
		fmt.Fprintln(a.stdout, rulesUsage)
		fmt.Fprintln(a.stdout, "       openbox rules candidates --provider <codex|claude-code|muse> [--repo <directory>] [--confirm <id>] [--json]")
		return exitOK
	}
	if len(args) > 0 && args[0] == "compile" {
		return a.runRulesCompile(args[1:])
	}
	if len(args) > 0 && args[0] == "set" {
		return a.runRulesSet(args[1:])
	}
	if len(args) > 0 && args[0] == "test" {
		return a.runRulesTest(args[1:])
	}
	if len(args) > 0 && args[0] == "verify-legacy" {
		return a.runRulesVerifyLegacy(args[1:])
	}
	if len(args) > 0 && args[0] == "mode" {
		return a.runRulesMode(args[1:])
	}
	if len(args) > 0 && args[0] == "scope" {
		return a.runRulesScope(args[1:])
	}
	if len(args) > 0 && args[0] == "arm" {
		return a.runRulesArm(args[1:])
	}
	if len(args) > 0 && args[0] == "confirm-real" {
		return a.runRulesConfirmReal(args[1:])
	}
	if len(args) == 0 || args[0] != "show" {
		return a.errorf("%s", rulesUsage)
	}
	fs := a.newFlagSet("openbox rules show")
	tool := fs.String("provider", "", "the registered tool whose OpenBox rules to fetch")
	asJSON := fs.Bool("json", false, "print rules and suppressions as JSON")
	local := fs.Bool("local", false, "show the repo and personal rule files instead of the OpenBox server's rules")
	repoDir := fs.String("repo", "", "the checkout to show rules for (default: the current directory)")
	if code, ok := parseFlags(fs, args[1:]); !ok {
		return code
	}
	if fs.NArg() != 0 {
		return a.errorf("`openbox rules show` takes no positional arguments")
	}
	if *local || devconfig.Standalone() {
		return a.runRulesLocal(*asJSON, *repoDir)
	}
	if !slices.Contains(provider.Supported(), *tool) {
		return a.errorf("choose --provider %s", strings.Join(provider.Supported(), "|"))
	}
	cwd, err := rulesDir(*repoDir)
	if err != nil {
		return a.errorf("%v", err)
	}
	checkout, err := sessionstate.CanonicalCheckout(cwd)
	if err != nil {
		return a.errorf("find repository: %v", err)
	}
	repo := orgconstraints.CanonicalRepo(obgit.Git{Dir: checkout}.CanonicalRemote())
	if repo == "" {
		return a.errorf("run this inside a Git repository with a canonical origin remote (host/owner/repo)")
	}

	// Bind the explicit tool just as its hook does, including OPENBOX_CONFIG
	// and environment overrides. Never borrow a different tool's identity.
	release, err := devconfig.BindProvider(*tool)
	if err != nil {
		return a.errorf("%v", err)
	}
	defer release()
	creds, err := hookflow.ResolveCredentials()
	if err != nil {
		return a.errorf("load %s identity: %v", *tool, err)
	}
	cl, err := creds.NewClient(nil)
	if err != nil {
		return a.errorf("connect to OpenBox: %v", err)
	}
	home, err := devconfig.Home()
	if err != nil {
		return a.errorf("%v", err)
	}
	cache := orgconstraints.Cache{
		Dir: filepath.Join(home, "constraint-packs", *tool), Provider: *tool, AgentID: creds.AgentID,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Explicit inspection always checks the server, even inside the hook's
	// cache window. An unavailable server is an error, never a stale listing.
	cached, err := cache.Current(ctx, cl, repo, branchTicket(checkout), true)
	if err != nil {
		return a.errorf("fetch OpenBox rules: %v", err)
	}
	v := rulesView{
		Provider: *tool, Repo: repo, AgentID: creds.AgentID, FetchedAt: cached.FetchedAt,
		Generation: cached.Pack.Generation, Rules: cached.Pack.Rules, Suppressions: cached.Pack.Suppressions,
	}
	if v.Rules == nil {
		v.Rules = []orgconstraints.Rule{}
	}
	if v.Suppressions == nil {
		v.Suppressions = []orgconstraints.Suppression{}
	}
	if *asJSON {
		if err := machine.Document(a.stdout, v); err != nil {
			return a.errorf("print rules: %v", err)
		}
		return exitOK
	}
	fmt.Fprintf(a.stdout, "OpenBox rules for %s\nProvider: %s\nFetched: %s\nGeneration: %d\n",
		v.Repo, v.Provider, v.FetchedAt.Format(time.RFC3339), v.Generation)
	if len(v.Rules) == 0 {
		fmt.Fprintln(a.stdout, "\nNo OpenBox rules apply to this repository.")
		return exitOK
	}
	printRuleTable(a.stdout, v.Rules, v.Suppressions, nil, nil)
	return exitOK
}

// printRuleTable prints one block per rule with its suppressions. source,
// when set, names the file a rule came from; note, when set, says why a
// rule's action in force differs from the one its file writes.
func printRuleTable(w io.Writer, rules []orgconstraints.Rule, suppressions []orgconstraints.Suppression, source, note func(orgconstraints.Rule) string) {
	for _, rule := range rules {
		fmt.Fprintf(w, "\n%s [%s]\n", rule.Label, rule.Status)
		row := func(label, value string) {
			fmt.Fprintf(w, "  %s: %s\n", label, strings.ReplaceAll(value, "\n", "\n    "))
		}
		row("Instruction", rule.Instruction)
		scope := rule.ScopeType
		if rule.ScopeRef != "" {
			scope += " " + rule.ScopeRef
		}
		row("Scope", scope)
		row("Trigger", compactRuleJSON(rule.Trigger))
		row("Check", compactRuleJSON(rule.Check))
		row("On violation", ruleActionLabel(rule.OnViolation))
		if note != nil {
			if n := note(rule); n != "" {
				row("Note", n)
			}
		}
		row("If check unavailable", ruleActionLabel(rule.OnTimeout))
		switch rule.Status {
		case "advisory":
			row("Enforcement", "advisory only; the configured action applies when active")
		case "probation":
			row("Enforcement", "in probation: checked on every call and recorded, stopping nothing until armed")
		}
		row("Rule ID", rule.RuleUID)
		if source != nil {
			row("Source", source(rule))
		}
		for _, s := range suppressions {
			if s.RuleUID == rule.RuleUID && s.RuleRevisionUID == rule.RuleRevisionUID {
				row("Suppression", fmt.Sprintf("%s (%s, fingerprint %s)", s.Path, s.CheckKind, s.Fingerprint))
			}
		}
	}
}

func compactRuleJSON(raw json.RawMessage) string {
	var b bytes.Buffer
	if len(raw) == 0 || json.Compact(&b, raw) != nil {
		return "not specified"
	}
	return b.String()
}

func ruleActionLabel(action string) string {
	switch action {
	case "approve":
		return "require admin approval"
	case "block":
		return "block"
	case "acknowledge":
		return "require developer acknowledgement"
	case "warn":
		return "warn and continue"
	case "allow":
		return "allow"
	default:
		return action
	}
}

// localRuleFile is one rule file the standalone verdict source reads, and
// its readiness: missing (no rules), ready, ready-empty, or failed with the
// parse error. A failed file blocks every governed call.
type localRuleFile struct {
	Scope     string `json:"scope"`
	Path      string `json:"path"`
	Readiness string `json:"readiness"`
	Rules     int    `json:"rules"`
	Error     string `json:"error,omitempty"`
}

const localRuleMissing = "missing"

// localRules is what the hook's local verdict source would read for one
// working directory: the same checkout root, canonical repo, rule files and
// local identity.
type localRules struct {
	Repo    string
	Root    string
	Home    string
	AgentID string
	Files   []localRuleFile
	Pack    orgconstraints.Pack
	// Err is set when the merged pack cannot be built; Files then names the
	// failed file when one is to blame.
	Err error
}

// loadLocalRules reads the rule files the way the standalone hook does:
// the checkout holding cwd (cwd itself outside Git), its canonical origin
// or the local repo name, and localcore.FileSource for the merged pack.
func loadLocalRules(cwd, home string) localRules {
	root, err := sessionstate.CanonicalCheckout(cwd)
	if err != nil {
		root = cwd
	}
	lr := localRules{Root: root, Home: home}
	lr.Repo = orgconstraints.CanonicalRepo(obgit.Git{Dir: root}.CanonicalRemote())
	if lr.Repo == "" {
		lr.Repo = localcore.CheckoutRepo(localOSUser(), root)
	}
	if id, err := identity.Load(home); err == nil {
		lr.AgentID = id.AgentID
	}
	repoPath, repoErr := localcore.RepoRulePath(root)
	for _, f := range []struct {
		scope, path string
		src         localcore.FileSource
		resolveErr  error
	}{
		{rulefile.ScopeRepo, repoPath, localcore.FileSource{RepoRoot: root, AgentID: lr.AgentID}.WithResolvedRepoFile(repoPath), repoErr},
		{rulefile.ScopeUser, filepath.Join(home, localcore.UserRuleFile), localcore.FileSource{Home: home, AgentID: lr.AgentID}, nil},
	} {
		file := localRuleFile{Scope: f.scope, Path: f.path}
		if f.resolveErr != nil {
			file.Readiness, file.Error = decide.ReadinessFailed, ruleFileReason(f.resolveErr)
		} else if _, err := os.Lstat(f.path); errors.Is(err, fs.ErrNotExist) {
			file.Readiness = localRuleMissing
		} else if p, err := f.src.Pack(lr.Repo); err != nil {
			file.Readiness, file.Error = decide.ReadinessFailed, ruleFileReason(err)
		} else {
			file.Readiness, file.Rules = p.Readiness, len(p.Rules)
		}
		lr.Files = append(lr.Files, file)
	}
	if repoErr != nil {
		lr.Err = repoErr
	} else {
		src := localcore.FileSource{RepoRoot: root, Home: home, AgentID: lr.AgentID, Repo: lr.Repo}.WithResolvedRepoFile(repoPath)
		lr.Pack, lr.Err = src.Pack(lr.Repo)
	}
	return lr
}

// ruleFileReason is a pack error without the file path, which the caller
// prints next to it.
func ruleFileReason(err error) string {
	var rfe *localcore.RuleFileError
	if errors.As(err, &rfe) {
		return rfe.Err.Error()
	}
	return err.Error()
}

// failed is the first failed rule file, or nil.
func (lr localRules) failed() *localRuleFile {
	for i := range lr.Files {
		if lr.Files[i].Readiness == decide.ReadinessFailed {
			return &lr.Files[i]
		}
	}
	return nil
}

// sourceFile names the rule file a rule was read from.
func (lr localRules) sourceFile(r orgconstraints.Rule) string {
	for _, f := range lr.Files {
		if f.Scope == r.ScopeType {
			return f.Path
		}
	}
	return r.ScopeType
}

// localOSUser is the login name the local repo name is keyed on, as the
// hook resolves it.
func localOSUser() string {
	for _, env := range []string{"USER", "USERNAME"} {
		if u := os.Getenv(env); u != "" {
			return u
		}
	}
	if u, err := user.Current(); err == nil {
		return u.Username
	}
	return ""
}

// localRuleEntry is a rule with the file it came from and how OpenBox
// checks it.
type localRuleEntry struct {
	FailureBehavior string `json:"failure_behavior,omitempty"`
	orgconstraints.Rule
	*LocalModeView
	SourceFile string `json:"source_file"`
	// Authority is repo or personal: which file the app may edit.
	Authority string `json:"authority"`
	// Method is exact, judged, or uncompiled (not checked yet; not served).
	Method      string  `json:"method"`
	Explanation string  `json:"explanation"`
	CorrectedBy *string `json:"corrected_by"`
	// OnViolationWritten is on_violation as the rule file writes it, "" when
	// it writes none; on_violation is always the action in force now, a
	// default included.
	OnViolationWritten string `json:"on_violation_written"`
	// Note says why the action enforced differs from the one written, when
	// it does.
	Note string `json:"note,omitempty"`
	// Class is read-only: what compilation on this machine said about where
	// the rule applies (action, workflow or unclear), or "not classified
	// yet". Catalyst does not check a judged workflow rule against each
	// action; the agent is reminded of it instead (hookflow.LocalRuleClass).
	Class string `json:"class"`
	// Probation is a rule in probation as the retained trace measured it:
	// the counter, the arming offer and the reminder. Absent for any other
	// rule, and in an agent session.
	Probation *probationView `json:"probation,omitempty"`
}

// Rule check methods `rules show --local` reports.
const (
	ruleMethodExact      = "exact"
	ruleMethodJudged     = "judged"
	ruleMethodUncompiled = "uncompiled"
)

// ruleChecks is what the lockfiles say about each rule: its entry by rule
// file and id, and the version-2 rules with no fresh entry.
type ruleChecks struct {
	entries    map[string]map[string]rulelock.Entry
	uncompiled []localRuleEntry
	// written is each rule file's rules as written, by file and id.
	written map[string]map[string]rulefile.FileRule
}

// readRuleChecks reads each existing rule file's lockfile. A file that
// cannot be read is skipped: its readiness already reports why.
func readRuleChecks(files []localRuleFile, home string) ruleChecks {
	rc := ruleChecks{entries: map[string]map[string]rulelock.Entry{}, written: map[string]map[string]rulefile.FileRule{}}
	for _, f := range files {
		raw, err := os.ReadFile(f.Path)
		if err != nil {
			continue
		}
		opts := rulefile.Options{}
		if f.Scope == rulefile.ScopeUser {
			opts = localcore.UserRuleOptions(home)
		}
		rules, err := rulefile.ParseWith(raw, opts)
		if err != nil || len(rules) == 0 {
			continue
		}
		rc.written[f.Path] = map[string]rulefile.FileRule{}
		for _, r := range rules {
			rc.written[f.Path][r.Label] = r
		}
		if rules[0].Format != 2 {
			continue
		}
		lock, err := rulelock.Read(rulelock.PathFor(f.Path))
		if err != nil {
			continue
		}
		byID := map[string]rulelock.Entry{}
		for _, e := range lock.Entries {
			byID[e.ID] = e
		}
		rc.entries[f.Path] = byID
		uncompiled := lock.Uncompiled(rules)
		for _, r := range rules {
			if !slices.Contains(uncompiled, r.Label) {
				continue
			}
			rc.uncompiled = append(rc.uncompiled, localRuleEntry{
				Rule: orgconstraints.Rule{ScopeType: f.Scope, Label: r.Label, Status: r.Status, Instruction: r.Instruction, Owner: r.Owner,
					OnViolation: r.OnViolation},
				SourceFile: f.Path, Authority: ruleAuthority(f.Scope), Method: ruleMethodUncompiled,
				OnViolationWritten: writtenAction(r),
			})
		}
	}
	return rc
}

// describe sets how a served rule is checked; a judged check only asks.
func (rc ruleChecks) describe(e *localRuleEntry) {
	e.Method = ruleMethodExact
	if e.CheckKind == ruleMethodJudged {
		e.Method = ruleMethodJudged
	}
	if entry, ok := rc.entries[e.SourceFile][e.Label]; ok {
		e.Explanation, e.CorrectedBy = entry.Explanation, entry.CorrectedBy
	}
	if w, ok := rc.written[e.SourceFile][e.Label]; ok {
		e.OnViolationWritten = writtenAction(w)
		e.FailureBehavior = ruleFailureBehavior(w.Trigger.Selector, e.OnTimeout, e.Status)
		switch fromFile := actionInForce(e.OnViolationWritten, e.Method); {
		case e.Method == ruleMethodJudged && (w.OnViolation == "block" || w.OnViolation == "approve"):
			e.Note = rulefile.JudgedCannotBlock
		case e.OnViolation != fromFile:
			// The other file's rule with this id is stricter, and a label is
			// decided once, at the stricter action (tighten).
			other := "Your personal rule"
			if e.ScopeType == rulefile.ScopeUser {
				other = "The repository's rule"
			}
			e.Note = fmt.Sprintf("%s with the same id makes this %s.", other, actionName(e.OnViolation))
		}
	}
}

// actionName is an on_violation as the app names it.
func actionName(action string) string {
	switch action {
	case "warn":
		return "Warn"
	case "acknowledge":
		return "Ask Me"
	case "approve":
		return "Approval Required"
	case "block":
		return "Block"
	}
	return action
}

// writtenAction is the on_violation a rule file writes for fr, "" for none.
func writtenAction(fr rulefile.FileRule) string {
	if fr.OnViolationDefault {
		return ""
	}
	return fr.OnViolation
}

// ruleAuthority names who wrote a local rule.
func ruleAuthority(scopeType string) string {
	if scopeType == "repo" {
		return "repo"
	}
	return "personal"
}

// rulesDir is the checkout rules are shown for: --repo when given (the app
// has no working directory), else the current directory.
func rulesDir(repo string) (string, error) {
	if repo != "" {
		if !filepath.IsAbs(repo) {
			return "", fmt.Errorf("--repo must be an absolute path, got %q", repo)
		}
		return repo, nil
	}
	cwd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("read current directory: %v", err)
	}
	return cwd, nil
}

type localRulesView struct {
	Mode         string                       `json:"mode"`
	Repo         string                       `json:"repo"`
	AgentID      string                       `json:"agent_id"`
	Files        []localRuleFile              `json:"files"`
	Error        string                       `json:"error,omitempty"`
	Rules        []localRuleEntry             `json:"rules"`
	Suppressions []orgconstraints.Suppression `json:"suppressions"`
}

// runRulesLocal prints the effective repo and personal rule pack, each
// rule's source file, the developer's suppressions and each file's
// readiness. A failed file exits 1: every governed call is blocked until
// it is fixed.
func (a *app) runRulesLocal(asJSON bool, repoDir string) int {
	cwd, err := rulesDir(repoDir)
	if err != nil {
		return a.errorf("%v", err)
	}
	home, err := devconfig.Home()
	if err != nil {
		return a.errorf("%v", err)
	}
	lr := loadLocalRules(cwd, home)
	v := localRulesView{Mode: "local", Repo: lr.Repo, AgentID: lr.AgentID, Files: lr.Files,
		Rules: []localRuleEntry{}, Suppressions: []orgconstraints.Suppression{}}
	if lr.Err != nil {
		v.Error = lr.Err.Error()
	} else {
		byRevision := map[string]string{}
		checks := readRuleChecks(lr.Files, home)
		probation := probationOf(a.getenv, home, lr.Pack.Rules, lr.sourceFile, probationNow())
		for _, r := range lr.Pack.Rules {
			e := localRuleEntry{Rule: r, SourceFile: lr.sourceFile(r), Authority: ruleAuthority(r.ScopeType), Probation: probation[r.RuleRevisionUID]}
			checks.describe(&e)
			s := hookflow.LocalRuleSetting(home, e.SourceFile, r)
			e.Class = s.Class
			if e.Method == ruleMethodJudged {
				e.LocalModeView = modeView(s, r)
			}
			v.Rules = append(v.Rules, e)
			byRevision[r.RuleRevisionUID] = r.RuleUID
		}
		for _, e := range checks.uncompiled {
			// Only a compile classifies a rule.
			e.Class = hookflow.RuleClassUnclassified
			v.Rules = append(v.Rules, e)
		}
		for _, s := range localcore.OpenAckStore(home, devconfig.RetentionWindow()).Suppressions(lr.Repo) {
			v.Suppressions = append(v.Suppressions, orgconstraints.Suppression{RuleUID: byRevision[s.RuleRevisionUID],
				RuleRevisionUID: s.RuleRevisionUID, Path: s.Path, CheckKind: s.CheckKind, Fingerprint: s.Fingerprint})
		}
	}
	code := exitOK
	if lr.Err != nil {
		code = exitError
	}
	if asJSON {
		if err := machine.Document(a.stdout, v); err != nil {
			return a.errorf("print rules: %v", err)
		}
		return code
	}
	fmt.Fprintf(a.stdout, "OpenBox rules for %s (local rule files)\n", v.Repo)
	if v.AgentID != "" {
		fmt.Fprintf(a.stdout, "Agent: %s\n", v.AgentID)
	}
	var unchecked []localRuleEntry
	for _, e := range v.Rules {
		if e.Method == ruleMethodUncompiled {
			unchecked = append(unchecked, e)
		}
	}
	fmt.Fprintln(a.stdout, "Rule files:")
	for _, f := range v.Files {
		switch f.Readiness {
		case decide.ReadinessFailed:
			fmt.Fprintf(a.stdout, "  %s: %s (failed)\n    %s\n", f.Scope, f.Path, f.Error)
		case localRuleMissing:
			fmt.Fprintf(a.stdout, "  %s: %s (missing)\n", f.Scope, f.Path)
		default:
			n := 0
			for _, e := range unchecked {
				if e.SourceFile == f.Path {
					n++
				}
			}
			extra := ""
			if n > 0 {
				extra = fmt.Sprintf(", %d not checked yet", n)
			}
			fmt.Fprintf(a.stdout, "  %s: %s (%s, %s%s)\n", f.Scope, f.Path, f.Readiness, plural(f.Rules, "rule"), extra)
		}
	}
	if lr.Err != nil {
		if lr.failed() == nil {
			fmt.Fprintf(a.stdout, "\nYour rule files could not be combined: %v\n", lr.Err)
		}
		fmt.Fprintln(a.stdout, "\nevery governed call is blocked until this file is fixed")
		return code
	}
	if len(v.Rules) == 0 {
		fmt.Fprintln(a.stdout, "\nNo rules apply to this repository.")
		return code
	}
	notes := map[string]string{}
	for _, e := range v.Rules {
		note := e.Note
		if e.LocalModeView != nil {
			note = strings.TrimSpace(note + "\n" + e.description())
		}
		notes[e.RuleRevisionUID] = note
	}
	printRuleTable(a.stdout, lr.Pack.Rules, v.Suppressions, lr.sourceFile, func(r orgconstraints.Rule) string { return notes[r.RuleRevisionUID] })
	for _, e := range unchecked {
		fmt.Fprintf(a.stdout, "\n%s [not checked yet]\n", e.Label)
		fmt.Fprintf(a.stdout, "  Instruction: %s\n", strings.ReplaceAll(e.Instruction, "\n", "\n    "))
		fmt.Fprintf(a.stdout, "  Source: %s\n", e.SourceFile)
		fmt.Fprintln(a.stdout, "  Fix: `openbox rules compile --all` compiles it with the configured model; until then OpenBox tells the agent the rule but cannot check it")
	}
	printProbation(a.stdout, probationEntries(a.getenv, v.Rules))
	return code
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

// Describe the rule's own fallback. Other independent rules still apply.
func ruleFailureBehavior(selector *rulefile.MCPSelector, timeout, status string) string {
	if status == statusProbation {
		return "Report only during probation."
	}
	if status != "active" && status != "" {
		return "Inactive."
	}
	if selector != nil && selector.Version == 2 {
		return "Hold when transfer evidence is missing or stale."
	}
	switch timeout {
	case "block":
		return "Block if the check is unavailable."
	case "allow":
		return "Allow if the check is unavailable."
	case "acknowledge", "approve":
		return "Request review if the check is unavailable."
	}
	return ""
}
