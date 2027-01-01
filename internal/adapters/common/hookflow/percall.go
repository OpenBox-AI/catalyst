package hookflow

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/inventory"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// MaxAsksPerSession bounds the questions one session puts to the developer;
// past it OpenBox records and stops asking, and says so once. Judged and
// goal questions also count against constraints.JudgedCap, the same number,
// which the local gate's judged check shares and `session show` reports.
const MaxAsksPerSession = constraints.JudgedCap

// Per-call decisions, as the trace records them: what the call comes to
// once every rule's own action is applied.
const (
	perCallAllow           = "allow"
	perCallAsk             = "ask"
	perCallRequireApproval = "require_approval"
	perCallBlock           = "block"
	// perCallHold is a call held once to show the agent a reminder it
	// could not be given on a call that goes on.
	perCallHold = "hold"
)

// perCallJudge, when set, is the judgement the post-call judge runs in the
// hook's own process instead of the detached `openbox lms judge` child; a
// seam for tests, nil in production.
var perCallJudge func(context.Context, *lms.Client, constraints.State, constraints.BatchRequest) constraints.BatchVerdicts

// SetPerCallJudge makes the post-call judge run j in the PostToolUse hook's
// own process, and returns the function that restores the detached child.
// It is a seam for the adapters' hook tests, which run whole hooks with a
// scripted judge; production never calls it.
func SetPerCallJudge(j func(context.Context, *lms.Client, constraints.State, constraints.BatchRequest) constraints.BatchVerdicts) (restore func()) {
	prev := perCallJudge
	perCallJudge = j
	return func() { perCallJudge = prev }
}

// GoalBreaksJudge is a scripted judgement for SetPerCallJudge: every
// changing call breaks the goal, every judged rule holds.
func GoalBreaksJudge(_ context.Context, _ *lms.Client, _ constraints.State, req constraints.BatchRequest) constraints.BatchVerdicts {
	out := constraints.BatchVerdicts{Items: []constraints.ItemVerdict{}}
	for _, it := range req.Items {
		out.Items = append(out.Items, constraints.ItemVerdict{ID: it.ID, Result: constraints.TextOK})
	}
	if req.Changing && req.Goal != "" {
		out.Goal = &constraints.ItemVerdict{ID: constraints.GoalItemID, Result: constraints.TextBreaks, Reason: "off the goal"}
	}
	return out
}

// PerCallInput is one tool call for the per-call evaluation: the session,
// the call, and the authored rules (repo, personal, group and org) that
// may apply. CheckReads turns the evaluation on for reads, searches and
// fetches. NoNativeAsk makes an ask a deny carrying the question.
type PerCallInput struct {
	transferRequest  *transferRequest
	TransferEvidence *checkinput.TransferEvidence `json:"-"`
	MCP              *constraints.MCPInvocation   `json:"-"`
	Activity         TraceActivity
	Contract         OutputContract
	Scope            constraints.Scope
	Cwd              string
	Tool             string
	Input            json.RawMessage
	ToolUseID        string
	PermissionMode   string
	RedactReason     func(string) string
	Rules            []orgconstraints.Rule
	CurrentRules     func() []orgconstraints.Rule
	AutonomousRules  func() (string, []orgconstraints.Rule, error)
	CheckReads       bool
	NoNativeAsk      bool
	AlignmentPolicy  string
	AlignmentNote    string
	GoalWarned       bool
	GoalApproval     *alignmentApproval
	Reservation      LocalGateResult
	// Reasoning reads what the agent wrote just before this call, from the
	// provider's transcript. It runs only when the call is staged for the
	// goal judge, and may be nil: the judge then sees the action alone.
	Reasoning    func() string
	ruleCheckout string
	// ReminderTurnID distinguishes parallel native turns sharing a Codex session.
	ReminderTurnID string
	// AnswerElsewhere is the adapter's text on how to get an answer for a
	// held action when Scope keeps no question.
	AnswerElsewhere string
	// Only the native review path can deliver a reminder hold.
	claimReminders bool
}

// Considered is one constraint the evaluation looked at: how it is checked
// and what came of it (breaks, ok, error, unsure, asked, continued, capped,
// noted, not_checked). A check that could not read the call carries the
// grade, on_unknown and action check.Act chose.
type Considered struct {
	RuleSet string `json:"rule_set,omitempty"`
	*lms.JudgeObservation
	Kind      string          `json:"kind,omitempty"`
	RuleUID   string          `json:"rule_uid"`
	Label     string          `json:"label"`
	Source    string          `json:"source"`
	Method    string          `json:"method"`
	Result    string          `json:"result"`
	Reason    string          `json:"reason,omitempty"`
	Grade     check.Grade     `json:"grade,omitempty"`
	OnUnknown check.OnUnknown `json:"on_unknown,omitempty"`
	Action    check.Action    `json:"action,omitempty"`
	// RevisionUID is the revision of the rule or goal that was checked, when
	// it has one, so an edited rule's evaluations can be told apart.
	RevisionUID string `json:"revision_uid,omitempty"`
	// Quiet marks a Catalyst finding the trace and the Timeline keep but the
	// agent was not told; an "advisory" result without it was a warning the
	// agent saw.
	Quiet bool `json:"quiet,omitempty"`
	// Probation marks every row of an authored rule in probation: Catalyst
	// evaluated it and let the call through whatever it found. WouldStop is
	// set when the rule, enforced, would have held or denied the call (an
	// undecided answer that would have asked included); CheckRevisionUID is
	// the compiled check evaluated (RuleCheckRevision). Older readers ignore
	// all three.
	Probation        bool   `json:"probation,omitempty"`
	WouldStop        bool   `json:"would_stop,omitempty"`
	CheckRevisionUID string `json:"check_revision_uid,omitempty"`
}

// PerCallResult reports whether the evaluation asked the developer (it then
// owns stdout), what it considered, what the call comes to (Decision, as
// traced), and a note for the normal gate.
type PerCallResult struct {
	Handled      bool
	Considered   []Considered
	Decision     string
	Notification string
	// Notice is the developer's side of Notification: why the call goes on
	// with a warning.
	Notice Notice
	// AlsoBreaks names the judged and goal breaks of a call an exact break
	// stops; the gate that stops it adds them to its answer (WithAlsoBreaks).
	AlsoBreaks []string
	// pending marks the changes this call flagged for the review before its
	// final answer was known (Settle).
	pending string
	// notified are the earlier calls' verdicts whose warning rides this
	// call's answer: delivered once the answer is known to carry it.
	notified []string
	// staged is this call's own staged judgement: dropped when the call is
	// refused, since it never runs.
	staged string
	// warned are the warnings this call's answer carries to the agent (warn
	// rules broken, goal drift in notify mode): recorded as a WARN once the
	// answer is known to carry them (Settle).
	warned                                      []warnedFinding
	exactWarned                                 []string
	scope                                       constraints.Scope
	preflightPhase                              constraints.AttemptPhase
	reservation                                 toolReservation
	desktopClaim                                *desktopClaim
	finalCheck                                  func(constraints.State) bool
	checkScope                                  constraints.Scope
	autoInput, autoCwd, autoTool, autoToolUseID string
	autonomous                                  []adjudicationRecord
	autoActivity                                TraceActivity
}

// warn adds cause to the warning the developer is shown for this call.
func (r *PerCallResult) warn(cause string) {
	r.Notice = JoinWarnings(r.Notice, Notice{Kind: NoticeWarn, Cause: cause})
}

// Settle makes final, or drops, the changes the per-call check flagged for
// the end-of-run review on a call it let through: keep is whether the
// hook's final answer lets the call go on. A change that never ran is not
// reviewed.
func (r PerCallResult) SettleResponse(logger *log.Logger, res ApplyResult, note string) {
	phase := responsePhase(res)
	for _, record := range r.autonomous {
		emitAdjudication(r.autoActivity, record.afterDispatch(phase))
	}
	if len(r.autonomous) > 0 && phase == constraints.AttemptAuthorized {
		if slices.ContainsFunc(r.autonomous, func(record adjudicationRecord) bool { return record.verdict.Verdict == "WARN" }) {
			r.autoActivity.evaluatedLocally("warn", "autonomous_judging", "The attempt continued with rule warnings.")
		} else {
			r.autoActivity.evaluatedLocally("allow", "autonomous_judging", "The configured checker authorized this attempt under the applicable local rules.")
		}
	}
	keep := AnswerCarries(res, note)
	r.Settle(logger, keep)
	r.dropIfRefused(logger, phase)
	r.reservation.settle(logger, phase)
	r.desktopClaim.settle(logger, phase)
}

