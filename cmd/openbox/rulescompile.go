package main

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/usageanalytics"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/atomicfile"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/machine"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The compile prompt's version; a lock entry records it with the model that
// compiled the rule, and the local class store keys a rule's class by it.
const rulesCompilePromptVersion = lms.RuleCompilePromptVersion

// Lock entries carried over from a typed version-1 rule record this model
// and prompt version.
const (
	migrationModel  = "migration"
	migrationPrompt = "legacy-typed-check"
)

const maxRuleStdin = 256 << 10

// compileRequest is `openbox rules compile --json`'s stdin, and the compile
// part of `rules set`.
type compileRequest struct {
	Rule *compileReference `json:"rule,omitempty"`
	// Replaces names the saved rule an edited text would replace, so the
	// history replay compares the two.
	Replaces  *compileReference   `json:"replaces,omitempty"`
	Text      string              `json:"text"`
	Scope     *ruleScope          `json:"scope,omitempty"`
	Feedback  []celcheck.Feedback `json:"feedback,omitempty"`
	Corrected []celcheck.Example  `json:"corrected,omitempty"`
	Round     int                 `json:"round,omitempty"`
}

type ruleScope struct {
	Paths    []string              `json:"paths"`
	Selector *rulefile.MCPSelector `json:"selector,omitempty"`
}

// checkBraces refuses a path with half a brace (*.{ts), which matches no file
// the developer means. A rule that already holds one still loads and can still
// be switched on and off.
func (s *ruleScope) checkBraces(held ...string) error {
	if s == nil {
		return nil
	}
	for _, p := range s.Paths {
		if !constraints.BalancedBraces(p) && !slices.Contains(held, p) {
			return fmt.Errorf("the path %q has a brace without its other half; write a group as *.{ts,tsx}", p)
		}
	}
	return nil
}

// compileView is what a compile prints: never a rule kind to choose, only
// how OpenBox will check the rule and the examples it ran.
type compileView struct {
	Candidate   *ruleCandidate           `json:"candidate,omitempty"`
	Model       string                   `json:"model,omitempty"`
	Method      string                   `json:"method"`
	Check       map[string]any           `json:"check"`
	Explanation string                   `json:"explanation"`
	Examples    []celcheck.ExampleResult `json:"examples"`
	Reason      string                   `json:"reason,omitempty"`
	// History is the check replayed over recorded tool calls, beside the
	// model's examples (rulestest.go). A preview only: `rules set` ignores it.
	History *replayView `json:"history,omitempty"`
}

// rulesCompiler is the proposer compile and set use; a seam for tests.
var rulesCompiler = func(a *app, root string) celcheck.Proposer {
	return celcheck.HelperProposer(a.ruleClient, rulesSession(root))
}

// The command captures its pair once. Correction rounds use the same client.
func (a *app) startRuleCompile() {
	a.ruleClient = lmsCompiler(nil)
	a.ruleClient.Selection = lms.ResolveDefault(context.Background())
}

var rulesModelID = func(a *app) string {
	if a.ruleClient == nil {
		return ""
	}
	id := a.ruleClient.Selection.Identity()
	if served := a.ruleClient.LastInvocation().Served; served != "" && served != a.ruleClient.Selection.Model {
		id += " (served " + served + ")"
	}
	return id
}

// rulesSession is the helper identity a compile runs under: its own
// session, so no model transcript is shared with a coding session.
func rulesSession(root string) lms.Session {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return lms.Session{Provider: "cli", AgentID: "openbox-rules", CheckoutKey: lms.CheckoutKey(root),
		SessionID: "rules-compile-" + hex.EncodeToString(b[:])}
}

