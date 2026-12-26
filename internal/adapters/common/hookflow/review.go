package hookflow

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/lmstrace"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The end-of-run review: when the agent stops after a run (everything since
// the developer's last prompt) with flagged changes, its Stop is held once
// and it is told the goal, the constraints and each flagged change, so it
// re-checks its work and undoes, by hand, what does not fit before handing
// back. OpenBox keeps paths, not earlier file content, so it never undoes
// anything itself.

// ReviewInstruction ends every review summary. It names the git commands
// the agent must not use, because they would also discard the developer's
// own uncommitted work in those files.
const ReviewInstruction = "Re-check each change above against the goal and constraints. Only undo edits you can independently confirm you made and that do not fit. Edit those files back yourself; do not run git checkout, git restore, git reset or git stash on them, because that would also discard the developer's own uncommitted work. Then say in one or two sentences what you kept and why."

// reviewHeading introduces the flagged changes in the summary.
const reviewHeading = "OpenBox: before you hand back, review the changes OpenBox flagged in this run:"

// Bounds of the summary: the whole Render block plus room for the flagged
// lines, at most maxReviewLines of them, each path cut to maxReviewPath.
const (
	reviewMaxBytes = constraints.RenderMaxChars + 6000
	maxReviewLines = 20
	maxReviewPath  = 200
)

// reviewLockWait bounds the wait for the session lock inside the Stop
// hook's budget; past it the run ends without a review.
const reviewLockWait = 2 * time.Second

// maxStatementBytes bounds the agent's closing statement the trace keeps.
const maxStatementBytes = 2000

// Review trace stages.
const (
	reviewSentStage    = "lms.review.sent"
	reviewDoneStage    = "lms.review.done"
	reviewSkippedStage = "lms.review.skipped"
)

// Why a flagged run was not reviewed.
const (
	reviewSkipPendingQuestion = "pending_question"
	reviewSkipPendingAsk      = "pending_ask"
	reviewSkipStopHookActive  = "stop_hook_active"
	reviewSkipStateError      = "state_error"
	reviewSkipNoTime          = "no_time"
)

// StopEvent is one Stop or SubagentStop as the review reads it. Content
// capture decides whether the agent's last message is kept; Redact, when
// set, is the adapter's content redactor. NoNativeAsk is set for an agent
// whose asks are denies the agent relays (Codex): it stops while the
// developer's question is open.
type StopEvent struct {
	Scope                constraints.Scope
	Hook                 string
	StopHookActive       bool
	NoNativeAsk          bool
	LastAssistantMessage string
	CaptureContent       bool
	Redact               func(string) string
	// MaxLineBytes, when set, is a cap on the agent's hook output: the
	// written line, newline included, stays under it (Muse fails a hook
	// whose output reaches 16 KiB). The summary is then rebuilt within a
	// smaller budget until it fits, the instruction always whole.
	MaxLineBytes int
	// Cleanup, when set, is storage cleanup's request that the agent remove
	// the files the session created. It rides the same one hold: appended to
	// the review when one is sent, or held on its own when the run is clean.
	// It is never a second hold.
	Cleanup *CleanupAsk
	// The rest is for the one Stop message (stop-message.go). Personal is
	// Personal mode, where the review and the cleanup never hold a Stop, and
	// NativeSession is the session its advisories are queued for. Start is
	// when the hook started. MaxReasonBytes is the longest reason that the
	// provider passes to the agent whole.
	Personal       bool
	NativeSession  string
	Start          time.Time
	MaxReasonBytes int
}

// reviewStep is what one Stop comes to.
type reviewStep struct {
	action   string            // "", "sent", "done" or "skipped"
	reason   string            // why it was skipped
	state    constraints.State // the state the summary is written from, when sent
	question string            // the review line's reason the agent was sent
	flagged  []constraints.FlaggedChange
	files    []string
	changed  []string
}