func (r PerCallResult) Settle(logger *log.Logger, keep bool) {
	settlePending(logger, r.scope, r.pending, keep)
	if keep {
		recordWarnings(logger, r.scope, r.warned)
	}
	if !keep || len(r.notified) == 0 {
		// Not carried: the next call delivers the warnings again.
		return
	}
	if _, err := constraints.Update(r.scope, func(st *constraints.State) error {
		for _, id := range r.notified {
			constraints.MarkPostJudgementDelivered(st, id)
		}
		return nil
	}); err != nil {
		logger.Printf("local constraints: record the delivered warnings: %v", err)
	}
}

// dropIfRefused drops the call's own staged judgement when its answer
// refused it: the call never runs, so it is never judged.
func (r PerCallResult) dropIfRefused(logger *log.Logger, phase constraints.AttemptPhase) {
	if r.staged == "" || phase != constraints.AttemptRefused {
		return
	}
	if _, err := constraints.Update(r.scope, func(st *constraints.State) error {
		constraints.DropStagedPostJudgement(st, r.staged)
		return nil
	}); err != nil {
		logger.Printf("local constraints: drop the refused call's judgement: %v", err)
	}
}

// settlePending ends what a call recorded provisionally under token.
func settlePending(logger *log.Logger, scope constraints.Scope, token string, keep bool) {
	if token == "" {
		return
	}
	if _, err := constraints.Update(scope, func(st *constraints.State) error {
		constraints.SettlePending(st, token, keep)
		return nil
	}); err != nil {
		// Left pending, a flag is still reviewed: the safer reading of an
		// answer that was written.
		logger.Printf("local constraints: settle the call's flags: %v", err)
	}
}

// pendingAsk is the one question a call may raise.
type pendingAsk struct {
	rec constraints.AskRecord
}