func (a *app) runRulesCompile(args []string) int {
	fs := a.newFlagSet("openbox rules compile")
	asJSON := fs.Bool("json", false, "read {text, scope, feedback} on stdin and print how OpenBox would check it, writing nothing")
	all := fs.Bool("all", false, "compile every rule of the repo and personal files that is not checked yet")
	progress := fs.Bool("progress", false, "stream compilation progress before the preview")
	repoDir := fs.String("repo", "", "the checkout whose rules to compile (default: the current directory)")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 || (!*asJSON && !*all) || (*progress && !*asJSON) {
		return a.errorf("usage: openbox rules compile --json < {text, scope?, feedback?} | openbox rules compile --all")
	}
	root, home, err := rulesPlaces(*repoDir)
	if err != nil {
		return a.errorf("%v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	a.startRuleCompile()
	if *all {
		if code, denied := a.refuseInAgentSession("openbox rules compile --all"); denied {
			return code
		}
		return a.compileAllContext(ctx, root, home, *asJSON)
	}
	var req compileRequest
	if err := readJSONStdin(a.stdin, &req); err != nil {
		return a.errorf("%v", err)
	}
	if err := req.Scope.checkBraces(); err != nil {
		return a.errorf("%v", err)
	}
	if req.Rule != nil {
		return a.previewRecompile(ctx, root, home, req, *progress)
	}
	if *progress {
		ctx = a.compileProgress(ctx, "", "")
	}
	out, err := compileRuleContext(ctx, a, root, req)
	if err != nil {
		return a.errorf("%v", err)
	}
	view := compileView{Model: out.Model, Method: out.Method, Check: out.Check, Explanation: out.Explanation,
		Examples: nonNilExamples(out.Examples), Reason: out.Reason}
	if view.History, err = a.compileHistory(ctx, root, home, req, out.Check); err != nil {
		return a.errorf("%v", err)
	}
	return a.printJSON(view)
}

// compileHistory replays a compiled draft over recorded history, against
// the saved rule it replaces when the request names one. It samples no
// judged rule: that costs judge calls, which `rules test` makes on request.
func (a *app) compileHistory(ctx context.Context, root, home string, req compileRequest, check map[string]any) (*replayView, error) {
	if len(check) == 0 {
		return nil, nil
	}
	defer trace.SetDefault(nil)()
	now := replayNow()
	r := replayRequest{root: root, home: home, since: now.AddDate(0, 0, -devconfig.RetentionDays()), now: now,
		countsOnly: governedSessionMarker(a.getenv) != ""}
	r.rule = draftRule(req.Text, req.Scope, check)
	if req.Replaces != nil {
		existing, err := savedRule(root, home, *req.Replaces)
		if err != nil {
			return nil, err
		}
		r.replaces = &existing
		r.rule.RuleUID, r.rule.Label, r.rule.ScopeType, r.rule.OnViolation = existing.RuleUID, existing.Label, existing.ScopeType, existing.OnViolation
	}
	r.view = replayRuleView{ID: r.rule.Label, Source: "draft", Action: r.rule.OnViolation}
	v, err := replayHistory(ctx, r)
	if err != nil {
		return nil, fmt.Errorf("replay on recorded history: %w", err)
	}
	return v, nil
}

// savedRule is the saved rule ref names, as the hook reads it.
func savedRule(root, home string, ref compileReference) (orgconstraints.Rule, error) {
	lr := loadLocalRules(root, home)
	if lr.Err != nil {
		return orgconstraints.Rule{}, fmt.Errorf("read the rules: %w", lr.Err)
	}
	scope := rulefile.ScopeRepo
	if ref.Personal {
		scope = rulefile.ScopeUser
	}
	for _, r := range lr.Pack.Rules {
		if r.Label == ref.ID && r.ScopeType == scope {
			return r, nil
		}
	}
	// A rule the hook does not serve (not compiled yet, or not active) is
	// read from its file, with no check: it keeps its identity, so the
	// actions marked real for it are still found.
	file, opts, err := ruleEditFile(root, home, ref.Personal, false)
	if err != nil {
		return orgconstraints.Rule{}, err
	}
	fr, err := readCompileRule(file, opts, ref.ID)
	if err != nil {
		return orgconstraints.Rule{}, err
	}
	fr.Status, fr.Check, fr.CheckKind = "active", nil, ""
	if rs := rulefile.UncheckedRules([]rulefile.FileRule{fr}, scope, lr.Repo); len(rs) == 1 {
		return rs[0], nil
	}
	return orgconstraints.Rule{}, fmt.Errorf("rule %q no longer exists; reload the rules", ref.ID)
}

func compileRule(a *app, root string, req compileRequest) (celcheck.Outcome, error) {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return compileRuleContext(ctx, a, root, req)
}

func compileRuleContext(ctx context.Context, a *app, root string, req compileRequest) (celcheck.Outcome, error) {
	var scope []string
	if req.Scope != nil {
		if req.Scope.Selector != nil {
			if err := req.Scope.Selector.Validate(); err != nil {
				return celcheck.Outcome{}, err
			}
		}
		scope = req.Scope.Paths
	}
	if a.ruleClient == nil {
		a.startRuleCompile()
	}
	out, err := celcheck.CompileText(ctx, rulesCompiler(a, root), celcheck.Request{
		Text: req.Text, Scope: scope, Feedback: req.Feedback, Corrected: req.Corrected, Round: req.Round,
	})
	out.ClassifierModel = a.ruleClient.Selection.Identity()
	out.Model = rulesModelID(a)
	return out, err
}

// setRequest is `openbox rules set --json`'s stdin: one rule to add, change
// or remove. id is OpenBox's; it is absent for a new rule. compiled, when
// present, is a compile the developer already saw and accepted.
type setRequest struct {
	// beforeWrite revalidates an enrollment under the repository writer lock.
	beforeWrite func() error
	Recompile   *ruleCandidate      `json:"recompile,omitempty"`
	ID          string              `json:"id,omitempty"`
	Text        string              `json:"text"`
	Scope       *ruleScope          `json:"scope,omitempty"`
	Status      string              `json:"status,omitempty"`
	Owner       string              `json:"owner,omitempty"`
	OnViolation string              `json:"on_violation,omitempty"`
	Reference   string              `json:"reference,omitempty"`
	Remove      bool                `json:"remove,omitempty"`
	Feedback    []celcheck.Feedback `json:"feedback,omitempty"`
	Compiled    *compileView        `json:"compiled,omitempty"`
}

type setView struct {
	FailureBehavior string                   `json:"failure_behavior,omitempty"`
	OnViolation     string                   `json:"on_violation,omitempty"`
	ID              string                   `json:"id"`
	File            string                   `json:"file"`
	LockFile        string                   `json:"lock_file"`
	Removed         bool                     `json:"removed,omitempty"`
	Method          string                   `json:"method,omitempty"`
	Explanation     string                   `json:"explanation,omitempty"`
	Examples        []celcheck.ExampleResult `json:"examples,omitempty"`
	Uncompiled      bool                     `json:"uncompiled,omitempty"`
	Note            string                   `json:"note,omitempty"`
	Converted       bool                     `json:"converted,omitempty"`
	DryRun          bool                     `json:"dry_run,omitempty"`
	RuleFile        string                   `json:"rule_file,omitempty"`
	// Status is the status the save wrote: probation for a new rule that
	// would block, else what the request or the file says.
	Status string `json:"status,omitempty"`
	// stopCode is the exit code of a save its gate stopped.
	stopCode    int
	usageAction string
	// compiled is the rule whose lock entry the save wrote from a compile,
	// so its class is stored once the lock is.
	compiled *rulefile.FileRule
}

func (a *app) runRulesSet(args []string) int {
	fs := a.newFlagSet("openbox rules set")
	asJSON := fs.Bool("json", false, "read one rule as JSON on stdin")
	personal := fs.Bool("personal", false, "change your personal rule file instead of the private repository rule file")
	dryRun := fs.Bool("dry-run", false, "print what would be written and write nothing")
	repoDir := fs.String("repo", "", "the checkout whose rule file to change (default: the current directory)")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if fs.NArg() != 0 || !*asJSON {
		return a.errorf("usage: openbox rules set --json [--personal] [--dry-run] < {id?, text, scope?, ...}")
	}
	root, home, err := rulesPlaces(*repoDir)
	if err != nil {
		return a.errorf("%v", err)
	}
	var req setRequest
	if err := readJSONStdin(a.stdin, &req); err != nil {
		return a.errorf("%v", err)
	}
	file, opts, err := ruleEditFile(root, home, *personal, !*dryRun)
	if err != nil {
		return a.errorf("%v", err)
	}
	if err := req.Scope.checkBraces(); err != nil {
		var held []string
		if rules, _, readErr := readOrConvert(file, opts, &rulelock.File{}); readErr == nil && req.ID != "" {
			for _, r := range rules {
				if r.ID == req.ID {
					held = r.ScopePaths
				}
			}
		}
		if err := req.Scope.checkBraces(held...); err != nil {
			return a.errorf("%v", err)
		}
	}
	// Adding or tightening a rule asks nothing; taking protection away is the
	// developer's alone, and confirmed out of band. Whether a save loosens
	// can depend on how its text compiles, so it is decided after the
	// compile and before anything is written; a save already known to loosen
	// is refused in an agent session before compiling at all.
	const command = "openbox rules set"
	var gate func(outcome *celcheck.Outcome) (int, bool)
	if !*dryRun {
		loosens, err := ruleLoosening(file, opts, req, nil)
		if err != nil {
			return a.errorf("%v", err)
		}
		if len(loosens) > 0 {
			if code, stop := a.refuseInAgentSession(command); stop {
				return code
			}
		}
		gate = func(outcome *celcheck.Outcome) (int, bool) {
			// Enforcing a new rule now skips the probation it would start
			// in: the developer's choice, never an agent's.
			if enforcesNow(req, outcome) {
				if code, stop := a.refuseInAgentSession(command + " (enforce now)"); stop {
					return code, true
				}
			}
			loosens, err := ruleLoosening(file, opts, req, outcome)
			if err != nil {
				return a.errorf("%v", err), true
			}
			if len(loosens) == 0 {
				return exitOK, false
			}
			if code, stop := a.refuseInAgentSession(command); stop {
				return code, true
			}
			if req.ID != "" && req.Scope != nil && req.Scope.Selector != nil && outcome != nil {
				ref := compileReference{ID: req.ID, Personal: *personal}
				preview, err := a.compileHistory(context.Background(), root, home, compileRequest{Text: req.Text, Scope: req.Scope, Replaces: &ref}, outcome.Check)
				if err != nil {
					return a.errorf("%v", err), true
				}
				if preview == nil {
					return a.errorf("missing operation scope preview"), true
				}
				loosens = append([]string{scopePreviewSummary(preview)}, loosens...)
			}
			if ok, code := a.confirmDeveloperLasting(command, weakeningReason("loosen your OpenBox rules", loosens)); !ok {
				return code, true
			}
			return exitOK, false
		}
	}
	view, err := a.setRule(root, home, file, opts, req, *dryRun, gate)
	if errors.Is(err, errSetStopped) {
		return view.stopCode
	}
	if err != nil {
		return a.errorf("%v", err)
	}
	return a.printJSON(view)
}

func scopePreviewSummary(preview *replayView) string {
	d := preview.Diff
	if d == nil || preview.Replayable == 0 {
		return "history unavailable for comparison"
	}
	summary := "history in scope unavailable"
	if d.ScopeCompared == preview.Replayable {
		summary = fmt.Sprintf("history in scope: %d before, %d proposed (MCP identity unknown)", d.PreviousInScope, preview.InScope)
	}
	if d.DecisionsSkipped > 0 {
		summary += ". " + d.Note
	}
	if d.Compared {
		summary = strings.TrimSuffix(summary, ".") + fmt.Sprintf(". Changes: %d newly held, %d newly passed", d.NewlyHeldCount, d.NewlyPassedCount)
	}
	return summary
}

// errSetStopped is a save gate refused: it already reported why, with the
// exit code in setView.stopCode.
var errSetStopped = errors.New("rules set stopped")

// setRule changes one rule and its lock entry together, holding the
// lockfile's lock across both writes. A version-1 file is converted first:
// every rule keeps its id (so its rule_uid) and its old check, carried into
// the lock as CEL.
//
// gate, when set, runs after the compile and before anything is written; a
// stop returns errSetStopped with its exit code in the view.
func (a *app) setRule(root, home, file string, opts rulefile.Options, req setRequest, dryRun bool, gate func(*celcheck.Outcome) (int, bool)) (setView, error) {
	view := setView{File: file, LockFile: rulelock.PathFor(file), DryRun: dryRun}
	if req.Scope != nil && req.Scope.Selector != nil {
		if req.Remove || req.Recompile != nil {
			return view, errors.New("operation scope requires a rule save")
		}
		if err := req.Scope.Selector.Validate(); err != nil {
			return view, err
		}
	}
	if req.Recompile != nil {
		// The candidate is the compile: nothing more runs before the gate.
		if gate != nil {
			if code, stop := gate(nil); stop {
				view.stopCode = code
				return view, errSetStopped
			}
		}
		return a.applyRecompile(file, opts, req, dryRun)
	}
	req.Text = strings.TrimSpace(req.Text)
	if !req.Remove && req.Text == "" {
		return view, errors.New("a rule needs text")
	}
	if !req.Remove && req.Scope == nil {
		req.Scope = placeScope(req.Text)
	}
	if !req.Remove && req.Compiled == nil {
		a.startRuleCompile()
	}
	var outcome *celcheck.Outcome
	if !req.Remove {
		switch {
		case req.Compiled != nil:
			outcome = &celcheck.Outcome{Model: req.Compiled.Model, Method: req.Compiled.Method, Check: req.Compiled.Check, Explanation: req.Compiled.Explanation}
		default:
			cr := compileRequest{Text: req.Text, Scope: req.Scope, Feedback: req.Feedback}
			if out, err := compileRule(a, root, cr); err == nil {
				outcome = &out
			} else {
				view.Uncompiled, view.Note = true, "not checked yet: "+err.Error()+"; `openbox rules compile --all` compiles it later"
			}
		}
	}
	if req.Scope != nil && req.Scope.Selector != nil {
		if outcome == nil {
			return view, errors.New("compile the check before saving an operation scope")
		}
		if _, _, err := rulefile.NormaliseCheck(outcome.Check); err != nil {
			return view, err
		}
		if outcome.Method != rulelock.MethodExact && outcome.Method != rulelock.MethodJudged {
			return view, errors.New("invalid check method")
		}
	}
	if gate != nil {
		if code, stop := gate(outcome); stop {
			view.stopCode = code
			return view, errSetStopped
		}
	}
	model := migrationModel
	if outcome != nil && outcome.Model != "" {
		model = outcome.Model
	}
	err := updateRuleLock(view.LockFile, dryRun, func(lock *rulelock.File) error {
		if req.beforeWrite != nil {
			if err := req.beforeWrite(); err != nil {
				return err
			}
		}
		return applySet(file, opts, home, lock, req, outcome, model, dryRun, &view)
	})
	if err != nil {
		return view, err
	}
	if !dryRun && view.compiled != nil && outcome != nil {
		if err := storeRuleClass(context.Background(), home, file, ruleFileScope(home, file), *view.compiled, *outcome); err != nil {
			view.Note = joinNote(view.Note, "its class was not stored on this machine ("+err.Error()+"); OpenBox checks it against every action until it is")
		}
	}
	if !dryRun {
		view.RuleFile = ""
		usageanalytics.RuleChanged(view.usageAction)
	}
	return view, nil
}

// placeScope is the scope a rule's text names when the request gives none:
// a rule about one folder applies only there ("Use design tokens for every
// colour in example-fe"); the scope is written to the file so the review
// shows it. nil when the text names no complete place.
func placeScope(text string) *ruleScope {
	if globs, complete := celcheck.PlaceGlobs(text); complete && len(globs) > 0 {
		return &ruleScope{Paths: globs}
	}
	return nil
}

// Rule statuses and violation actions from weakest to strongest; an
// advisory or probation rule only tells.
var (
	ruleStatusRank    = map[string]int{"disabled": 0, "draft": 1, "advisory": 2, "probation": 2, "active": 3}
	ruleViolationRank = map[string]int{"warn": 0, "acknowledge": 1, "approve": 2, "block": 3}
)

// ruleLoosening names what req would loosen in the rule file: removing a
// rule, rewriting or correcting an existing rule's text or check, a weaker
// status or action in force, a narrower scope, or a check the caller
// supplies instead of the model's compile. Adding or tightening names
// nothing. outcome is the save's compile, nil before it or when there is
// none.
func ruleLoosening(file string, opts rulefile.Options, req setRequest, outcome *celcheck.Outcome) ([]string, error) {
	var out []string
	if req.Compiled != nil || req.Recompile != nil {
		out = append(out, "a check supplied with the rule")
	}
	if req.ID == "" {
		return out, nil
	}
	rules, _, err := readOrConvert(file, opts, &rulelock.File{})
	if err != nil {
		return nil, err
	}
	idx := slices.IndexFunc(rules, func(r rulefile.V2Rule) bool { return r.ID == req.ID })
	if idx < 0 {
		return out, nil // setRule reports the unknown id
	}
	old := rules[idx]
	if req.Recompile != nil {
		// A recheck changes only the check, whose method can change the
		// action in force (a Block rule rechecked as judged asks).
		oldAction, _, err := actionBefore(file, opts, req.ID)
		if err != nil {
			return nil, err
		}
		newAction := actionInForce(old.OnViolation, req.Recompile.Compiled.Method)
		if rankOf(ruleViolationRank, newAction, "acknowledge") < rankOf(ruleViolationRank, oldAction, "acknowledge") {
			out = append(out, fmt.Sprintf("rule %s on violation %s", req.ID, newAction))
		}
		return out, nil
	}
	if req.Remove {
		return append(out, "remove rule "+req.ID), nil
	}
	if strings.TrimSpace(req.Text) != strings.TrimSpace(old.Text) {
		out = append(out, "rewrite rule "+req.ID)
	} else if len(req.Feedback) > 0 {
		out = append(out, "correct the check of rule "+req.ID)
	}
	// An edit that writes no status keeps the rule's own, so the status
	// compared is the one the save writes.
	if written := cmp.Or(req.Status, old.Status); rankOf(ruleStatusRank, written, "active") < rankOf(ruleStatusRank, old.Status, "active") {
		out = append(out, fmt.Sprintf("rule %s status %s", req.ID, cmp.Or(written, "active")))
	}
	// The action in force before and after the save are compared, not the
	// words in the file: an exact rule that writes no on_violation blocks,
	// and a judged rule that says block asks.
	oldAction, oldMethod, err := actionBefore(file, opts, req.ID)
	if err != nil {
		return nil, err
	}
	newMethod := oldMethod
	switch {
	case outcome != nil:
		newMethod = outcome.Method
	case strings.TrimSpace(req.Text) != strings.TrimSpace(old.Text):
		newMethod = "" // a rewrite with no compile is not checked yet
	}
	// A request that leaves on_violation out keeps the rule's own.
	newAction := actionInForce(cmp.Or(req.OnViolation, old.OnViolation), newMethod)
	if rankOf(ruleViolationRank, newAction, "acknowledge") < rankOf(ruleViolationRank, oldAction, "acknowledge") {
		out = append(out, fmt.Sprintf("rule %s on violation %s", req.ID, newAction))
	}
	scope := req.Scope
	if scope == nil {
		scope = placeScope(req.Text)
	}
	if scope != nil && scope.Selector != nil {
		if err := scope.Selector.Validate(); err != nil {
			return nil, err
		}
		if !sameSelector(scope.Selector, old.Selector) {
			out = append([]string{fmt.Sprintf("restrict rule %s to %s/%s", req.ID, scope.Selector.Server, scope.Selector.Operation)}, out...)
		}
	}
	if scope != nil && narrowsScope(old.ScopePaths, scope.Paths) {
		out = append(out, "narrow the files rule "+req.ID+" covers")
	}
	return out, nil
}

// actionBefore is the action rule id runs now, as the rule loader decides
// it, and how it is checked ("" when it has no check yet).
func actionBefore(file string, opts rulefile.Options, id string) (action, method string, err error) {
	enforced, err := localcore.ReadRuleFile(file, opts)
	if err != nil {
		return "", "", err
	}
	if i := slices.IndexFunc(enforced, func(r rulefile.FileRule) bool { return r.Label == id }); i >= 0 {
		return enforced[i].OnViolation, enforcedMethod(enforced[i]), nil
	}
	return "acknowledge", "", nil
}

// enforcedMethod is how an enforced rule is checked: exact, judged, or ""
// when it has no check yet.
func enforcedMethod(fr rulefile.FileRule) string {
	switch {
	case fr.Uncompiled():
		return ""
	case fr.CheckKind == rulefile.CheckKindJudged:
		return rulelock.MethodJudged
	}
	return rulelock.MethodExact
}

// actionInForce is the action a rule with on_violation written ("" when the
// file writes none) runs when checked by method, as the rule loader decides
// it: an exact rule blocks by default (FileRule.ExactBlocks), and a judged
// rule that says block or approve asks (FileRule.JudgedAsks).
func actionInForce(written, method string) string {
	switch {
	case written == "" && method == rulelock.MethodExact:
		return "block"
	case written == "":
		return "acknowledge"
	case judgedBlocks(written, method):
		return "acknowledge"
	}
	return written
}

func rankOf(ranks map[string]int, v, def string) int {
	if r, ok := ranks[cmp.Or(v, def)]; ok {
		return r
	}
	return -1 // a value the file would refuse counts as weakest
}

// narrowsScope reports a new path list that covers less than the old one:
// any list but "everything" narrows an unscoped rule, and dropping a path
// narrows a scoped one.
func narrowsScope(old, next []string) bool {
	everything := func(p []string) bool { return len(p) == 0 || (len(p) == 1 && p[0] == "**") }
	if everything(next) {
		return false
	}
	if everything(old) {
		return true
	}
	for _, p := range old {
		if !slices.Contains(next, p) {
			return true
		}
	}
	return false
}

// applySet is setRule's change, made while the lockfile's lock is held.
func applySet(file string, opts rulefile.Options, home string, lock *rulelock.File, req setRequest,
	outcome *celcheck.Outcome, model string, dryRun bool, view *setView) error {
	{
		rules, converted, err := readOrConvert(file, opts, lock)
		if err != nil {
			return err
		}
		view.Converted = converted
		taken := map[string]bool{}
		for _, r := range rules {
			taken[r.ID] = true
		}
		idx := -1
		for i, r := range rules {
			if r.ID == req.ID && req.ID != "" {
				idx = i
			}
		}
		if req.Remove {
			if idx < 0 {
				return fmt.Errorf("no rule %q in %s", req.ID, file)
			}
			rules = append(rules[:idx], rules[idx+1:]...)
			view.ID, view.Removed = req.ID, true
			entries := lock.Entries[:0]
			for _, e := range lock.Entries {
				if e.ID != req.ID {
					entries = append(entries, e)
				}
			}
			lock.Entries = entries
			return writeRuleFile(file, rules, dryRun, view)
		}
		if req.ID != "" && idx < 0 {
			return fmt.Errorf("no rule %q in %s; leave id out to add a rule", req.ID, file)
		}
		r := rulefile.V2Rule{ID: req.ID, Text: req.Text, Status: req.Status, Owner: req.Owner, OnViolation: req.OnViolation, Reference: req.Reference}
		// Preserve explicit operation scope when older editors omit it.
		if idx >= 0 {
			r.Selector = rules[idx].Selector
		}
		if req.Scope != nil && req.Scope.Selector != nil {
			r.Selector = req.Scope.Selector
		}
		kept := idx >= 0 && req.OnViolation == ""
		if kept {
			// Left out, on_violation keeps what the file says for this rule.
			r.OnViolation = rules[idx].OnViolation
		}
		if req.Scope != nil && !(len(req.Scope.Paths) == 1 && req.Scope.Paths[0] == "**") {
			r.ScopePaths = req.Scope.Paths
		}
		if r.Selector != nil && r.Selector.Version == 2 {
			if r.OnViolation == "" {
				r.OnViolation = "acknowledge"
			}
			if r.OnViolation != "acknowledge" {
				return errors.New("transfer review requires Ask (on_violation: acknowledge)")
			}
		}
		if kept && judgedBlocks(r.OnViolation, setMethod(r, outcome, opts, *lock)) {
			// A kept block or approve on a judged check already runs as
			// asking: the file says so, rather than refusing the save.
			r.OnViolation = "acknowledge"
			view.Note = joinNote(view.Note, judgedNowAsks)
		}
		if judgedBlocks(r.OnViolation, setMethod(r, outcome, opts, *lock)) {
			return errJudgedBlock
		}
		statusNote := ""
		switch {
		case idx >= 0:
			// An edit keeps the status in the file unless the request names
			// one; only `rules arm` takes a rule out of probation.
			r.Status = cmp.Or(req.Status, rules[idx].Status)
			if rules[idx].Status == statusProbation && cmp.Or(r.Status, "active") == "active" {
				return fmt.Errorf("rule %q is in probation; `openbox rules arm %s` enforces it once its check is compiled", req.ID, req.ID)
			}
		case req.Status == "":
			r.Status, statusNote = creationStatus(r.OnViolation, outcome)
		case enforcesNow(req, outcome):
			statusNote = enforceNowNote
		}
		if r.Status == "active" {
			r.Status = "" // a rule file writes no status for an active rule
		}
		if idx < 0 {
			r.ID = rulefile.SlugID(req.Text, taken)
			view.usageAction = "created"
			rules = append(rules, r)
		} else {
			view.usageAction = changedRule(rules[idx], r)
			rules[idx] = r
		}
		view.ID, view.Status = r.ID, cmp.Or(r.Status, "active")
		if statusNote != "" {
			view.Note = joinNote(view.Note, strings.ReplaceAll(statusNote, "<id>", r.ID))
		}
		// Validate the proposed rule file and lock entry before replacing the
		// active file. In particular, a selector cannot leave an unreadable
		// rule behind if its paths or response are incompatible.
		parsed, err := rulefile.ParseWith(rulefile.MarshalV2(rules), opts)
		if err != nil {
			return err
		}
		if outcome == nil {
			if r.Selector != nil {
				return errors.New("compile the check before saving an operation scope")
			}
			return writeRuleFile(file, rules, dryRun, view)
		}
		for _, fr := range parsed {
			if fr.Label != r.ID {
				continue
			}
			e := rulelock.Entry{Method: outcome.Method, Check: outcome.Check, Explanation: outcome.Explanation}
			if len(req.Feedback) > 0 {
				who := developerName(home)
				e.CorrectedBy = &who
			}
			if err := lock.Put(fr, e, model, rulesCompilePromptVersion); err != nil {
				return err
			}
			view.compiled = &fr
			view.OnViolation = actionInForce(r.OnViolation, outcome.Method)
			timeout := fr.OnTimeout
			if r.OnViolation == "" && outcome.Method == rulelock.MethodExact {
				timeout = "block"
			}
			view.FailureBehavior = ruleFailureBehavior(r.Selector, timeout, view.Status)
		}
		view.Method, view.Explanation, view.Examples = outcome.Method, outcome.Explanation, outcome.Examples
		return writeRuleFile(file, rules, dryRun, view)
	}
}

func sameSelector(a, b *rulefile.MCPSelector) bool {
	return a == b || a != nil && b != nil && *a == *b
}

func changedRule(old, next rulefile.V2Rule) string {
	switch {
	case old.Status == "disabled" && next.Status != "disabled":
		return "enabled"
	case old.Status != "disabled" && next.Status == "disabled":
		return "disabled"
	case old.Text != next.Text || cmp.Or(old.Status, "active") != cmp.Or(next.Status, "active") ||
		old.Owner != next.Owner || old.OnViolation != next.OnViolation || old.Reference != next.Reference ||
		!slices.Equal(old.ScopePaths, next.ScopePaths) || !sameSelector(old.Selector, next.Selector):
		return "edited"
	default:
		return ""
	}
}

// statusProbation is the rule status of a rule Catalyst evaluates and
// records without stopping anything.
const statusProbation = "probation"

// Notes of a save that chose a new rule's status.
const (
	probationNote                = "starts in probation: OpenBox records what it would have stopped and stops nothing until you arm it (`openbox rules arm <id>`); send status \"active\" to enforce it now"
	enforceNowNote               = "enforced now, without probation: a rule in probation records what it would have stopped and stops nothing, and this one stops matching actions from the start"
	uncompiledSkipsProbationNote = "saved active, without probation, because it is not checked yet: if it compiles as an exact check it blocks at once"
)

// creationStatus is the status a new rule is written with when the request
// names none, decided by the action in force after compiling: a rule that
// would block or wait for approval starts in probation; one that warns or
// asks starts active. A rule saved uncompiled starts active, and the note
// says it skips probation when it could block once compiled.
func creationStatus(onViolation string, outcome *celcheck.Outcome) (status, note string) {
	if outcome == nil {
		if onViolation == "" || onViolation == "block" || onViolation == "approve" {
			return "", uncompiledSkipsProbationNote
		}
		return "", ""
	}
	if startsInProbation(onViolation, outcome.Method) {
		return statusProbation, probationNote
	}
	return "", ""
}

// startsInProbation reports a new rule whose action in force blocks or
// waits for approval.
func startsInProbation(onViolation, method string) bool {
	action := actionInForce(onViolation, method)
	return action == "block" || action == "approve"
}

// enforcesNow reports a new rule the request writes active although it
// would start in probation: "Enforce now".
func enforcesNow(req setRequest, outcome *celcheck.Outcome) bool {
	return req.ID == "" && !req.Remove && req.Recompile == nil && req.Status == "active" &&
		outcome != nil && startsInProbation(req.OnViolation, outcome.Method)
}

// errJudgedBlock refuses a rule that would block, or wait for an admin, on
// a judged check: a judged rule cannot tell which files it covers before the
// call runs, so it would refuse every change in the repository.
var errJudgedBlock = errors.New("AI-judged rules can warn or ask, not block")

// judgedBlocks reports an on_violation a judged check may not have: block,
// or approve, which blocks on timeout too.
func judgedBlocks(onViolation, method string) bool {
	return method == rulelock.MethodJudged && (onViolation == "block" || onViolation == "approve")
}

// setMethod is how the rule set writes is checked: the compile's method, or,
// with no compile, the method of the lock entry still fresh for it ("" for
// a rule not checked yet).
func setMethod(r rulefile.V2Rule, outcome *celcheck.Outcome, opts rulefile.Options, lock rulelock.File) string {
	if outcome != nil {
		return outcome.Method
	}
	parsed, err := rulefile.ParseWith(rulefile.MarshalV2([]rulefile.V2Rule{r}), opts)
	if err != nil || len(parsed) != 1 {
		return ""
	}
	if e, fresh := lock.Lookup(parsed[0]); fresh {
		return e.Method
	}
	return ""
}

// judgedNowAsks is the note of a save that wrote acknowledge for a judged
// rule whose file said block or approve.
const judgedNowAsks = "AI-judged rules can't block; When broken is now Ask Me"

// joinNote adds one sentence to a result's note.
func joinNote(note, more string) string {
	if note == "" {
		return more
	}
	return note + "; " + more
}

// A dry run reads the current lockfile and applies changes in memory.
func updateRuleLock(path string, dryRun bool, change func(*rulelock.File) error) error {
	if !dryRun {
		return rulelock.Update(path, change)
	}
	current, err := rulelock.Read(path)
	if err != nil {
		return err
	}
	return change(&current)
}

// readOrConvert reads the rule file as version-2 rules. A missing file is
// empty; a version-1 file is converted and each old check is put in the
// lock as a CEL check marked corrected_by migration.
func readOrConvert(file string, opts rulefile.Options, lock *rulelock.File) ([]rulefile.V2Rule, bool, error) {
	raw, err := os.ReadFile(file)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read %s: %w", file, err)
	}
	parsed, err := rulefile.ParseWith(raw, opts)
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", file, err)
	}
	if len(parsed) == 0 || parsed[0].Format == 2 {
		out := make([]rulefile.V2Rule, 0, len(parsed))
		for _, fr := range parsed {
			out = append(out, rulefile.AsV2(fr, opts.Owner))
		}
		return out, false, nil
	}
	converted, checks := rulefile.ConvertV1(parsed)
	migrated, err := rulefile.ParseWith(rulefile.MarshalV2(converted), opts)
	if err != nil {
		return nil, false, fmt.Errorf("convert %s: %w", file, err)
	}
	who := rulelock.CorrectedByMigration
	for _, fr := range migrated {
		old := checks[fr.Label]
		e := rulelock.Entry{Method: rulelock.MethodExact, CorrectedBy: &who, Explanation: "Carried over from the rule's typed check."}
		if expr, err := celcheck.FromLegacy(old); err == nil {
			e.Check = map[string]any{"engine": celcheck.EngineCEL, "input_version": 1, "expr": expr}
		} else {
			// A judged typed rule has no exact form; it stays judged.
			e.Method, e.Check = rulelock.MethodJudged, old
		}
		if err := lock.Put(fr, e, migrationModel, migrationPrompt); err != nil {
			return nil, false, fmt.Errorf("convert %s: rule %s: %w", file, fr.Label, err)
		}
	}
	return converted, true, nil
}