// EndOfRunReview runs the review at the agent's Stop and reports whether it
// wrote the hook's one stdout line, the Stop block (reviewLine).
// A SubagentStop never blocks: the subagent's flagged changes are in the
// parent's run (subagent hooks carry the parent's session id) and are
// reviewed at the parent's Stop. The decision and its mark are one update
// under the session lock, so two Stop hooks cannot both hold the run. Any
// fault ends the run as before, without a review; a review whose line was
// not written is not marked sent.
func EndOfRunReview(ctx context.Context, logger *log.Logger, stdout io.Writer, ev StopEvent) (wrote bool) {
	if ev.Hook != "Stop" || ev.Scope.SessionID == "" {
		return false
	}
	if RuleHandoffStop(ctx, logger, stdout, ev) {
		return true
	}
	if !localConstraintsOn() {
		return cleanupHold(ctx, logger, stdout, ev, false)
	}
	constraints.SetLogger(logger)
	if s, err := constraints.Load(ev.Scope); err == nil && len(s.Run.Flagged) == 0 && !s.Run.ReviewSent {
		return cleanupHold(ctx, logger, stdout, ev, true) // a clean run: no review
	}
	ctx, cancel := context.WithTimeout(ctx, reviewLockWait)
	defer cancel()
	var (
		step        reviewStep
		line        []byte
		withCleanup bool
	)
	if _, err := constraints.UpdateCtx(ctx, ev.Scope, func(s *constraints.State) error {
		step = decideReview(s, ev.StopHookActive, ev.NoNativeAsk)
		if step.action != "sent" {
			return nil
		}
		// The line is built here so the run remembers exactly what it sends.
		var reason string
		var ok bool
		if line, reason, withCleanup, ok = reviewLineWith(logger, step.state, ev.MaxLineBytes, cleanupText(ev)); !ok {
			s.Run.ReviewSent, s.Run.ReviewFiles = false, nil
			step = reviewStep{}
			return nil
		}
		s.Run.ReviewReason = constraints.TextHash(reason)
		step.question = reason
		return nil
	}); err != nil {
		logger.Printf("local constraints: end-of-run review skipped: %v", err)
		step = reviewStep{action: "skipped", reason: reviewSkipStateError}
	}
	switch step.action {
	case "sent":
		n, err := stdout.Write(append(line, '\n'))
		application := ApplyResult{Decision: "block", Refused: true, Emitted: err == nil}
		application.WriteState, application.BytesExpected, application.BytesWritten = applicationWrite(len(line)+1, n, err)
		traceReviewActivity(ctx, ev, step, &application)
		if err != nil {
			logger.Printf("local constraints: write end-of-run review: %v", err)
		}
		if n == 0 {
			// The agent got nothing: the run was not reviewed after all.
			unsendReview(logger, ev.Scope)
			return false
		}
		if err == nil {
			traceReviewSent(ev.Scope, step)
			if withCleanup {
				ev.Cleanup.Sent()
			}
		}
		return true // a torn line still owns stdout
	case "done":
		traceReviewActivity(ctx, ev, step, nil)
		traceReviewDone(ev, step)
	case "skipped":
		traceReviewSkipped(ctx, ev, step)
	case "":
		// Nothing to review in this run: the cleanup request may hold it.
		return cleanupHold(ctx, logger, stdout, ev, true)
	}
	return false
}

func traceReviewSkipped(ctx context.Context, ev StopEvent, step reviewStep) {
	traceReviewActivity(ctx, ev, step, nil)
	lmstrace.Timeline(trace.Record{Provider: ev.Scope.Provider, SessionID: ev.Scope.SessionID, Stage: reviewSkippedStage,
		Outcome: "skipped", Summary: "reason=" + step.reason, Detail: map[string]any{"reason": step.reason, "flagged": len(step.flagged)}})
}

func cleanupText(ev StopEvent) string {
	if ev.Cleanup == nil {
		return ""
	}
	return ev.Cleanup.Text
}