// PerCallGate checks one call against the goal and every constraint that
// applies to it: exact checks first (a break is left to the rule's own
// action; a check that cannot run asks), then at most one batched on-device
// judgement for the judged rules and the goal (a break asks; unsure or a
// timeout allows and is recorded). At most one question per call, one per
// constraint per file per session unless the developer chose keep-asking,
// and MaxAsksPerSession per session.
func PerCallGate(ctx context.Context, stdout io.Writer, logger *log.Logger, in PerCallInput) (res PerCallResult) {
	if in.Reservation.autonomous {
		return autonomousPerCallGate(ctx, stdout, logger, in)
	}
	if devconfig.Standalone() {
		return perCallAdvisory(ctx, stdout, logger, in, false)
	}
	if in.Activity.InvocationID == "" {
		in.Activity = TraceActivityFrom(ctx)
	}
	in.Activity = in.Activity.ForEvaluation(in.Scope)
	if in.Scope.SessionID == "" || (!localConstraintsOn() && len(in.Rules) == 0) {
		return PerCallResult{}
	}
	defer func() {
		if r := recover(); r != nil {
			// The evaluation adds questions; a fault in it never blocks a call.
			logger.Printf("per-call evaluation panicked, allowing the call: %v\n%s", r, debug.Stack())
			res = PerCallResult{}
		}
	}()
	start := time.Now()
	recordAgentPlan(logger, in)
	f, ok := newPerCallFrame(in)
	if !ok {
		return PerCallResult{}
	}
	if reason := f.operationHold(); reason != "" {
		return operationDenied(stdout, logger, in, f, reason)
	}
	s, call, kind, changing, apply, uncompiled := f.s, f.call, f.kind, f.changing, f.apply, f.uncompiled
	shape := f.shape
	attempt := constraints.NewAttempt(in.Tool, in.Input, in.Cwd, in.ToolUseID)
	path := ""
	if len(shape.Paths) > 0 {
		path = shape.Paths[0]
	}
	asked := len(s.Asks.Records)
	judgedCapped := constraints.JudgedCapped(s)
	var ask *pendingAsk
	considered := f.operationGaps()
	var spent []constraints.ActiveRule
	askGrants := make(map[string]string)
	reservation := in.Reservation.reservation
	if reservation.key == "" {
		reservation = toolReservationFor(ctx, in.Scope, attempt, in.ToolUseID)
	}
	basis := constraints.DecisionBasis(s)
	ruleBasis := ruleSnapshot(in.Rules)
	current := func(st constraints.State) bool {
		if !in.Scope.RuleDecisionsOnly && constraints.DecisionBasis(st) != basis {
			return false
		}
		return in.CurrentRules == nil || ruleSnapshot(in.CurrentRules()) == ruleBasis
	}
	isCurrent := func() bool {
		st, err := constraints.Load(in.Scope)
		return err == nil && current(st)
	}
	refuseChanged := func() PerCallResult {
		handled, written := localDenyWritten(stdout, logger, in.Contract, in.Scope.SessionID, localGateFailedText, "state_recovery", nil, in.Activity)
		return PerCallResult{Handled: handled, Decision: perCallBlock, preflightPhase: denialPhase(written)}
	}
	grantPending := false
	// askPath is what a question is keyed by: the call's own path, or, for
	// a verdict on an earlier call, that call's trigger, so one verdict is
	// asked about once.
	askPath := path
	// standing holds the questions already put about this exact call that
	// still stand (unanswered, or answered stop): the call is refused again
	// with their reasons, and no new question is opened.
	var standing []constraints.AskRecord
	offer := func(r constraints.ActiveRule, method, reason string) string {
		id, pending := constraints.FindAskGrant(s, r.UID, r.RevisionUID, attempt.Fingerprint, askPath, attempt.Fingerprint)
		if q, ok := constraints.AskedAbout(s, r.UID, r.RevisionUID, attempt.Fingerprint); ok && id == "" && !pending {
			standing = append(standing, q)
			if q.Answer == constraints.AskStop {
				return "answered_stop"
			}
			return "awaiting_answer"
		}
		switch {
		case id != "":
			askGrants[r.UID] = id
			spent = append(spent, r)
			return "continued"
		case pending:
			grantPending = true
			return "approval_pending"
		case asked >= MaxAsksPerSession, method != constraints.MethodExact && judgedCapped:
			return "capped"
		case ask == nil:
			ask = &pendingAsk{rec: constraints.AskRecord{RuleUID: r.UID, RuleRevisionUID: r.RevisionUID, Label: r.Label,
				Method: method, Path: askPath, Fingerprint: attempt.Fingerprint, InputDigest: attempt.Fingerprint, Reason: reason}}
			return "asked"
		}
		return "pending"
	}

	// Exact checks: milliseconds, before any judgement. A break is left to
	// the rule's own action, which the decision records.
	decision := perCallAllow
	var judged, exactWarned []constraints.ActiveRule
	var exactWarnedAt []int // exactWarned's index in considered
	for _, r := range apply {
		c := Considered{RuleUID: r.UID, Label: r.Label, Source: r.Source, Method: r.Method}
		if r.Method == constraints.MethodJudged {
			judged = append(judged, r)
			continue
		}
		out := f.evalExact(r)
		c.Result = out.Outcome()
		if c.Result == outcomeBreaks {
			// An exact break is on a file change the call makes, a fact:
			// the rule's own action.
			c.Grade = check.GradeProven
			c.Action = check.Act(ruleMode(r.Action), c.Grade, check.OnUnknownAskOnce, false)
			decision = stricterDecision(decision, breakDecision(r.Action))
		}
		if out.Err != nil {
			// A check that could not read the call is a silent note
			// (check.Act): recorded with its reason, never asked.
			c.Reason, c.Grade, c.OnUnknown = out.Err.Error(), check.GradeUnknown, check.OnUnknownAskOnce
			c.Action = check.Act(ruleMode(r.Action), c.Grade, c.OnUnknown, false)
			c.Result = "noted"
		}
		if c.Result == outcomeBreaks && r.Action == decide.ActionWarn {
			// A warn rule's break lets the call go on; what comes of it is
			// decided below, once it is known whether another rule stops it.
			exactWarned = append(exactWarned, r)
			exactWarnedAt = append(exactWarnedAt, len(considered))
		}
		considered = append(considered, c)
	}
	for _, r := range uncompiled {
		considered = append(considered, Considered{RuleUID: r.UID, Label: r.Label, Source: r.Source, Method: constraints.MethodUncompiled, Result: "not_checked"})
	}
	// The agent is told a rule is not checked yet once per rule revision
	// per session, not on every call while it stays so.
	var unnoticed []constraints.ActiveRule
	for _, r := range uncompiled {
		if !constraints.WasShown(s, constraints.ShownNotChecked, r.UID, r.RevisionUID) {
			unnoticed = append(unnoticed, r)
		}
	}
	res.Notification = uncheckedNote(unnoticed)
	if res.Notification != "" {
		res.warn("some session rules could not be checked")
		if _, err := constraints.Update(in.Scope, func(st *constraints.State) error {
			at := time.Now().UTC().Round(0)
			for _, r := range unnoticed {
				constraints.MarkShown(st, constraints.ShownNotChecked, r.UID, r.RevisionUID, at)
			}
			return nil
		}); err != nil {
			logger.Printf("local constraints: record the not-checked notice: %v", err)
		}
	}

	// A judged or goal break is asked about only while no exact break stops
	// the call: then the stopping gate answers, and these are named in its
	// answer (AlsoBreaks) rather than asked about apart from it. Every break
	// past the one asked about is named in the question.
	stopped := decision == perCallBlock || decision == perCallRequireApproval
	var named []string
	breaks := func(r constraints.ActiveRule, method, question, reason string) string {
		if stopped {
			res.AlsoBreaks = append(res.AlsoBreaks, breakLine(r, reason))
			return "named"
		}
		got := offer(r, method, question)
		if got == "pending" {
			named = append(named, breakLine(r, reason))
		}
		return got
	}

	// The goal and the judged rules are judged after the call runs, in the
	// background (constraints.RunPostJudgements): this call stages its own
	// judgement for its PostToolUse, and gets what earlier calls'
	// judgements found.
	goal := ""
	approved := in.GoalApproval != nil && in.GoalApproval.goalRevision == s.EffectiveGoal().Revision &&
		in.GoalApproval.attempt == alignmentAttempt(attempt)
	goalEligible := !approved && in.AlignmentPolicy != "off" && s.EffectiveGoal().Status != constraints.GoalComplete
	if changing && goalEligible {
		goal = s.EffectiveGoal().Text
	}
	observing := observedShell(in.Tool) && in.ToolUseID != "" && localConstraintsOn()
	var warnings []string
	var blockingGoal *constraints.AskRecord
	var blockingFlag constraints.DriftResult
	var blockingJudgement string
	warn := in.AlignmentPolicy == devconfig.LocalActionNotify
	extracted := map[string]bool{}
	for _, c := range s.AllConstraints() {
		extracted[c.UID] = c.Source == constraints.SourceExtracted
	}
	var warnedGoal, warnedConstraint bool
	// A goal flag in block mode is told to the agent first (reminded); the
	// developer is asked when the agent was reminded already or the call in
	// hand cannot be undone. heldReminder is the reminder an agent that can
	// be told nothing on a call that goes on gets by holding the call once.
	var reminded, heldFlags []constraints.DriftResult
	var heldReminder []string
	// heldWarned are earlier calls' warn-rule breaks a hold tells the agent,
	// from the judgements heldJudgements: recorded and delivered once the
	// hold is written.
	var heldWarned []warnedFinding
	var heldJudgements []string
	// heldAt indexes, in considered, the warn-rule breaks a hold is to tell:
	// deferred instead when no hold is written.
	var heldAt []int
	// ruleWarning is the first warn-rule break this call's answer tells the
	// agent, which the timeline shows it warned for.
	ruleWarning := ""
	remindedHere, passedGoal := false, false
	remindToken := constraints.NewUID()
	irreversibleNow := sync.OnceValue(func() bool {
		home, _ := os.UserHomeDir()
		_, bad := safety.IrreversibilityGoalPath(in.Tool, in.Input, in.Cwd, home, func(server, tool string) (inventory.Hints, bool) {
			facts := mcpFacts(in.Scope.Provider, in.Cwd, in.Scope.Checkout)
			if facts == nil {
				return inventory.Hints{}, false
			}
			t := facts(server, tool)
			return inventory.Hints{ReadOnlyKnown: t.ReadOnlyKnown, ReadOnly: t.ReadOnly, Destructive: t.Destructive, OpenWorld: t.OpenWorld}, t.Annotated
		})
		return bad
	})
	var goalAssessment, goalWarning string
	var items []constraints.BatchItem
	var judgedItems []constraints.JudgedItem
	judgedNow := map[string]constraints.ActiveRule{}
	// Every rule active now, applicable to this call or not: an earlier
	// call's verdict is acted on only for the revision it was judged on.
	currentRules := map[string]constraints.ActiveRule{}
	for _, r := range activeRules(in.Rules, s) {
		currentRules[r.UID] = r
	}
	for _, r := range judged {
		items = append(items, constraints.BatchItem{ID: r.UID, Criterion: r.Text})
		judgedItems = append(judgedItems, constraints.JudgedItem{UID: r.UID, Revision: r.RevisionUID, Label: r.Label, Text: r.Text, Source: r.Source})
		judgedNow[r.UID] = r
		considered = append(considered, Considered{RuleUID: r.UID, Label: r.Label, Source: r.Source, Method: constraints.MethodJudged, Result: "judged_after"})
	}
	if goal != "" {
		considered = append(considered, Considered{RuleUID: constraints.GoalItemID, Label: "goal", Source: constraints.SourceSession, Method: "goal", Result: "judged_after"})
	}
	var stage *constraints.PostJudgement
	if len(items) > 0 || goal != "" || observing {
		s.Selection = constraints.TurnSelection(ctx, in.Scope, s)
		basis = constraints.DecisionBasis(s)
		id := in.ToolUseID
		if observedShell(in.Tool) {
			id = stagedShellID(ctx, in.Scope, in.ToolUseID)
		}
		if id == "" {
			id = attempt.Fingerprint
		}
		reasoning, firstMessage, plan := "", "", []string(nil)
		if goal != "" || observing && goalEligible {
			plan, firstMessage = s.AgentPlan, s.FirstMessageForGoal()
			if in.Reasoning != nil {
				reasoning = PrepareReasoning(in.Reasoning())
			}
		}
		observation := ""
		if goal != "" {
			effect := classifyCall(in.Scope, in.Cwd, in.Tool, in.Input)
			observation = structuralGoalEvidence(in.Scope.Provider, s, effect.DriftChanges())
		}
		stage = &constraints.PostJudgement{ID: id, Fingerprint: attempt.Fingerprint, Tool: in.Tool, Trigger: f.trigger(),
			Remote: f.external != nil && len(f.call.Changes) == 0, Inferred: f.inferredOnly(),
			// The call content is redacted before it is stored: a staged
			// judgement keeps no secret, recorded session or not.
			Request: constraints.BatchRequest{Action: goalActionEvidence(f.action(), observation), Reasoning: reasoning, Plan: plan, FirstMessage: firstMessage, Items: items, Goal: goal, Changing: changing, Fingerprint: attempt.Fingerprint},
			Rules:   judgedItems, GoalRevision: s.EffectiveGoal().Revision, At: time.Now().UTC(),
			ObserveGoal: observing && goalEligible && s.EffectiveGoal().Text != ""}
	}

	// Earlier calls' finished judgements. A failed one is a silent note; a
	// break is told once: a warning in notify mode, a question or a held
	// changing call otherwise. A read is never held: what would hold it
	// waits for the next changing call.
	var delivered []string
	var flagged []constraints.DriftResult
	var coverage []*constraints.CheckOccurrence
	resolveJudged := currentJudgedRules(in, s, currentRules)
	for _, j := range constraints.UndeliveredPostJudgements(s) {
		if j.Status == constraints.PostJudgeFailed {
			considered = append(considered, judgeFailed(j))
			in.Activity.evaluatedLocally(VerdictNotChecked, "per_call", notCheckedReason(j))
			if j.Request.Goal != "" {
				coverage = append(coverage, goalJudgeCoverage(in.Scope, j.GoalRevision, j.Code))
			}
			delivered = append(delivered, j.ID)
			continue
		}
		// rides: the verdict's warning goes with this call's answer, so it
		// is delivered only once that answer is known to carry it (Settle);
		// holdCarries: a hold of this call tells it, once written.
		held, rides, holdCarries := false, false, false
		askPath = j.Trigger
		// A question this call opens (or one still waiting) keeps the
		// verdict until it is answered: the retry finds the answer.
		waiting := func(result string) bool {
			return result == "asked" || result == "pending" || result == "approval_pending" ||
				result == "awaiting_answer" || result == "answered_stop"
		}
		for _, iv := range j.Verdicts.Items {
			ri, _ := j.Rule(iv.ID)
			r, now := judgedNow[iv.ID]
			if !now {
				r = constraints.ActiveRule{UID: ri.UID, RevisionUID: ri.Revision, Label: ri.Label, Text: ri.Text, Source: ri.Source}
			}
			c := Considered{RuleSet: ri.RuleSet, RuleUID: r.UID, Label: r.Label, Source: r.Source, Method: constraints.MethodJudged, Result: iv.Result, Reason: iv.Reason}
			switch cur, active := resolveJudged(ri); {
			case iv.Result != constraints.TextBreaks:
			case !active || cur.RevisionUID != ri.Revision:
				// The rule changed or was removed since the call was
				// judged, whether or not it applies to this call.
				c.Result = "stale"
			case warn && extracted[r.UID]:
				warnedConstraint = true
				warnings = append(warnings, judgedWarning(j, ri, iv.Reason))
				c.Result, rides = "notified", true
			case cur.Action == decide.ActionWarn:
				// A warn rule's break is told to the agent and never asked:
				// with the answer of this call, or, where no answer can
				// carry it, by holding the next changing call once.
				w := ruleWarned(in.Scope, in.ToolUseID, j.ID, cur, judgedSubject(j))
				switch _, free := contextFree(in.Contract); {
				case stopped:
					// Another rule stops this call: its answer is that rule's,
					// and the warning waits for a call that goes on.
					held = true
					c.Result = "deferred"
				case !free:
					warnings = append(warnings, judgedWarning(j, ri, iv.Reason))
					res.warned = append(res.warned, w)
					if ruleWarning == "" {
						ruleWarning = w.summary()
					}
					c.Result, rides = "notified", true
				case !changing:
					held = true
					c.Result = "deferred"
				default:
					heldReminder = append(heldReminder, judgedWarning(j, ri, iv.Reason))
					heldWarned = append(heldWarned, w)
					holdCarries = true
					c.Result = "reminded"
					heldAt = append(heldAt, len(considered)) // c is appended below
				}
			case !changing:
				held = true
				c.Result = "deferred"
			default:
				c.Result = breaks(r, constraints.MethodJudged, judgedAfterQuestion(j, ri, iv.Reason), iv.Reason)
				held = held || waiting(c.Result)
			}
			considered = append(considered, c)
		}
		if g := j.Verdicts.Goal; g != nil {
			gr := constraints.ActiveRule{UID: constraints.GoalItemID, RevisionUID: strconv.Itoa(j.GoalRevision), Label: "goal", Source: constraints.SourceSession}
			c := Considered{RuleUID: gr.UID, Label: gr.Label, Source: gr.Source, Method: "goal", Result: g.Result, Reason: g.Reason}
			flag := postGoalFlag(s, j)
			switch {
			case g.Result != constraints.TextBreaks:
				passedGoal = passedGoal || !j.WindowUncertain && g.Result == constraints.TextOK && j.GoalRevision == s.EffectiveGoal().Revision
			case j.GoalRevision != s.EffectiveGoal().Revision:
				c.Result = "stale"
			case goalUnderReview(s, flag):
				// The agent is undoing its own change at the end of the
				// run: not drift.
				c.Result = "under_review"
			case warn && in.GoalWarned:
				c.Result, rides = "notified", true
			case j.Inferred && check.Act(check.ActAsk, check.GradeInferred, check.OnUnknownAskOnce, false) == check.ActNote:
				// Only the tool's name says the call changed anything: the
				// flag is a note, never a hold or a question.
				c.Grade, c.OnUnknown, c.Action, c.Result = check.GradeInferred, check.OnUnknownAskOnce, check.ActNote, "noted"
				reason := " Only the tool's name says it changes anything."
				if j.WindowUncertain {
					reason = " Worktree evidence did not establish an attributable change."
				}
				warnings = append(warnings, goalNoticeText(s.EffectiveGoal().Text, j.Trigger, *g)+reason)
				if warn {
					res.warned = append(res.warned, goalWarned(in.Scope, in.ToolUseID, j.ID, judgedSubject(j)+" may not serve the session goal"))
				}
			case warn:
				warnedGoal = true
				warnings = append(warnings, goalNoticeText(s.EffectiveGoal().Text, j.Trigger, *g))
				res.warned = append(res.warned, goalWarned(in.Scope, in.ToolUseID, j.ID, judgedSubject(j)+" may not serve the session goal"))
				goalAssessment = goalAssessmentOf(j, g.Reason)
				flagged = append(flagged, flag)
				c.Result, rides = "notified", true
			case !changing:
				held = true
				c.Result = "deferred"
			case stopped:
				res.AlsoBreaks = append(res.AlsoBreaks, breakLine(gr, g.Reason))
				c.Result = "named"
			case !remindedHere && !constraints.DriftReminded(s, flag) && !irreversibleNow():
				// The first flag under this goal goes to the agent, with
				// the reason; the developer is not asked.
				remindedHere = true
				goalAssessment = goalAssessmentOf(j, g.Reason)
				warnedGoal = true
				text := goalNoticeText(s.EffectiveGoal().Text, j.Trigger, *g)
				c.Result = "reminded"
				if _, free := contextFree(in.Contract); free {
					heldReminder = append(heldReminder, text)
					heldFlags = append(heldFlags, flag)
				} else {
					warnings = append(warnings, text)
					reminded = append(reminded, flag)
					rides = true
				}
			case in.AlignmentPolicy == devconfig.LocalActionBlock:
				// Every provider uses the same goal-drift confirmation.
				if blockingGoal != nil || ask != nil {
					named = append(named, breakLine(gr, g.Reason))
				} else {
					blockingGoal = &constraints.AskRecord{RuleUID: gr.UID, RuleRevisionUID: gr.RevisionUID,
						Label: gr.Label, Method: constraints.MethodAlignmentGoal, Path: path,
						Fingerprint: attempt.Fingerprint, InputDigest: attempt.Fingerprint,
						Reason: constraints.DriftExplanation(s, flag, nil) + "\n" + goalAssessmentLines(*g) + "\n" + goalAskWhy(irreversibleNow())}
					blockingFlag, blockingJudgement = flag, j.ID
					goalAssessment = goalAssessmentOf(j, g.Reason)
					held = true // until the question is answered
				}
				c.Result = "breaks"
			default:
				c.Result = breaks(gr, "goal", goalQuestionText(s.EffectiveGoal().Text, j.Trigger, *g, irreversibleNow()), g.Reason)
				held = held || waiting(c.Result)
			}
			considered = append(considered, c)
		}
		switch {
		case held:
		case holdCarries:
			// Delivered by the hold, once it is written.
			heldJudgements = append(heldJudgements, j.ID)
		case rides:
			res.notified = append(res.notified, j.ID)
		default:
			delivered = append(delivered, j.ID)
		}
	}
	// A reminder still open (no goal check has passed a call since) means the
	// agent has not shown it is back on the goal: an irreversible step asks
	// the developer, whether or not a new flag came with it.
	if goal != "" && in.AlignmentPolicy == devconfig.LocalActionBlock && blockingGoal == nil && ask == nil && !stopped &&
		!passedGoal && !remindedHere && constraints.GoalReminderOpen(s) && irreversibleNow() {
		flag := constraints.DriftResult{OccurrenceID: constraints.NewCheckOccurrenceID(), Active: true,
			GoalRevision: s.EffectiveGoal().Revision, Segment: s.Drift.Segment, DecisionRevision: s.Drift.DecisionRevision,
			ActionKey: "goal_judge\x00" + attempt.Fingerprint, Tool: in.Tool,
			Signals: []constraints.DriftSignal{{Kind: constraints.SignalGoalJudge, Path: f.trigger()}}}
		blockingGoal = &constraints.AskRecord{RuleUID: constraints.GoalItemID, RuleRevisionUID: strconv.Itoa(s.EffectiveGoal().Revision),
			Label: "goal", Method: constraints.MethodAlignmentGoal, Path: path,
			Fingerprint: attempt.Fingerprint, InputDigest: attempt.Fingerprint,
			Reason: constraints.DriftExplanation(s, flag, nil) + "\n" + goalOpenReminderLine + "\n" + goalAskWhy(true)}
		blockingFlag = flag
		considered = append(considered, Considered{RuleUID: constraints.GoalItemID, Label: "goal", Source: constraints.SourceSession,
			Method: "goal", Result: "breaks", Reason: goalOpenReminderLine})
	}
	askPath = path
	// The exact warn-rule breaks of this call: told with its answer, or, where
	// no answer can carry them, by holding this exact call once.
	var heldExact []constraints.ActiveRule
	for i, r := range exactWarned {
		w := ruleWarned(in.Scope, in.ToolUseID, attempt.Fingerprint, r, f.subject())
		c := &considered[exactWarnedAt[i]]
		switch _, free := contextFree(in.Contract); {
		case stopped:
			// Another rule stops the call: its answer names this break too.
			res.AlsoBreaks = append(res.AlsoBreaks, breakLine(r, ""))
			c.Result = "named"
		case !free:
			warnings = append(warnings, exactRuleWarning(r, f.trigger(), false))
			res.warned = append(res.warned, w)
			if ruleWarning == "" {
				ruleWarning = w.summary()
			}
			c.Result = "notified"
		case !constraints.WasShown(s, constraints.ShownRuleWarned, r.UID, r.RevisionUID+"\x00"+attempt.Fingerprint):
			heldReminder = append(heldReminder, exactRuleWarning(r, f.trigger(), true))
			heldExact = append(heldExact, r)
			c.Result = "reminded"
			heldAt = append(heldAt, exactWarnedAt[i])
		default:
			// Held once already: the same call goes on, recorded as warned.
			res.warned = append(res.warned, w)
			if ruleWarning == "" {
				ruleWarning = w.summary()
			}
			c.Result = "noted"
		}
	}
	staged, full := false, false
	if stage != nil || passedGoal || len(delivered) > 0 || len(flagged) > 0 || len(reminded) > 0 || len(heldFlags) > 0 {
		if _, err := constraints.Update(in.Scope, func(st *constraints.State) error {
			if !current(*st) {
				return constraints.ErrAttemptUnavailable
			}
			for _, id := range delivered {
				constraints.MarkPostJudgementDelivered(st, id)
			}
			if passedGoal {
				constraints.NoteGoalPassed(st, time.Now().UTC().Round(0))
			}
			// A flagged call already ran: the end-of-run review names it.
			for _, flag := range flagged {
				constraints.FlagDrift(st, flag, "", "", time.Now().UTC().Round(0))
			}
			// The agent's first flag under a goal is recorded as a reminder,
			// so the same flag again asks the developer. One carried by this
			// call's answer is provisional until the answer is known (Settle);
			// one carried by a hold is told by the hold itself.
			for _, flag := range reminded {
				constraints.RemindDrift(st, flag, "", remindToken, time.Now().UTC().Round(0))
			}
			for _, flag := range heldFlags {
				constraints.RemindDrift(st, flag, "", "", time.Now().UTC().Round(0))
			}
			if stage != nil {
				staged = constraints.StagePostJudgement(st, *stage)
				full = !staged
			}
			return nil
		}); err != nil {
			logger.Printf("local constraints: record the post-call judgements: %v", err)
			if err == constraints.ErrAttemptUnavailable {
				return refuseChanged()
			}
		}
	}
	res.scope = in.Scope
	if len(reminded) > 0 {
		res.pending = remindToken
	}
	switch {
	case staged:
		res.staged = stage.ID
	case full:
		// The staging cap is full of judgements still on their way: this
		// call is not judged, a silent note with its reason.
		coverage = append(coverage, goalJudgeCoverage(in.Scope, stage.GoalRevision, constraints.JudgedQueueFull))
	}
	for _, o := range coverage {
		constraints.EmitCheckOccurrence(*o)
	}

	if len(warnings) > 0 {
		key := constraints.CallActionKey(in.Tool, call.Changes, attempt)
		if warnedGoal {
			goalWarning = "notify"
		}
		res.Notification = JoinNotes(res.Notification, TruncateBytes(strings.Join(warnings, "\n"), 3000))
		res.warn("flagged against your goal or rules")
		if in.AlignmentNote == "" && (warnedConstraint || warnedGoal) {
			home, _ := devconfig.Home()
			assessment := ""
			if warnedGoal {
				assessment = intervention.GoalDrift
			}
			recordAlignmentHistory(home, logger, in.Scope, intervention.Entry{
				Cause: alignmentCauses(warnedConstraint, warnedGoal, false), Outcome: intervention.Notify, Policy: in.AlignmentPolicy,
				At: time.Now().UTC(), GoalRevision: s.EffectiveGoal().Revision, ActionKey: key,
				GoalAssessment: assessment,
			}, in.ToolUseID)
		}
	}

	if grantPending && !stopped || !isCurrent() {
		return refuseChanged()
	}
	res.finalCheck, res.checkScope = current, in.Scope
	res.Considered = considered
	if asked >= MaxAsksPerSession || judgedCapped {
		if note := capNote(in.Scope, asked); note != "" {
			res.Notification = JoinNotes(res.Notification, note)
			res.warn("question limit reached for this session")
		}
	}
	if len(standing) > 0 && ask == nil && !stopped && blockingGoal == nil {
		handled, written := localDenyWritten(stdout, logger, in.Contract, in.Scope.SessionID, standingText(in.Tool, standing),
			"ask_standing", nil, in.Activity)
		res.Handled, res.preflightPhase, decision = handled, denialPhase(written), perCallBlock
	}
	if ask != nil && !stopped {
		var opened constraints.AskRecord
		_, err := constraints.Update(in.Scope, func(st *constraints.State) error {
			if !current(*st) {
				return constraints.ErrAttemptUnavailable
			}
			opened = constraints.OpenAsk(st, ask.rec, time.Now().UTC())
			cause := constraints.CauseJudged
			if ask.rec.Method == constraints.MethodExact {
				cause = constraints.CauseConstraint
			}
			constraints.CountInterruption(st, cause)
			return nil
		})
		if err == nil {
			contract := WithContext(in.Contract, "PreToolUse", JoinNotes(in.AlignmentNote, res.Notification))
			// Shown only where the ask becomes a deny: a native prompt
			// already puts the question in front of the developer.
			stop := Notice{Kind: NoticeBlock, Cause: "needs your answer: " + opened.Reason, Ref: opened.ID,
				Detail: askReplyDetail(opened.ID)}
			applied := ApplyAsk(stdout, Ask{ID: opened.ID, Reason: opened.Reason, NoNativePrompt: in.NoNativeAsk}, WithAlsoBreaks(WithNotice(contract, stop), Breaks(named)), in.Activity)
			res.Handled = applied.Emitted
			res.preflightPhase = responsePhase(applied)
			decision = perCallAsk
		} else if err == constraints.ErrAttemptUnavailable {
			return refuseChanged()
		}
	}
	// An agent that can be told nothing on a call that goes on gets its first
	// goal flag by holding this call once: the deny carries the reminder, and
	// the same call made again is not held (the flag was delivered with it).
	heldWritten := false
	if len(heldReminder) > 0 && !res.Handled && blockingGoal == nil && !stopped {
		budget, _ := contextFree(in.Contract)
		handled, written := localDenyWritten(stdout, logger, in.Contract, in.Scope.SessionID, goalHeldReason(heldReminder, budget),
			"drift_held", nil, in.Activity)
		res.Handled, res.preflightPhase = handled, denialPhase(written)
		if handled {
			decision = perCallHold
		}
		heldWritten = written
		if written {
			// Only a hold written whole told the agent: its warn-rule breaks
			// are marked told (this exact call, made again, goes on) and the
			// earlier calls' are delivered and recorded, since those calls ran.
			if len(heldExact) > 0 || len(heldJudgements) > 0 {
				if _, err := constraints.Update(in.Scope, func(st *constraints.State) error {
					at := time.Now().UTC().Round(0)
					for _, r := range heldExact {
						constraints.MarkShown(st, constraints.ShownRuleWarned, r.UID, r.RevisionUID+"\x00"+attempt.Fingerprint, at)
					}
					for _, id := range heldJudgements {
						constraints.MarkPostJudgementDelivered(st, id)
					}
					return nil
				}); err != nil {
					logger.Printf("local constraints: record the held warnings: %v", err)
				}
			}
			recordWarnings(logger, in.Scope, heldWarned)
		}
	}
	if !heldWritten {
		// No hold told these warn-rule breaks: they wait for a later call.
		for _, i := range heldAt {
			considered[i].Result = "deferred"
		}
	}
	// A goal break asked by a deny carrying the question (no native ask)
	// is answered here; a granted answer lets the call go on, flagged.
	goalGranted := false
	if blockingGoal != nil && !res.Handled {
		res.Handled, goalGranted, res.preflightPhase, res.desktopClaim = blockSemanticGoal(ctx, stdout, logger, in, *blockingGoal, blockingFlag, attempt, reservation, current)
		if res.Handled {
			decision = perCallBlock
		}
		// The verdict is settled once its question is answered: allowed,
		// or declined and told once.
		if _, err := constraints.Update(in.Scope, func(st *constraints.State) error {
			if goalGranted || !slices.ContainsFunc(constraints.PendingDriftQuestions(*st), func(q constraints.DriftPending) bool {
				return q.Result.ActionKey == blockingFlag.ActionKey
			}) {
				constraints.MarkPostJudgementDelivered(st, blockingJudgement)
			}
			return nil
		}); err != nil {
			logger.Printf("local constraints: settle the goal verdict: %v", err)
		}
	}
	// A call that goes on is flagged for the end-of-run review when the
	// developer let a break through, a session constraint is not checked
	// yet, or the goal judge flagged it.
	goesOn := changing && !stopped && !res.Handled
	notChecked := sessionUncompiled(uncompiled)
	allowed := spent
	if goalGranted {
		allowed = append(slices.Clone(spent), constraints.ActiveRule{UID: constraints.GoalItemID, Label: "goal", Source: constraints.SourceSession})
	}
	if !stopped && !res.Handled && len(spent) > 0 || goesOn && (len(notChecked) > 0 || goalGranted) {
		// A spent continue grant is saved, or the retry could pass twice.
		// The flags stay pending until the call's final answer (Settle).
		pending := ""
		if goesOn {
			pending = remindToken
		}
		if _, err := constraints.Update(in.Scope, func(st *constraints.State) error {
			if !current(*st) {
				return constraints.ErrAttemptUnavailable
			}
			now := time.Now()
			if len(spent) > 0 {
				record, err := reservation.propose(st)
				if err != nil {
					return err
				}
				for _, r := range spent {
					if !constraints.ReserveAskGrant(st, reservation.key, &record, askGrants[r.UID]) {
						return constraints.ErrAttemptUnavailable
					}
				}
				if !in.Scope.RuleDecisionsOnly {
					constraints.PutToolAttempt(st, reservation.key, record)
				}
			}
			if goesOn {
				at := now.UTC().Round(0)
				flagPerCall(st, call.Changes, allowed, notChecked, in.ToolUseID, pending, at)
			}
			return nil
		}); err == nil {
			if pending != "" {
				res.pending = pending
			}
			res.scope = in.Scope
		} else if len(spent) > 0 || err == constraints.ErrAttemptUnavailable {
			refused := refuseChanged()
			reservation.settle(logger, refused.preflightPhase)
			res.desktopClaim.settle(logger, refused.preflightPhase)
			return refused
		}
	}
	if len(spent) > 0 || goalGranted {
		res.reservation = reservation
	}
	if res.Handled {
		res.desktopClaim.settle(logger, res.preflightPhase)
		res.desktopClaim = nil
	}
	res.Decision = decision
	switch {
	case decision == perCallAllow && goalWarning != "":
		in.Activity.evaluatedLocally(goalWarning, "per_call", goalAssessment)
	case decision == perCallAllow && ruleWarning != "":
		// The call goes on having broken a warn rule: the timeline shows it
		// as warned.
		in.Activity.evaluatedLocally(decide.ActionWarn, "per_call", ruleWarning)
	default:
		in.Activity.evaluatedLocally(decision, "per_call", "")
	}
	trace.Emit(trace.Record{Provider: in.Scope.Provider, SessionID: in.Scope.SessionID, Stage: trace.StagePerCall,
		Outcome: decision, Summary: in.Tool, DurMS: float64(time.Since(start).Microseconds()) / 1000,
		Detail: map[string]any{"tool": in.Tool, "kind": kind, "considered": considered, "decision": decision, "classified_by": f.classifiedBy}})
	return res
}

