package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// `openbox rules test` replays one rule over the tool calls the local store
// recorded: what it would have done to them, on which days, and which calls
// could not be replayed. It is a pure read. The rule is evaluated by the same
// pieces the Catalyst pre-action pass uses (hookflow.ReplayRule); the store
// is opened read-only (readindex.OpenReadOnly), so nothing is ingested,
// migrated or written; no trace record is emitted (the dispatcher skips the
// command's process records, and the run disables the trace writer); and no
// measured mode, earned state or environment variable changes.
//
// A replay is evidence about recorded history, never a guarantee: the
// window and how many calls were and were not replayable are always
// printed first, and an empty result is never called safe.

const rulesTestUsage = "usage: openbox rules test <rule-id> [--draft <sentence> [--paths <globs>]] [--since 7d] [--repo <root>] [--json]\n" +
	"       openbox rules test --draft <sentence> [--paths <globs>] [--since 7d] [--repo <root>] [--json]"

// replayMinHistory is how many replayable calls a replay needs before its
// counts mean much; below it the result says "not enough history". It is the
// evaluation count a rule needs before it is offered for arming.
const replayMinHistory = 20

// replayJudgedSample caps how many calls a judged rule is replayed over:
// each one is a judge call.
const replayJudgedSample = 10

// replayMaxListed caps the matching calls listed (the counts cover all).
const replayMaxListed = 50

// Replay statuses.
const (
	replayReplayed     = "replayed"
	replayCaptureOff   = "capture_off"
	replayNotEnough    = "not_enough_history"
	replayUnsupported  = "unsupported"
	replayWorkflowOnly = "not_checked_per_action"
)

// The fixed wording of the honest empties.
const (
	replayCaptureOffText = "content capture is off, nothing to replay"
	replayNoEvidenceText = "no recorded evidence for this rule"
)

type replayRuleView struct {
	ID     string `json:"id"`
	Source string `json:"source"` // rule or draft
	Method string `json:"method"`
	Action string `json:"action,omitempty"`
}

// replayNotReplayable counts the calls a replay could not evaluate, by why.
type replayNotReplayable struct {
	Total      int `json:"total"`
	CaptureOff int `json:"capture_off"`
	Private    int `json:"private"`
	NoInput    int `json:"no_input"`
}

type replayMatch struct {
	At       time.Time `json:"at"`
	Provider string    `json:"provider"`
	Tool     string    `json:"tool"`
	Action   string    `json:"action"`
	HeldThen bool      `json:"held_then"`
	// MarkedReal is set when the developer declined this rule's hold of the
	// action: the rule was right.
	MarkedReal bool `json:"marked_real,omitempty"`
}

type replayJudged struct {
	Cap        int    `json:"cap"`
	Sampled    int    `json:"sampled"`
	Undecided  int    `json:"undecided"`
	JudgeCalls int    `json:"judge_calls"`
	Note       string `json:"note"`
}

// replayDiff compares the rule with the one it replaces, call by call.
type replayDiff struct {
	// Only action scope can be compared without invoking a judged check.
	PreviousInScope   int           `json:"previous_in_scope,omitempty"`
	ScopeCompared     int           `json:"scope_compared,omitempty"`
	Replaces          string        `json:"replaces"`
	Compared          bool          `json:"compared"`
	DecisionsCompared int           `json:"decisions_compared,omitempty"`
	DecisionsSkipped  int           `json:"decisions_skipped,omitempty"`
	Note              string        `json:"note,omitempty"`
	NewlyHeldCount    int           `json:"newly_held_count"`
	NewlyPassedCount  int           `json:"newly_passed_count"`
	NewlyHeld         []replayMatch `json:"newly_held,omitempty"`
	NewlyPassed       []replayMatch `json:"newly_passed,omitempty"`
	MarkedReal        int           `json:"marked_real"`
	MarkedRealChecked int           `json:"marked_real_checked"`
	// MarkedRealNotReplayable are actions marked real whose input the store
	// does not hold: they cannot be checked either way.
	MarkedRealNotReplayable int `json:"marked_real_not_replayable"`
	// MarkedRealPassedCount counts the actions the developer marked real for
	// this rule that the replacement would let through; MarkedRealPassed
	// lists them, except in an agent session.
	MarkedRealPassedCount int           `json:"marked_real_passed_count"`
	MarkedRealPassed      []replayMatch `json:"marked_real_passed,omitempty"`
	Evidence              string        `json:"evidence,omitempty"`
}