// cleanupHold holds a Stop with storage cleanup's request alone, under the
// review's own rules: once (the request is marked sent), never over another
// Stop hook's hold, and never while the developer's question is open in the
// run. With local constraints on, the request is remembered as the run's
// review text, so a harness that sends it back as a prompt does not start a
// new run with OpenBox's own words.
func cleanupHold(ctx context.Context, logger *log.Logger, stdout io.Writer, ev StopEvent, constraintsOn bool) bool {
	reason := cleanupText(ev)
	if reason == "" || ev.StopHookActive {
		return false
	}
	line, err := json.Marshal(struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}{promptDecisionBlock, reason})
	if err != nil || ev.MaxLineBytes > 0 && len(line)+1 >= ev.MaxLineBytes {
		return false
	}
	if constraintsOn {
		ctx, cancel := context.WithTimeout(ctx, reviewLockWait)
		defer cancel()
		hold := true
		if _, err := constraints.UpdateCtx(ctx, ev.Scope, func(s *constraints.State) error {
			if s.DriftQuestionInRun() || ev.NoNativeAsk && s.OpenAskInRun() {
				hold = false
				return nil
			}
			s.Run.ReviewReason = constraints.TextHash(reason)
			return nil
		}); err != nil {
			logger.Printf("storage cleanup: Stop request skipped: %v", err)
			return false
		}
		if !hold {
			return false
		}
	}
	n, err := stdout.Write(append(line, '\n'))
	if err != nil {
		logger.Printf("storage cleanup: write the Stop request: %v", err)
	}
	if n == 0 {
		return false
	}
	if err == nil {
		cleanupSent(ev)
	}
	return true
}

func cleanupSent(ev StopEvent) {
	ev.Cleanup.Sent()
	lmstrace.Timeline(trace.Record{Provider: ev.Scope.Provider, SessionID: ev.Scope.SessionID, Stage: "storage.cleanup.asked",
		Outcome: "sent", Summary: "asked the agent to remove the files the session created"})
}

func traceReviewActivity(ctx context.Context, ev StopEvent, step reviewStep, application *ApplyResult) {
	if ev.Scope.Validate() != nil {
		return
	}
	r := trace.ActivityRecord("review", "openbox", time.Time{})
	r.Provider, r.SessionID, r.SessionRef = ev.Scope.Provider, ev.Scope.SessionID, "sref1_"+ev.Scope.Key()
	r.Stage, r.Outcome = "activity.review", step.action
	a := TraceActivityFrom(ctx)
	if a.InvocationID != "" {
		r = a.Record(r)
	}
	if application != nil {
		r.Activity.Governance = &trace.GovernanceEvidence{Verdict: "review", Source: "local_constraints", Applied: application.Decision,
			Emitted: application.Emitted || application.BytesWritten > 0, Refused: application.Refused, WriteState: application.WriteState,
			BytesExpected: application.BytesExpected, BytesWritten: application.BytesWritten, EvaluatedSessionRef: "sref1_" + ev.Scope.Key()}
	}
	setLabel(r.Activity, trace.LabelReviewOutcome, step.action)
	setLabel(r.Activity, trace.LabelReviewReason, step.reason)
	setLabel(r.Activity, trace.LabelReviewFlagged, strconv.Itoa(len(step.flagged)))
	capture, err := devconfig.ResolveContentCaptureFor(ev.Scope.Provider)
	content := map[string]trace.ContentField{}
	r.Activity.Content = map[string]trace.ContentAvailability{}
	put := func(name, value string) {
		if value == "" {
			return
		}
		field := trace.CaptureField(value, true, capture && err == nil && ev.CaptureContent)
		content[name], r.Activity.Content[name] = field, field.Availability()
	}
	put("files", jsonList(step.files))
	put("changed", jsonList(step.changed))
	put("statement", RedactWith(ev.Redact, ev.LastAssistantMessage))
	put(trace.ContentQuestion, step.question)
	r.Detail = map[string]any{"reason_code": step.reason, "content": content}
	trace.Emit(r)
}

// jsonList is a non-empty list as a JSON array, or "" for none, which is
// recorded as absent rather than as a null list.
func jsonList(list []string) string {
	if len(list) == 0 {
		return ""
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return ""
	}
	return string(raw)
}

// unsendReview undoes the mark of a review whose line was not written.
func unsendReview(logger *log.Logger, scope constraints.Scope) {
	if _, err := constraints.Update(scope, func(s *constraints.State) error {
		if !s.Run.ReviewDone {
			s.Run.ReviewSent, s.Run.ReviewFiles, s.Run.ReviewReason = false, nil, ""
		}
		return nil
	}); err != nil {
		logger.Printf("local constraints: undo the unsent review: %v", err)
	}
}