// goalUnderReview reports a flag on a file the end-of-run review named while
// it runs: the agent is undoing its own change there.
func goalUnderReview(s constraints.State, r constraints.DriftResult) bool {
	p := r.Signals[0].Path
	return p != "" && s.Run.ReviewSent && !s.Run.ReviewDone && slices.Contains(s.Run.ReviewFiles, p)
}

// sessionUncompiled are the session's own constraints among the rules not
// checked yet. An authored rule without a check is left out: it may stay
// that way, and would flag every change of every run.
func sessionUncompiled(rules []constraints.ActiveRule) []constraints.ActiveRule {
	var out []constraints.ActiveRule
	for _, r := range rules {
		if r.Source == constraints.SourceSession {
			out = append(out, r)
		}
	}
	return out
}

// flagPerCall flags a call that goes on: each of its files once per rule
// the developer let through after a question, and each session constraint
// not checked yet once per run, on the first file changed under it. A
// constraint stays unchecked while the on-device helper is down (a compile
// that definitively failed is advisory and never flags), so flagging it per
// file would name it on every change. A change without a file is not
// flagged here.
func flagPerCall(st *constraints.State, changes []constraints.FileChange, spent, notChecked []constraints.ActiveRule, toolUseID, pending string, now time.Time) {
	for _, fc := range changes {
		p := fc.CanonicalPath
		if p == "" {
			p = fc.Path
		}
		if p == "" {
			continue
		}
		shown := constraints.ShownPath(p, st.ProjectRoot)
		for _, r := range spent {
			what := r.Label
			if r.UID == constraints.GoalItemID {
				what = "the session goal"
			}
			constraints.FlagChange(st, constraints.FlaggedChange{Path: shown, Kind: constraints.FlagJudgedAllowed, Rule: r.UID,
				Reason: "may break " + what + "; the developer let it through", ToolUseID: toolUseID, Pending: pending, At: now})
		}
		for _, r := range notChecked {
			if !constraints.RuleFlagged(*st, constraints.FlagNotChecked, r.UID) {
				constraints.FlagChange(st, constraints.FlaggedChange{Path: shown, Kind: constraints.FlagNotChecked, Rule: r.UID,
					Reason: "was made while " + r.Label + " was not checked yet", ToolUseID: toolUseID, Pending: pending, At: now})
			}
		}
	}
}