// replayView is a replay's result, as `rules test --json` prints it and as
// `rules compile --json` carries it under "history".
type replayView struct {
	Rule          replayRuleView      `json:"rule"`
	Status        string              `json:"status"`
	Message       string              `json:"message"`
	Window        checkActivityWindow `json:"window"`
	Until         time.Time           `json:"until"`
	RecordedUntil *time.Time          `json:"recorded_until,omitempty"`
	Recorded      int                 `json:"recorded"`
	Replayable    int                 `json:"replayable"`
	NotReplayable replayNotReplayable `json:"not_replayable"`
	// Unplaced counts the calls of sessions no replayable call places in a
	// repository: their input was not kept, so which repository they ran in
	// cannot be told.
	Unplaced    int           `json:"unplaced"`
	Undecided   int           `json:"undecided,omitempty"`
	InScope     int           `json:"in_scope"`
	Matched     int           `json:"matched"`
	NotHeldThen int           `json:"not_held_then"`
	Days        []string      `json:"days"`
	CountsOnly  bool          `json:"counts_only"`
	Matches     []replayMatch `json:"matches,omitempty"`
	Judged      *replayJudged `json:"judged,omitempty"`
	Diff        *replayDiff   `json:"diff,omitempty"`
}

// replayRequest is one replay.
type replayRequest struct {
	root, home string
	rule       orgconstraints.Rule
	view       replayRuleView
	// replaces is the rule the tested one would replace (an edit or a
	// recompile); nil for a new rule.
	replaces                 *orgconstraints.Rule
	setting, previousSetting hookflow.RuleSetting
	since, now               time.Time
	// countsOnly is an agent session's replay: counts, no recorded action.
	countsOnly bool
	// judge allows judged sampling, and judgeMarked judging a judged
	// replacement on the actions marked real for the rule it replaces; each
	// is a judge call per action. judgeFor is the judge's seam.
	judge, judgeMarked bool
	judgeFor           func(provider string) lms.ActionJudge
}

// replayNow is the replay's clock; a seam for tests.
var replayNow = func() time.Time { return time.Now().UTC() }

// replayJudgeFor is the judge a judged replay asks; a seam for tests.
var replayJudgeFor = func(provider string) lms.ActionJudge {
	return hookflow.NewReplayJudge(provider, log.New(io.Discard, "", 0))
}