func writeRuleFile(file string, rules []rulefile.V2Rule, dryRun bool, view *setView) error {
	data := rulefile.MarshalV2(rules)
	view.RuleFile = string(data)
	if dryRun {
		return nil
	}
	dirMode, fileMode := ruleFileModes(file)
	if err := os.MkdirAll(filepath.Dir(file), dirMode); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(file), err)
	}
	if err := atomicfile.Write(file, data, fileMode); err != nil {
		return fmt.Errorf("write %s: %w", file, err)
	}
	return nil
}

// ruleFileModes keeps the Git rule store and the developer's personal rules private.
// Non-Git directories retain their existing file mode.
func ruleFileModes(file string) (dir, mode os.FileMode) {
	if rulefile.InPrivateRepoStore(file) {
		return 0o700, 0o600
	}
	if home, err := devconfig.Home(); err == nil {
		if rel, err := filepath.Rel(home, file); err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return 0o700, 0o600
		}
	}
	return 0o755, 0o644
}

// compileAll retains the legacy array output.
func (a *app) compileAll(root, home string) int {
	return a.compileAllContext(context.Background(), root, home, false)
}

func ruleEditFile(root, home string, personal, write bool) (string, rulefile.Options, error) {
	if personal {
		return filepath.Join(home, localcore.UserRuleFile), localcore.UserRuleOptions(home), nil
	}
	resolve := localcore.PreviewRepoRulePath
	if write {
		resolve = localcore.PrepareRepoRulePath
	}
	path, err := resolve(root)
	return path, rulefile.Options{}, err
}