// outcomeBreaks is an exact check's verdict that the call breaks the rule.
const outcomeBreaks = celcheck.OutcomeBreaks

// perCallFrame is one call as the per-call evaluation sees it: the session,
// the call's CEL input, and the rules that may apply.
type perCallFrame struct {
	transferHold      string
	transferChecks    []Considered
	native            *perCallFrame
	commandGap        bool
	s                 constraints.State
	call              celcheck.Call
	kind              string
	changing          bool
	shape             constraints.CallShape
	apply, uncompiled []constraints.ActiveRule
	unresolved        []constraints.ActiveRule
	// remote is a write to a remote MCP server: no file changes, so no
	// file rule applies, but it is work the goal is checked against.
	external     *constraints.ExternalAction
	classifiedBy string
	autonomous   bool
	// connector is the input of an MCP call, for the on-device judge only
	// (proposedEffect). It is never stored.
	connector json.RawMessage
}

// PerCallChange is the per-call decision of whether a call changes
// something, which decides whether the goal is judged on it: the call's file
// changes, its remote MCP action, its kind, and whether it counts as
// changing.
type PerCallChange struct {
	Changes  []constraints.FileChange
	External *constraints.ExternalAction
	Kind     string
	Changing bool
	// ClassifiedBy is the evidence that decided an MCP call's class
	// (filesystem, local_path, hint, name); "" for any other tool.
	ClassifiedBy string
}