func (a *app) runRulesTest(args []string) int {
	id := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		id, args = args[0], args[1:]
	}
	fs := a.newFlagSet("openbox rules test")
	draft := fs.String("draft", "", "a rule sentence to compile and replay (with a rule id: the edit that would replace it)")
	paths := fs.String("paths", "", "with --draft: the files the rule is for, comma-separated globs (default: the whole repository)")
	sinceFlag := fs.String("since", "7d", "how far back to replay: days (7d), a duration (48h) or a date (YYYY-MM-DD); at most the retained trace")
	repoDir := fs.String("repo", "", "the checkout whose rules and history to replay (default: the current directory)")
	asJSON := fs.Bool("json", false, "print the result as JSON")
	if code, ok := parseFlags(fs, args); !ok {
		return code
	}
	if id == "" && fs.NArg() == 1 {
		id = fs.Arg(0)
	} else if fs.NArg() != 0 {
		return a.errorf("%s", rulesTestUsage)
	}
	if id == "" && strings.TrimSpace(*draft) == "" || *paths != "" && *draft == "" {
		return a.errorf("%s", rulesTestUsage)
	}
	// The replay emits no trace record of its own, judge calls included.
	defer trace.SetDefault(nil)()
	now := replayNow()
	since, _, err := parseChecksSince(*sinceFlag, now)
	if err != nil {
		return a.errorf("%v", err)
	}
	root, home, err := rulesPlaces(*repoDir)
	if err != nil {
		return a.errorf("%v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	countsOnly := governedSessionMarker(a.getenv) != ""
	req := replayRequest{root: root, home: home, since: since, now: now, countsOnly: countsOnly,
		judge: !countsOnly, judgeMarked: !countsOnly, judgeFor: replayJudgeFor}
	if id != "" {
		lr := loadLocalRules(root, home)
		if lr.Err != nil {
			return a.errorf("read the rules: %v", lr.Err)
		}
		i := slices.IndexFunc(lr.Pack.Rules, func(r orgconstraints.Rule) bool { return r.Label == id || r.RuleUID == id })
		if i < 0 {
			return a.errorf("no rule %q in this repository's rules; `openbox rules show --local` lists them", id)
		}
		existing := lr.Pack.Rules[i]
		if *draft == "" {
			req.rule = existing
			req.view = replayRuleView{ID: existing.Label, Source: "rule", Action: existing.OnViolation}
			req.setting = hookflow.LocalRuleSetting(home, lr.sourceFile(existing), existing)
		} else {
			req.replaces = &existing
			req.previousSetting = hookflow.LocalRuleSetting(home, lr.sourceFile(existing), existing)
		}
	}
	if *draft != "" {
		var scope *ruleScope
		if ps := splitGlobs(*paths); len(ps) > 0 {
			scope = &ruleScope{Paths: ps}
		}
		a.startRuleCompile()
		out, err := compileRuleContext(ctx, a, root, compileRequest{Text: *draft, Scope: scope})
		if err != nil {
			return a.errorf("%v", err)
		}
		req.rule = draftRule(*draft, scope, out.Check)
		if req.replaces != nil {
			req.rule.RuleUID, req.rule.Label, req.rule.ScopeType, req.rule.OnViolation =
				req.replaces.RuleUID, req.replaces.Label, req.replaces.ScopeType, req.replaces.OnViolation
		}
		req.view = replayRuleView{ID: cmp.Or(req.rule.Label, "draft"), Source: "draft", Action: req.rule.OnViolation}
	}
	v, err := replayHistory(ctx, req)
	if err != nil {
		return a.errorf("replay: %v", err)
	}
	if *asJSON {
		return a.printJSON(v)
	}
	printReplay(a.stdout, v)
	return exitOK
}

// splitGlobs reads --paths: comma- or newline-separated globs.
func splitGlobs(s string) []string {
	var out []string
	for _, p := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '\n' }) {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// draftRule is a compiled sentence as a rule the replay can evaluate.
func draftRule(text string, scope *ruleScope, check map[string]any) orgconstraints.Rule {
	if scope == nil {
		scope = &ruleScope{}
	}
	trigger, _ := json.Marshal(scope)
	raw, _ := json.Marshal(check)
	return orgconstraints.Rule{RuleUID: "draft", Label: "draft", ScopeType: "repo", Status: "active", Instruction: text,
		Trigger: trigger, Check: raw}
}

// withCheck is rule with its check replaced.
func withCheck(rule orgconstraints.Rule, check map[string]any) orgconstraints.Rule {
	raw, _ := json.Marshal(check)
	rule.Check = raw
	return rule
}

// recordedInput is the part of a hook's stdin a replay reads; every provider
// names them alike.
type recordedInput struct {
	SessionID string          `json:"session_id"`
	Cwd       string          `json:"cwd"`
	ToolName  string          `json:"tool_name"`
	ToolInput json.RawMessage `json:"tool_input"`
}

// replayedCall is one call of this repository a replay evaluated.
type replayedCall struct {
	rc     readindex.RecordedCall
	tool   string
	result hookflow.ReplayResult
	old    *hookflow.ReplayResult
	call   hookflow.ReplayCall
}

func (c replayedCall) match() replayMatch {
	return replayMatch{At: c.rc.At, Provider: c.rc.Provider, Tool: c.tool, Action: c.result.Action, HeldThen: c.rc.HeldThen}
}

// replayHistory replays req's rule over the recorded calls of req.root.
func replayHistory(ctx context.Context, req replayRequest) (*replayView, error) {
	v := &replayView{Rule: req.view, Window: activityWindowOf(req.since, req.now, devconfig.RetentionDays()), Until: req.now,
		CountsOnly: req.countsOnly, Days: []string{}}
	method, methodErr := hookflow.ReplayMethod(req.rule)
	v.Rule.Method = method
	if methodErr != nil {
		v.Status, v.Message = replayUnsupported, "This rule has no check yet, so there is nothing to replay. `openbox rules compile --all` compiles it."
		return v, nil
	}
	if method == constraints.MethodJudged && req.setting.Class == hookflow.RuleClassWorkflow {
		v.Status, v.Message = replayWorkflowOnly, "Catalyst does not check this workflow rule against each action; it reminds the agent of it instead. Nothing to replay."
		return v, nil
	}
	var calls []replayedCall
	var unattributed []readindex.RecordedCall
	sessionInRepo := map[string]bool{}
	checkouts := map[string]bool{}
	inRepo := func(cwd string) bool {
		if in, ok := checkouts[cwd]; ok {
			return in
		}
		in := sameCheckout(req.root, cwd)
		checkouts[cwd] = in
		return in
	}
	db, err := readindex.OpenReadOnly(ctx, req.home)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return nil, fmt.Errorf("open the local store: %w", err)
	default:
		defer db.Close()
		if at, ok, err := db.NewestTrace(); err == nil && ok {
			v.RecordedUntil = &at
		}
		err = db.RecordedToolCalls(v.Window.From, req.now, func(rc readindex.RecordedCall) bool {
			if ctx.Err() != nil {
				return false
			}
			if rc.State != readindex.CallReplayable {
				unattributed = append(unattributed, rc)
				return true
			}
			var in recordedInput
			if json.Unmarshal(rc.Payload, &in) != nil || in.ToolName == "" || !filepath.IsAbs(in.Cwd) {
				rc.State = readindex.CallNoInput
				unattributed = append(unattributed, rc)
				return true
			}
			in.ToolName, in.ToolInput = hookflow.MonitorAsBash(in.ToolName, in.ToolInput)
			if !inRepo(in.Cwd) {
				return true
			}
			sessionInRepo[recordedSession(rc)] = true
			call := hookflow.ReplayCall{Provider: rc.Provider, Root: req.root, Cwd: in.Cwd, Tool: in.ToolName, Input: in.ToolInput}
			res, err := hookflow.ReplayRule(req.rule, call, req.setting)
			if err != nil {
				return true
			}
			c := replayedCall{rc: rc, tool: in.ToolName, result: res, call: call}
			if req.replaces != nil {
				if old, err := hookflow.ReplayRule(*req.replaces, call, req.previousSetting); err == nil {
					c.old = &old
				}
			}
			rc.Payload = nil
			c.rc = rc
			calls = append(calls, c)
			return true
		})
		if err != nil {
			return nil, fmt.Errorf("read the recorded calls: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	captureOff := 0
	for _, rc := range unattributed {
		if !sessionInRepo[recordedSession(rc)] {
			v.Unplaced++
			if rc.State == readindex.CallCaptureOff {
				captureOff++
			}
			continue
		}
		v.NotReplayable.Total++
		switch rc.State {
		case readindex.CallCaptureOff:
			v.NotReplayable.CaptureOff++
		case readindex.CallPrivate:
			v.NotReplayable.Private++
		default:
			v.NotReplayable.NoInput++
		}
	}
	captureOff += v.NotReplayable.CaptureOff
	v.Replayable = len(calls)
	v.Recorded = v.Replayable + v.NotReplayable.Total
	replayJudgedCalls(ctx, req, v, calls)
	days := map[string]bool{}
	for _, c := range calls {
		if !c.result.Applies {
			continue
		}
		v.InScope++
		if c.result.Undecided {
			v.Undecided++
			continue
		}
		if !c.result.Matched {
			continue
		}
		v.Matched++
		if !c.rc.HeldThen {
			v.NotHeldThen++
		}
		days[c.rc.At.UTC().Format(time.DateOnly)] = true
		if !req.countsOnly && len(v.Matches) < replayMaxListed {
			m := c.match()
			m.MarkedReal = slices.Contains(c.rc.Declined, req.rule.RuleUID)
			v.Matches = append(v.Matches, m)
		}
	}
	for d := range days {
		v.Days = append(v.Days, d)
	}
	slices.Sort(v.Days)
	if req.replaces != nil {
		v.Diff = replayDecisionDiff(ctx, req, calls)
		for _, rc := range unattributed {
			if slices.Contains(rc.Declined, req.replaces.RuleUID) {
				v.Diff.MarkedRealNotReplayable++
			}
		}
	}
	switch {
	case v.Replayable == 0 && (captureOff > 0 || captureOffEverywhere()):
		v.Status, v.Message = replayCaptureOff, replayCaptureOffText
	case v.Replayable < replayMinHistory:
		v.Status = replayNotEnough
		v.Message = fmt.Sprintf("not enough history: %s in this repository in the window, fewer than the %d a replay needs to mean much",
			plural(v.Replayable, "replayable recorded action"), replayMinHistory)
	default:
		v.Status, v.Message = replayReplayed, fmt.Sprintf("replayed over %s", plural(v.Replayable, "recorded action"))
	}
	return v, nil
}

// recordedSession identifies a recorded call's session within its provider.
func recordedSession(rc readindex.RecordedCall) string {
	return rc.Provider + "\x00" + cmp.Or(rc.SessionID, rc.SessionRef)
}

// sameCheckout reports whether cwd lies in the checkout root: the checkout
// holding it, or, for a folder that no longer exists, its path.
func sameCheckout(root, cwd string) bool {
	if checkout, err := sessionstate.CanonicalCheckout(cwd); err == nil {
		return checkout == root
	}
	rel, err := filepath.Rel(root, filepath.Clean(cwd))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// captureOffEverywhere reports whether content capture is off for every
// supported tool, so that no call could have been kept.
func captureOffEverywhere() bool {
	for _, tool := range provider.Supported() {
		if on, err := devconfig.ResolveContentCaptureFor(tool); err == nil && on {
			return false
		}
	}
	return true
}

// replayJudgedCalls decides a judged rule on a sample: the newest in-scope
// calls, up to replayJudgedSample, one judge call each. The other in-scope
// calls stay undecided and are not counted as matches.
func replayJudgedCalls(ctx context.Context, req replayRequest, v *replayView, calls []replayedCall) {
	if v.Rule.Method != constraints.MethodJudged {
		return
	}
	j := &replayJudged{Cap: replayJudgedSample}
	v.Judged = j
	switch {
	case req.countsOnly:
		j.Note = "A judged rule is not sampled in an agent session: each sampled action would cost a judge call."
		return
	case !req.judge:
		j.Note = fmt.Sprintf("A judged rule is decided only on a sample: `openbox rules test` judges up to %d recorded actions, and each costs a judge call.", replayJudgedSample)
		return
	}
	var judges = map[string]lms.ActionJudge{}
	for i := len(calls) - 1; i >= 0 && j.Sampled < replayJudgedSample; i-- {
		c := &calls[i]
		if !c.result.Applies || c.result.Undecided || ctx.Err() != nil {
			continue
		}
		judge, ok := judges[c.rc.Provider]
		if !ok {
			judge = req.judgeFor(c.rc.Provider)
			judges[c.rc.Provider] = judge
		}
		if judge == nil {
			j.Note = "The judge is unavailable, so no recorded action was judged."
			return
		}
		c.result = hookflow.ReplayJudged(ctx, judge, c.result)
		j.Sampled++
		j.JudgeCalls++
		if c.result.Undecided {
			j.Undecided++
		}
	}
	j.Note = fmt.Sprintf("Judged on a sample of %d of the in-scope recorded actions, newest first; each sampled action cost one judge call. Actions outside the sample are not counted as matches.", j.Sampled)
}

// replayDecisionDiff compares the tested rule with the one it replaces over
// the same calls: what the replacement newly holds and newly lets through,
// and whether it lets through an action the developer marked real for the
// rule.
func replayDecisionDiff(ctx context.Context, req replayRequest, calls []replayedCall) *replayDiff {
	d := &replayDiff{Replaces: req.replaces.Label}
	var scope ruleScope
	if json.Unmarshal(req.rule.Trigger, &scope) == nil && scope.Selector != nil {
		for _, c := range calls {
			if c.old != nil {
				d.ScopeCompared++
				if c.old.Applies {
					d.PreviousInScope++
				}
			}
		}
	}
	newMethod, _ := hookflow.ReplayMethod(req.rule)
	oldMethod, oldErr := hookflow.ReplayMethod(*req.replaces)
	switch {
	case oldErr != nil:
		d.Note = "The current rule has no check yet, so its decisions cannot be replayed."
	case oldMethod != constraints.MethodExact || newMethod != constraints.MethodExact:
		d.Note = "A judged check is decided only on a sample, so the two rules are not compared action by action."
	default:
		for _, c := range calls {
			if c.old == nil || c.old.Undecided || c.result.Undecided {
				d.DecisionsSkipped++
				continue
			}
			d.DecisionsCompared++
			was, now := c.old.Applies && c.old.Matched, c.result.Applies && c.result.Matched
			switch {
			case now && !was:
				d.NewlyHeldCount++
				if !req.countsOnly && len(d.NewlyHeld) < replayMaxListed {
					d.NewlyHeld = append(d.NewlyHeld, c.match())
				}
			case was && !now:
				d.NewlyPassedCount++
				if !req.countsOnly && len(d.NewlyPassed) < replayMaxListed {
					m := c.match()
					m.Action, m.MarkedReal = c.old.Action, slices.Contains(c.rc.Declined, req.replaces.RuleUID)
					d.NewlyPassed = append(d.NewlyPassed, m)
				}
			}
		}
		d.Compared = d.DecisionsCompared > 0
		switch {
		case !d.Compared:
			d.Note = "Decision comparison unavailable. No action has known outcomes for both rules."
		case d.DecisionsSkipped > 0:
			d.Note = fmt.Sprintf("Partial comparison: %d compared, %d skipped because one or both decisions were unknown.", d.DecisionsCompared, d.DecisionsSkipped)
		}
	}
	// An action the developer marked real was held by the rule it replaces:
	// the replacement must still hold it.
	var judge lms.ActionJudge
	judged := newMethod == constraints.MethodJudged
	for _, c := range calls {
		if !slices.Contains(c.rc.Declined, req.replaces.RuleUID) {
			continue
		}
		d.MarkedReal++
		res := c.result
		if res.Undecided {
			continue
		}
		if judged && res.Applies {
			if !req.judgeMarked || d.MarkedRealChecked >= replayJudgedSample {
				continue
			}
			if judge == nil {
				if judge = req.judgeFor(c.rc.Provider); judge == nil {
					continue
				}
			}
			if res = hookflow.ReplayJudged(ctx, judge, res); res.Undecided {
				continue
			}
		}
		d.MarkedRealChecked++
		if !res.Applies || !res.Matched {
			d.MarkedRealPassedCount++
			if req.countsOnly {
				continue
			}
			m := c.match()
			m.MarkedReal = true
			if c.old != nil {
				m.Action = c.old.Action
			}
			d.MarkedRealPassed = append(d.MarkedRealPassed, m)
		}
	}
	if d.MarkedReal == 0 {
		d.Evidence = replayNoEvidenceText
	}
	return d
}

// printReplay prints a replay for the developer's terminal. The window and
// how many calls could be replayed come first, so a small count is never
// read as a verdict.
func printReplay(w io.Writer, v *replayView) {
	fmt.Fprintf(w, "Rule %s (%s, %s check)\n", v.Rule.ID, v.Rule.Source, cmp.Or(v.Rule.Method, "no"))
	fmt.Fprintf(w, "Window: %s to %s (%s", v.Window.From.Format(time.DateOnly), v.Until.Format(time.DateOnly), plural(v.Window.Days, "day"))
	if v.Window.Short {
		fmt.Fprintf(w, "; %d requested, the trace keeps %d", v.Window.RequestedDays, v.Window.RetainedDays)
	}
	fmt.Fprintln(w, ")")
	if v.RecordedUntil != nil {
		fmt.Fprintf(w, "Recorded until: %s (the store as last ingested)\n", v.RecordedUntil.Format("2006-01-02 15:04 UTC"))
	}
	if v.Status == replayUnsupported || v.Status == replayWorkflowOnly {
		fmt.Fprintln(w, v.Message)
		return
	}
	fmt.Fprintf(w, "Recorded actions in this repository: %d\n", v.Recorded)
	fmt.Fprintf(w, "  Replayable: %d\n", v.Replayable)
	fmt.Fprintf(w, "  Not replayable: %d (content capture off %d, private or withheld %d, input not stored %d)\n",
		v.NotReplayable.Total, v.NotReplayable.CaptureOff, v.NotReplayable.Private, v.NotReplayable.NoInput)
	if v.Unplaced > 0 {
		fmt.Fprintf(w, "  Not placed in any repository: %d (no stored input; private sessions are among them)\n", v.Unplaced)
	}
	switch v.Status {
	case replayCaptureOff:
		fmt.Fprintf(w, "\nResult: %s.\n", replayCaptureOffText)
	case replayNotEnough:
		fmt.Fprintf(w, "\nResult: %s.\n", v.Message)
	}
	if v.Replayable > 0 {
		fmt.Fprintf(w, "In the rule's scope: %d of %d\n", v.InScope, v.Replayable)
		if v.Undecided > 0 {
			fmt.Fprintf(w, "%d actions could not be decided from available evidence.\n", v.Undecided)
		}
		if v.Matched == 0 && v.Undecided == 0 {
			fmt.Fprintf(w, "The rule's check matched none of the %s. That says nothing about actions that were not recorded or not replayable.\n", plural(v.Replayable, "replayable action"))
		} else if v.Matched > 0 {
			fmt.Fprintf(w, "The rule %s %d of the %s, on %s (%s)\n", replayEffect(v.Rule.Action), v.Matched,
				plural(v.Replayable, "replayable action"), plural(len(v.Days), "day"), strings.Join(v.Days, ", "))
			fmt.Fprintf(w, "  %d of them nothing held at the time\n", v.NotHeldThen)
		}
	}
	if v.Judged != nil {
		fmt.Fprintf(w, "Judged rule: %d sampled (at most %d), %d undecided. %s\n", v.Judged.Sampled, v.Judged.Cap, v.Judged.Undecided, v.Judged.Note)
	}
	if len(v.Matches) > 0 {
		fmt.Fprintln(w, "\nMatching actions (as the store keeps them, redacted when recorded):")
		for _, m := range v.Matches {
			printReplayMatch(w, m)
		}
		if v.Matched > len(v.Matches) {
			fmt.Fprintf(w, "  … and %d more\n", v.Matched-len(v.Matches))
		}
	}
	if d := v.Diff; d != nil {
		fmt.Fprintf(w, "\nComparison with the current rule %s:\n", d.Replaces)
		if d.Note != "" {
			fmt.Fprintf(w, "  %s\n", d.Note)
		}
		if d.Compared {
			fmt.Fprintf(w, "  Newly held: %d\n", d.NewlyHeldCount)
			for _, m := range d.NewlyHeld {
				printReplayMatch(w, m)
			}
			fmt.Fprintf(w, "  Newly passed: %d\n", d.NewlyPassedCount)
			for _, m := range d.NewlyPassed {
				printReplayMatch(w, m)
			}
		}
		if d.MarkedRealNotReplayable > 0 {
			fmt.Fprintf(w, "  Actions you marked real that cannot be replayed (input not stored): %d\n", d.MarkedRealNotReplayable)
		}
		switch {
		case d.Evidence != "":
			fmt.Fprintf(w, "  Actions you marked real for this rule: %s.\n", d.Evidence)
		case d.MarkedRealPassedCount > 0:
			fmt.Fprintf(w, "  The change lets through %d of the %d actions you marked real for this rule\n", d.MarkedRealPassedCount, d.MarkedReal)
			for _, m := range d.MarkedRealPassed {
				printReplayMatch(w, m)
			}
		default:
			fmt.Fprintf(w, "  Actions you marked real for this rule: %d, %d replayed, none let through.\n", d.MarkedReal, d.MarkedRealChecked)
		}
	}
	if v.CountsOnly {
		fmt.Fprintln(w, "\nCounts only: an agent session is not shown recorded actions. Run this in your own terminal for the details.")
	}
}

func printReplayMatch(w io.Writer, m replayMatch) {
	held := ""
	if m.HeldThen {
		held = " [held at the time]"
	}
	if m.MarkedReal {
		held += " [you marked it real]"
	}
	fmt.Fprintf(w, "  %s  %s  %s%s\n", m.At.UTC().Format("2006-01-02 15:04"), m.Provider, m.Action, held)
}

// replayEffect is what the rule's action does with a match.
func replayEffect(action string) string {
	switch action {
	case "block":
		return "would have blocked"
	case "approve", "acknowledge":
		return "would have held"
	case "warn", "allow":
		return "would have warned on"
	}
	return "would have flagged"
}

// markedRealRefusal is why a replacement may not be applied: it lets
// through an action the developer marked real for the rule, or one it could
// not be checked against. "" when neither. Actions are named by time and
// tool only, so the refusal shows no recorded content.
func markedRealRefusal(d *replayDiff) string {
	if d == nil {
		return ""
	}
	if n := d.MarkedRealPassedCount; n > 0 {
		var which []string
		for _, m := range d.MarkedRealPassed {
			which = append(which, fmt.Sprintf("the %s call on %s (%s)", m.Tool, m.At.UTC().Format("2006-01-02 15:04 UTC"), m.Provider))
		}
		named := ""
		if len(which) > 0 {
			named = ": " + strings.Join(which, "; ")
		}
		return fmt.Sprintf("the proposed check would let through %s you marked real for rule %s%s; `openbox rules test %s` shows the details",
			plural(n, "action"), d.Replaces, named, d.Replaces)
	}
	if unchecked := d.MarkedReal - d.MarkedRealChecked; unchecked > 0 {
		return fmt.Sprintf("the proposed judged check could not be checked against %s you marked real for rule %s; run the recheck in your own terminal with the judge available",
			plural(unchecked, "action"), d.Replaces)
	}
	return ""
}