// decideReview decides one Stop against the state under the lock and
// records the decision in it. The review is sent at most once per run: the
// Stop after it ends the review, and any later Stop does nothing.
func decideReview(s *constraints.State, stopHookActive, noNativeAsk bool) reviewStep {
	run := &s.Run
	switch {
	case run.ReviewSent && run.ReviewDone:
		return reviewStep{}
	case run.ReviewSent:
		run.ReviewDone = true
		return reviewStep{action: "done", flagged: run.Flagged, files: run.ReviewFiles, changed: run.ReviewChanged}
	case len(run.Flagged) == 0:
		return reviewStep{}
	case s.DriftQuestionInRun():
		// The agent stopped to ask the developer; holding the run would push
		// it past the question. A question left from an earlier run does not
		// hold this one back.
		return reviewStep{action: "skipped", reason: reviewSkipPendingQuestion, flagged: run.Flagged}
	case noNativeAsk && s.OpenAskInRun():
		// The same for a question the agent relays as a deny.
		return reviewStep{action: "skipped", reason: reviewSkipPendingAsk, flagged: run.Flagged}
	case stopHookActive:
		// Another Stop hook already held this run; one hold is enough.
		return reviewStep{action: "skipped", reason: reviewSkipStopHookActive, flagged: run.Flagged}
	}
	run.ReviewSent = true
	run.ReviewFiles = run.FlaggedFiles()
	return reviewStep{action: "sent", state: *s, flagged: run.Flagged, files: run.ReviewFiles}
}

// reviewSummary is what the agent is told: the session goal and active
// constraints (Render, cut to whole lines when long), one line per flagged
// file, kind and rule (at most maxReviewLines, then a count), then what to
// do.
// It is redacted and stays within reviewMaxBytes.
func reviewSummary(s constraints.State) string { return reviewSummaryWithin(s, reviewMaxBytes) }

// reviewSummaryWithin is reviewSummary within budget bytes: the goal block
// is cut first, then flagged lines from the end (counted in the closing
// line); the heading and the instruction always stay whole.
func reviewSummaryWithin(s constraints.State, budget int) string {
	type key struct{ path, kind, rule string }
	seen := map[key]bool{}
	var lines []string
	for _, f := range s.Run.Flagged {
		k := key{f.Path, f.Kind, f.Rule}
		if seen[k] {
			continue
		}
		seen[k] = true
		what := "A change OpenBox could not read"
		if f.Path != "" {
			what = TruncateBytes(f.Path, maxReviewPath)
		}
		reason := strings.TrimSuffix(strings.TrimSpace(f.Reason), ".")
		if reason == "" {
			reason = constraints.SignalReason(constraints.DriftSignal{Kind: f.Kind, Path: f.Path}, nil)
		}
		lines = append(lines, fmt.Sprintf("\n- %s: %s (%s).", what, TruncateBytes(reason, 300), f.Kind))
	}
	tailOf := func(n int) string {
		var b strings.Builder
		b.WriteString(reviewHeading)
		for _, l := range lines[:n] {
			b.WriteString(l)
		}
		if more := len(lines) - n; more > 0 {
			fmt.Fprintf(&b, "\nAnd %d more flagged changes.", more)
		}
		return b.String() + "\n" + ReviewInstruction
	}
	n := min(len(lines), maxReviewLines)
	tail := tailOf(n)
	for n > 0 && len(tail) > budget {
		n--
		tail = tailOf(n)
	}
	text := tail
	if block := fitRender(s, budget-len(tail)-1); block != "" {
		text = block + "\n" + tail
	}
	return RedactText(decision.NewRedactor(), text)
}

// reviewLine is the Stop block, {"decision":"block","reason":...}, which
// Claude Code and Codex both read as "keep going with this reason", and the
// reason it carries. With a line cap (maxLine), the summary is rebuilt
// within a smaller budget until the line, newline included, fits; ok is
// false when even the smallest summary does not.
func reviewLine(logger *log.Logger, s constraints.State, maxLine int) (line []byte, reason string, ok bool) {
	return reviewLineExtra(logger, s, maxLine, "")
}