// PerCallChanging makes that decision for one call in a session's scope. A
// shell command is changing unless the shared shell effect model reads it
// as reads-only (constraints.ShellReadsOnly); its kind stays command, so a
// rule's CEL input is the same either way.
func PerCallChanging(scope constraints.Scope, cwd, tool string, input json.RawMessage) PerCallChange {
	return perCallChangeForEffect(cwd, tool, input, classifyCall(scope, cwd, tool, input))
}

func perCallChangeForEffect(cwd, tool string, input json.RawMessage, e constraints.MCPEffect) PerCallChange {
	kind := checkinput.Kind(tool, len(e.Changes) > 0)
	changing := kind == checkinput.KindChange || e.External != nil ||
		(kind == checkinput.KindCommand && !constraints.ShellReadsOnly(tool, input, cwd))
	if !changing {
		// Muse's bash_input types a command line into a shell that is already
		// running: it is judged as that command is, so an irreversible line
		// typed there is not a call the goal check never sees.
		if text, ok := safety.TypedShellText(tool, input); ok {
			typed, _ := json.Marshal(map[string]string{"command": text})
			changing = !constraints.ShellReadsOnly("Bash", typed, cwd)
		}
	}
	return PerCallChange{Changes: e.Changes, External: e.External, Kind: kind, Changing: changing, ClassifiedBy: e.ClassifiedBy}
}