// rulesPlaces is the checkout holding the current directory and the
// OpenBox home.
func rulesPlaces(repo string) (root, home string, err error) {
	cwd, err := rulesDir(repo)
	if err != nil {
		return "", "", err
	}
	root, err = sessionstate.CanonicalCheckout(cwd)
	if err != nil {
		root = cwd
	}
	home, err = devconfig.Home()
	return root, home, err
}

// developerName is who a correction is recorded under: the local developer
// identity, else the OS user.
func developerName(home string) string {
	if id, err := identity.Load(home); err == nil && id.DeveloperDID != "" {
		return id.DeveloperDID
	}
	if u := localOSUser(); u != "" {
		return u
	}
	return localcore.DefaultUserOwner
}

func readJSONStdin(r io.Reader, v any) error {
	if r == nil {
		return errors.New("nothing on stdin")
	}
	raw, err := io.ReadAll(io.LimitReader(r, maxRuleStdin+1))
	if err != nil {
		return fmt.Errorf("read stdin: %w", err)
	}
	if len(raw) > maxRuleStdin {
		return fmt.Errorf("stdin is larger than %d bytes", maxRuleStdin)
	}
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("stdin is not the expected JSON: %w", err)
	}
	return nil
}

// printJSON prints one rule verb's result as a single line carrying
// schema_version, the shape the desktop app reads.
func (a *app) printJSON(v any) int {
	if err := machine.Document(a.stdout, v); err != nil {
		return a.errorf("print: %v", err)
	}
	return exitOK
}

// printJSONArray prints `rules compile --all`'s per-file results, which no
// program reads, as indented JSON.
func (a *app) printJSONArray(v any) int {
	enc := json.NewEncoder(a.stdout)
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return a.errorf("print: %v", err)
	}
	return exitOK
}

func nonNilExamples(e []celcheck.ExampleResult) []celcheck.ExampleResult {
	if e == nil {
		return []celcheck.ExampleResult{}
	}
	return e
}