// reviewLineWith is reviewLine with extra (storage cleanup's request)
// after the review; when the line does not fit with it, it is the review
// alone, and withExtra says which.
func reviewLineWith(logger *log.Logger, s constraints.State, maxLine int, extra string) (line []byte, reason string, withExtra, ok bool) {
	if extra != "" {
		if line, reason, ok = reviewLineExtra(logger, s, maxLine, extra); ok {
			return line, reason, true, true
		}
	}
	line, reason, ok = reviewLineExtra(logger, s, maxLine, "")
	return line, reason, false, ok
}

func reviewLineExtra(logger *log.Logger, s constraints.State, maxLine int, extra string) (line []byte, reason string, ok bool) {
	for budget := reviewMaxBytes; ; budget = budget * 3 / 4 {
		reason = reviewSummaryWithin(s, budget)
		if extra != "" {
			reason += "\n\n" + extra
		}
		var err error
		line, err = json.Marshal(struct {
			Decision string `json:"decision"`
			Reason   string `json:"reason"`
		}{promptDecisionBlock, reason})
		if err != nil {
			logger.Printf("local constraints: end-of-run review: %v", err)
			return nil, "", false
		}
		if maxLine <= 0 || len(line)+1 < maxLine || budget < len(ReviewInstruction) {
			break
		}
	}
	if maxLine > 0 && len(line)+1 >= maxLine {
		logger.Printf("local constraints: end-of-run review does not fit the %d-byte output cap", maxLine)
		return nil, "", false
	}
	return line, reason, true
}

// traceReviewSent puts the review the agent was sent on the timeline: its
// flagged files (paths only).
func traceReviewSent(scope constraints.Scope, step reviewStep) {
	parts := slices.Clone(step.files)
	if unread := len(step.flagged) - countWithPath(step.flagged); unread > 0 {
		parts = append(parts, fmt.Sprintf("%d change(s) OpenBox could not read", unread))
	}
	summary := strings.Join(parts, ", ")
	var flagged []map[string]string
	for _, f := range step.flagged {
		flagged = append(flagged, map[string]string{"path": f.Path, "kind": f.Kind, "reason": f.Reason})
	}
	lmstrace.Timeline(trace.Record{Provider: scope.Provider, SessionID: scope.SessionID, Stage: reviewSentStage, Outcome: "sent",
		Summary: summary, Detail: map[string]any{"files": step.files, "flagged": flagged}})
}

func countWithPath(fs []constraints.FlaggedChange) int {
	n := 0
	for _, f := range fs {
		if f.Path != "" {
			n++
		}
	}
	return n
}

// traceReviewDone puts the end of the review on the timeline: the files
// the agent changed during it and, only with content capture on, its
// closing statement, redacted.
func traceReviewDone(ev StopEvent, step reviewStep) {
	summary := "No files changed during the review"
	if len(step.changed) > 0 {
		summary = "Changed during the review: " + strings.Join(step.changed, ", ")
	}
	detail := map[string]any{"files": step.files, "changed": step.changed}
	if msg := strings.TrimSpace(ev.LastAssistantMessage); ev.CaptureContent && msg != "" {
		if ev.Redact != nil {
			msg = ev.Redact(msg)
		}
		detail["statement"] = trace.Body(RedactText(decision.NewRedactor(), TruncateBytes(msg, maxStatementBytes)))
	}
	lmstrace.Timeline(trace.Record{Provider: ev.Scope.Provider, SessionID: ev.Scope.SessionID, Stage: reviewDoneStage, Outcome: "done",
		Summary: summary, Detail: detail})
}

// QueueReviewAdvisory leaves the completed turn alone. If the harness
// makes another model-facing hook request, it receives the pending review.
func QueueReviewAdvisory(logger *log.Logger, scope constraints.Scope, nativeSession string) {
	s, err := constraints.Load(scope)
	if err != nil || len(s.Run.Flagged) == 0 || s.Run.ReviewSent {
		return
	}
	why := strings.Replace(reviewSummaryWithin(s, 3200), reviewHeading, "OpenBox flagged these changes in the previous turn:", 1)
	why = strings.TrimSuffix(why, "\n"+ReviewInstruction)
	note, _ := DeliverNotices(true, "", "", []AgentNotice{findingNotice("goal", "goal-review", "changes from the previous turn", why,
		"Verify the flagged changes against the applicable goal and rules. Correct only changes you can confirm need remediation.")})
	queueWarnings(logger, scope.Provider, nativeSession, note)
}