// newPerCallFrame builds the frame, or reports false when nothing about the
// call is evaluated (a read with reads unchecked, or no session state).
func newPerCallFrame(in PerCallInput) (perCallFrame, bool) {
	pc := PerCallChanging(in.Scope, in.Cwd, in.Tool, in.Input)
	if !pc.Changing && !in.CheckReads && !observedShell(in.Tool) {
		return perCallFrame{}, false
	}
	s, err := constraints.Load(in.Scope)
	if err != nil {
		return perCallFrame{}, false
	}
	frame := perCallFrameForState(in, s, pc)
	if pc.Changing || in.CheckReads {
		rules := effectiveActiveRules(in.Rules, s, in.Reservation.autonomous && pc.Kind == checkinput.KindCommand && len(pc.Changes) > 0)
		for _, r := range rules {
			selected := constraints.SelectRule(r, frame.shape)
			if frame.native != nil || frame.commandGap {
				selected = frame.selectAction(r, frame.shape, false, "")
			}
			switch {
			case selected.State == constraints.SelectionMismatch:
				continue
			case selected.State == constraints.SelectionUnknown:
				frame.unresolved = append(frame.unresolved, r)
			case typedTransfer(r):
				frame.checkTransfer(in, r)
			case r.Method == constraints.MethodUncompiled:
				frame.uncompiled = append(frame.uncompiled, r)
			default:
				frame.apply = append(frame.apply, r)
			}
		}
	}
	return frame, true
}

func perCallFrameForState(in PerCallInput, s constraints.State, pc PerCallChange) perCallFrame {
	changes, external, kind, changing := pc.Changes, pc.External, pc.Kind, pc.Changing
	root := in.Scope.Checkout
	if in.ruleCheckout != "" {
		root = in.ruleCheckout
	}
	history, running := sessionCalls(s, root, in.ToolUseID)
	call := celcheck.Call{
		Input: checkinput.Build(checkinput.Params{Tool: in.Tool, ToolInput: in.Input, RepoRoot: root, Changes: changes,
			Session: checkinput.Session{Goal: s.EffectiveGoal().Text, History: history}}),
		Root: root, Changes: changes, Running: running,
	}
	shape := callShape(call)
	shape.MCP = in.MCP
	if shape.MCP == nil {
		shape.MCP = NativeMCPInvocation(in.Scope.Provider, in.Tool, in.Cwd, in.Scope.Checkout)
	}
	frame := perCallFrame{s: s, call: call, kind: kind, changing: changing, shape: shape, external: external, classifiedBy: pc.ClassifiedBy, autonomous: in.Reservation.autonomous}
	if _, _, ok := check.SplitMCP(in.Tool); ok {
		frame.connector = in.Input
	}
	projected, err := constraints.ProjectMCPCommand(in.Tool, in.Input, shape.MCP)
	if err != nil {
		frame.commandGap = true
	}
	if projected == nil {
		return frame
	}
	// Retain the native action for identity and native checks. Only a verified
	// working directory can give the command local file effects.
	native := frame
	frame.native = &native
	frame.kind = constraints.CallCommand
	frame.call.Changes = slices.Concat(changes, constraints.Normalise("Bash", projected, shape.MCP.ExecutionCWD, nil))
	frame.call.Input = checkinput.Build(checkinput.Params{Tool: "Bash", ToolInput: projected, RepoRoot: root, Changes: frame.call.Changes, Session: call.Input.Session})
	frame.shape = callShape(frame.call)
	frame.shape.MCP = shape.MCP
	return frame
}

// A goal judges the effect of a shell command independently of which
// provider submitted it. Only mark actual native shell calls.
func (f perCallFrame) goalShellTool() string {
	if f.external == nil && f.kind == checkinput.KindCommand {
		return f.call.Input.Action.Tool
	}
	return ""
}

// action is the call as text that may be stored or shown: an external action
// by its server and tool alone (its input stays out), anything else as
// actionSummary. proposedEffect gives the on-device judge the input too.
func (f perCallFrame) action() string {
	if f.external != nil {
		return f.external.String()
	}
	return actionSummary(f.call)
}

// inferredOnly reports a call whose only change is an external action that
// only the tool's name says writes: inferred evidence, which check.Act lets
// note at most.
func (f perCallFrame) inferredOnly() bool {
	return f.external != nil && len(f.call.Changes) == 0 && f.external.Grade == check.GradeInferred
}

// evalExact runs one exact rule's CEL check on the call, within the rule's
// scope for a change.
func (f perCallFrame) evalExact(r constraints.ActiveRule) celcheck.Result {
	chk, err := celcheck.Compile(r.Expr)
	if err != nil {
		return celcheck.Result{Err: err}
	}
	if f.native != nil && constraints.SelectRule(r, f.native.shape).State == constraints.SelectionMatch {
		result := f.native.evalExact(r)
		if result.Breaks || result.Err != nil || f.selectProjected(r, f.shape, false, "").State != constraints.SelectionMatch {
			return result
		}
	}
	sc := f.call
	if f.kind == checkinput.KindChange || f.autonomous && f.kind == checkinput.KindCommand && len(sc.Changes) > 0 {
		sc = f.call.Scoped(scopeOrAll(r.Scope))
	}
	return chk.Eval(sc)
}

// capNote is the one-time summary once the session's asks are capped.
func capNote(scope constraints.Scope, asked int) string {
	note := ""
	_, _ = constraints.Update(scope, func(st *constraints.State) error {
		if st.Asks.CapNoted {
			return nil
		}
		st.Asks.CapNoted = true
		n := max(asked, st.Interruptions.Judged)
		note = fmt.Sprintf("OpenBox stopped asking after %d questions in this session; it still records what it judges. `openbox session show` lists them.", n)
		return nil
	})
	return note
}

// ruleModes is what each rule action does on proven evidence, as check.Act
// takes it: every on_violation value (decide.ViolationActions) and a
// session rule's allow. TestRuleModeCoversEveryOnViolation keeps it whole.
var ruleModes = map[string]check.Action{
	decide.ActionWarn:        check.ActNote,
	decide.ActionBlock:       check.ActBlock,
	decide.ActionApprove:     check.ActAsk,
	decide.ActionAcknowledge: check.ActAsk,
	decide.ActionAllow:       check.ActNote,
}

// ruleMode is ruleModes[action]. An action outside it never reaches here
// (rule files and packs are validated); were it to, it asks, never passes.
func ruleMode(action string) check.Action {
	if m, ok := ruleModes[action]; ok {
		return m
	}
	return check.ActAsk
}

// breakDecision is what an exact break comes to under the rule's
// on_violation: a block, or a hold for the developer's (or an admin's)
// acknowledgement. An allow-on-violation rule lets the call through, and so
// does a warn rule, whose break the agent is told about.
func breakDecision(action string) string {
	switch action {
	case decide.ActionBlock:
		return perCallBlock
	case decide.ActionAllow, decide.ActionWarn:
		return perCallAllow
	}
	return perCallRequireApproval
}

var decisionRank = map[string]int{perCallAllow: 0, perCallAsk: 1, perCallRequireApproval: 2, perCallBlock: 3}

func stricterDecision(a, b string) string {
	if decisionRank[b] > decisionRank[a] {
		return b
	}
	return a
}

// uncheckedNote tells the agent which constraints that apply to the call
// OpenBox could not check, so they are never silently passed over.
func uncheckedNote(rules []constraints.ActiveRule) string {
	if len(rules) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("OpenBox could not check these constraints for this call: they are not checked yet (the configured model has not compiled them). Follow them anyway; the developer can see them with `openbox session show` or `openbox rules show`.")
	for _, r := range rules {
		fmt.Fprintf(&b, "\n- %s: %s", r.Label, strings.Join(strings.Fields(r.Text), " "))
	}
	return TruncateBytes(b.String(), 3000)
}

// callShape is the pre-filter's view of the call: changes inside the
// repository by path, a change with no known path, or a read's target.
func callShape(c celcheck.Call) constraints.CallShape {
	shape := constraints.CallShape{Kind: c.Input.Action.Kind}
	for _, ch := range c.Input.Action.Changes {
		switch {
		case ch.Path == "" && ch.Coverage == constraints.CoverageUnavailable:
			shape.UnknownPath = true
		case checkinput.IsInRepo(ch.Path):
			shape.Paths = append(shape.Paths, ch.Path)
		}
	}
	if shape.Kind == checkinput.KindRead && checkinput.IsInRepo(c.Input.Action.Target) {
		shape.Paths = append(shape.Paths, c.Input.Action.Target)
	}
	return shape
}

// actionSummary is what the judge sees of the call: the tool and target,
// then the command or each change's path with its added and removed lines,
// capped. It stays on the Mac.
func actionSummary(c celcheck.Call) string {
	a := c.Input.Action
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s\n", a.Tool, a.Target)
	if a.Command != "" && a.Command != a.Target {
		fmt.Fprintf(&b, "$ %s\n", a.Command)
	}
	for _, ch := range a.Changes {
		if b.Len() > 6<<10 {
			break
		}
		fmt.Fprintf(&b, "%s %s\n", ch.Op, ch.Path)
		for _, l := range ch.Removed {
			fmt.Fprintf(&b, "- %s\n", l)
		}
		for _, l := range ch.Added {
			fmt.Fprintf(&b, "+ %s\n", l)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return strings.TrimSpace(line)
}

func scopeOrAll(scope []string) []string {
	if len(scope) == 0 {
		return []string{"**"}
	}
	return scope
}

// activeRules turns the authored rules and the session's judged
// constraints into what the per-call evaluation checks. Only active rules
// ask; a typed check is shown through its CEL form; the built-in component
// reuse check keeps its own path.
func activeRules(rules []orgconstraints.Rule, s constraints.State) []constraints.ActiveRule {
	return effectiveActiveRules(rules, s, false)
}

func effectiveActiveRules(rules []orgconstraints.Rule, s constraints.State, legacyCommandEffect bool) []constraints.ActiveRule {
	return evaluatedRules(rules, s, legacyCommandEffect, false)
}

// evaluatedRules is effectiveActiveRules that also admits the rules in
// probation when probation is set. Only the Catalyst pre-action pass sets it:
// it records what such a rule would have done and lets the call through.
// Every other caller acts on what it finds, so it sees active rules only.
func evaluatedRules(rules []orgconstraints.Rule, s constraints.State, legacyCommandEffect, probation bool) []constraints.ActiveRule {
	var out []constraints.ActiveRule
	for _, r := range rules {
		if r.Status != "active" && !(probation && r.Status == constraints.RuleProbation) {
			continue
		}
		trig := decodeRuleTrigger(r.Trigger)
		var chk map[string]any
		if json.Unmarshal(r.Check, &chk) != nil {
			continue
		}
		a := constraints.ActiveRule{UID: r.RuleUID, RevisionUID: r.RuleRevisionUID, CheckRevisionUID: RuleCheckRevision(r), Status: r.Status,
			Label: r.Label, Text: r.Instruction, Source: ruleSource(r.ScopeType), Scope: trig.Paths, Selector: trig.Selector, Action: r.OnViolation}
		if typedTransfer(a) {
			// The versioned predicate owns applicability, including for rules
			// that previously carried a judged check with inferred file kinds.
			a.Method = constraints.MethodJudged
			out = append(out, a)
			continue
		}
		switch engine, _ := chk["engine"].(string); {
		case chk == nil:
			a.Method = constraints.MethodUncompiled
		case engine == "cel":
			a.Method, a.Expr = constraints.MethodExact, fmt.Sprint(chk["expr"])
			if at, ok := chk["applies_to"].(map[string]any); ok {
				a.Kinds, a.Paths = anyStrings(at["kinds"]), anyStrings(at["paths"])
			}
		case engine == "judge" || (chk["kind"] == "judged" && chk["family"] == "text-criterion"):
			a.Method = constraints.MethodJudged
			if c, _ := chk["criterion"].(string); c != "" {
				a.Text = c
			}
			// The call kinds the rule can be broken by; a check that
			// declares none applies to every kind.
			if at, ok := chk["applies_to"].(map[string]any); ok {
				a.Kinds = anyStrings(at["kinds"])
			}
		case chk["kind"] == "judged":
			continue
		default:
			expr, err := celcheck.FromLegacy(chk)
			if err != nil {
				continue
			}
			a.Method, a.Expr = constraints.MethodExact, expr
			if legacyCommandEffect {
				// Version 1 typed rules covered mutations regardless of the
				// native tool's kind, including a shell redirect with a known path.
				a.Kinds = []string{checkinput.KindCommand}
			}
		}
		out = append(out, a)
	}
	for _, c := range s.AllConstraints() {
		if c.Released {
			continue
		}
		a := constraints.ActiveRule{UID: c.UID, RevisionUID: strconv.Itoa(c.Revision), Label: c.ID, Text: c.Text, Source: constraints.SourceSession}
		switch {
		case c.Check == nil:
			a.Method = constraints.MethodUncompiled
		case c.Check.Kind == constraints.KindJudged:
			a.Method, a.Kinds, a.Scope = constraints.MethodJudged, c.Check.AppliesTo.Kinds, c.Check.AppliesTo.Paths
		default:
			continue // exact session checks are the local gate's
		}
		out = append(out, a)
	}
	return out
}

// RuleCheckRevision identifies r's compiled check: a digest of the check as
// the rule pack serves it, "" for a rule with no check. A recompile changes
// it and leaves the rule's revision (its text and settings) as it was, so a
// count of evaluations restarts when the check changes too. The hook and the
// commands that read the trace back derive it from the same served pack.
func RuleCheckRevision(r orgconstraints.Rule) string {
	var b bytes.Buffer
	if len(r.Check) == 0 || json.Compact(&b, r.Check) != nil || b.String() == "null" {
		return ""
	}
	return constraints.TextHash(b.String())[:32]
}

func ruleSource(scopeType string) string {
	switch scopeType {
	case "user":
		return constraints.SourcePersonal
	case "", "repo":
		return constraints.SourceRepo
	}
	return scopeType
}

func anyStrings(v any) []string {
	l, _ := v.([]any)
	out := make([]string, 0, len(l))
	for _, e := range l {
		if s, ok := e.(string); ok {
			out = append(out, s)
		}
	}
	return out
}

// JoinNotes joins two notes for the agent, either of which may be empty.
func JoinNotes(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return a + "\n\n" + b
}

func ruleSnapshot(rules []orgconstraints.Rule) string {
	b, err := json.Marshal(rules)
	if err != nil {
		return ""
	}
	return constraints.TextHash(string(b))
}

func operationDenied(stdout io.Writer, logger *log.Logger, in PerCallInput, f perCallFrame, reason string) PerCallResult {
	handled, written := localDenyWritten(stdout, logger, in.Contract, in.Scope.SessionID, reason, "operation_review", nil, in.Activity)
	return PerCallResult{Decision: perCallBlock, Handled: handled, preflightPhase: denialPhase(written), Considered: f.operationGaps()}
}
