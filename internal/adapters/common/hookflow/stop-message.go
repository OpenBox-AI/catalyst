package hookflow

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lmstrace"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// With guided routing, the agent's Stop gets one message. Its parts are always
// in this order:
//
//  1. The rule handoff holds the Stop, once for each correction, also over
//     another hook's hold.
//  2. The cleanup request holds the Stop once. In Personal mode it only
//     informs.
//  3. The question list holds the Stop until each question was shown once.
//     It also holds to report a question that closed with no answer, or an
//     action that got no question. It holds over another hook's hold, because
//     each question can do so only once.
//  4. The review of the flagged changes holds the Stop once for each run. In
//     Personal mode it only informs.
//  5. The drift line only informs.
//
// A part that only informs is added when another part holds the Stop.
// Otherwise the review and the cleanup go to the agent's next hook, as they do
// without guided routing. An open question does not skip the review. Every part
// comes from the saved state, under one lock, so the time for the whole message
// has one limit.

const (
	// stopBudget is how long after the hook starts the message is written. The
	// providers stop the hook after five seconds.
	stopBudget = 4 * time.Second
	// stopReserve is kept after the handoff check to build and save the message.
	stopReserve = 500 * time.Millisecond
	// stopLeast is the least time that is worth starting with.
	stopLeast = 200 * time.Millisecond
	// stopUndo bounds the undo of a message that was not written.
	stopUndo = 400 * time.Millisecond
	// stopLeastBytes is the smallest limit the message is built for.
	stopLeastBytes = 700
)

var errStopTooLarge = errors.New("the Stop message does not fit the provider's limit")

const (
	stopIntro         = "OpenBox has one message with several parts. Do them in this order before you hand back, and show the developer the waiting questions in your final message."
	stopIntroNoAsk    = "OpenBox has one message with several parts. Do them in this order before you hand back."
	questionsHeading  = "OpenBox: these held actions wait for the developer. In your final message, show the developer every question below with its label, the exact command or edit that it is about, and both replies, then stop. Leave out secret values. Never answer for them. Keep the actions blocked: no answer is never an approval."
	questionsShown    = "Also still waiting, and shown before: "
	questionsUnasked  = "At least one more action was blocked without a question, because %d questions were already waiting. Try it again after the developer answers, if you still need it."
	questionsClosed   = "Tell the developer that the goal changed, so these questions closed with nothing approved: "
	questionsSwitched = "Tell the developer that the setting \"Let my agent decide\" changed, so these questions closed with nothing approved: "
	questionsClosing  = ". Catalyst asks again only if the action is attempted again."
	questionsMore     = "%d more waiting questions are not shown here. Tell the developer the number. Those actions stay blocked, and OpenBox lists the questions the next time you stop."
	questionsMoreSeen = "%d more waiting questions are not shown here. Tell the developer the number. Those actions stay blocked. The questions are earlier in this chat."
	reviewLate        = "OpenBox had no time to list %d flagged changes. Check your changes against the goal and the rules before you hand back."
)

// questionWidth is the most bytes of the effect of a question and of its
// command or edit.
type questionWidth struct{ effect, act int }

// questionWidths are the lengths that are tried, in this order. The command or
// edit gets shorter first, then the effect, and both before another part does.
var questionWidths = []questionWidth{{240, constraints.MaxCatalystAct}, {240, 60}, {240, 30}, {140, 30}, {70, 30}, {70, 0}}

// stopParts is what the message is made from.
type stopParts struct {
	handoff   string
	cleanup   string
	questions constraints.CatalystStopList
	review    *constraints.State // set when the review is part of the message
	late      int                // flagged changes left out for lack of time
	drift     string
}

// ReturnsStopText reports a prompt that is the Stop message of this run, sent
// back by the tool. The developer did not write it, and it can name a held
// command, so it is not recorded as a prompt.
func ReturnsStopText(scope constraints.Scope, prompt string) bool {
	if !devconfig.GuidedRouting() || scope.SessionID == "" || strings.TrimSpace(prompt) == "" {
		return false
	}
	s, err := constraints.Load(scope)
	return err == nil && constraints.IsReviewText(s, prompt)
}

// stopText is one built message. listed counts the waiting questions it shows.
type stopText struct {
	reason      string
	review      string
	listed      int
	withCleanup bool
}

// build writes the parts within limit bytes. When not everything fits, the
// space goes to the question list, the rule handoff, the flagged changes, the
// cleanup request, the drift line and the goal block, in that order. Each of
// the first three always keeps its instruction and its count.
func (p stopParts) build(limit int) stopText {
	handoffLeast := shortenLines(p.handoff, 0)
	late, flagged := "", constraints.State{}
	if p.late > 0 {
		late = fmt.Sprintf(reviewLate, p.late)
	}
	review, reviewLeast := "", ""
	if p.review != nil {
		flagged.Run = p.review.Run
		review, reviewLeast = reviewSummaryWithin(flagged, reviewMaxBytes), reviewSummaryWithin(flagged, 0)
	}
	drift := oneStopLine(p.drift, 240)
	const gap = len("\n\n")
	size := func(parts ...string) int {
		n := 0
		for _, part := range parts {
			if part != "" {
				n += len(part) + gap
			}
		}
		return n
	}
	room := limit - len(stopIntro)
	out := stopText{}
	questions, listed := questionText(p.questions, room-size(p.handoff, p.cleanup, late, review, drift), room-size(handoffLeast, late, reviewLeast))
	out.listed = listed
	room -= size(questions, late)
	handoff := shortenLines(p.handoff, room-size(reviewLeast)-gap)
	room -= size(handoff)
	if p.review != nil {
		review = reviewSummaryWithin(flagged, room-gap)
		room -= size(review)
	}
	cleanup := shortenList(p.cleanup, room-gap)
	room -= size(cleanup)
	if size(drift) > room {
		drift = ""
	}
	room -= size(drift)
	if p.review != nil && room > 0 {
		review = reviewSummaryWithin(*p.review, min(len(review)+room, reviewMaxBytes))
	}
	out.review, out.withCleanup = review, cleanup != ""
	var parts []string
	for _, part := range []string{handoff, cleanup, questions, review, late, drift} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	if len(parts) > 1 {
		intro := stopIntroNoAsk
		if listed > 0 {
			intro = stopIntro
		}
		parts = append([]string{intro}, parts...)
	}
	out.reason = strings.Join(parts, "\n\n")
	return out
}

// line is the Stop block within both of the provider's limits: maxReason for
// the reason itself and maxLine for the written line. Zero means no limit.
func (p stopParts) line(maxReason, maxLine int) ([]byte, stopText, error) {
	if maxReason <= 0 {
		maxReason = reviewMaxBytes
	}
	for limit := maxReason; limit >= stopLeastBytes; limit = limit * 3 / 4 {
		text := p.build(limit)
		line := marshalContextJSON(struct {
			Decision string `json:"decision"`
			Reason   string `json:"reason"`
		}{promptDecisionBlock, text.reason})
		if len(line) > 0 && len(text.reason) <= maxReason && (maxLine <= 0 || len(line)+1 < maxLine) {
			return append(line, '\n'), text, nil
		}
	}
	return nil, stopText{}, errStopTooLarge
}

// questionText is the question list, and how many of the waiting questions it
// shows. It first makes the effects shorter to stay within want bytes. Only
// when the shortest ones do not fit most bytes does it leave questions out,
// and then it says how many.
func questionText(l constraints.CatalystStopList, want, most int) (string, int) {
	if len(l.Waiting) == 0 && !l.Due() {
		return "", 0
	}
	var tail []string
	if len(l.Shown) > 0 {
		var labels []string
		for _, q := range l.Shown {
			labels = append(labels, q.Label())
		}
		tail = append(tail, questionsShown+strings.Join(labels, ", ")+".")
	}
	if l.Unasked {
		tail = append(tail, fmt.Sprintf(questionsUnasked, constraints.MaxCatalystQuestions))
	}
	var goal, setting []string
	for _, c := range l.Closed {
		text := c.Label()
		if len(l.Closed) <= 4 {
			what := strings.TrimSuffix(questionEffect(c.Summary, c.Reason, 70), ".")
			text += " (" + strings.TrimSuffix(what, recommendedAnswer) + questionAct(": ", c.Act, 60, "") + ")"
		}
		if c.Setting {
			setting = append(setting, text)
		} else {
			goal = append(goal, text)
		}
	}
	if l.ClosedMore > 0 && len(goal) > 0 {
		goal = append(goal, "and "+strconv.Itoa(l.ClosedMore)+" earlier ones")
	} else if l.ClosedMore > 0 {
		setting = append(setting, "and "+strconv.Itoa(l.ClosedMore)+" earlier ones")
	}
	if len(goal) > 0 {
		tail = append(tail, questionsClosed+strings.Join(goal, ", ")+questionsClosing)
	}
	if len(setting) > 0 {
		tail = append(tail, questionsSwitched+strings.Join(setting, ", ")+questionsClosing)
	}
	render := func(width questionWidth, n int) string {
		var lines []string
		if n > 0 {
			lines = append(lines, questionsHeading)
		}
		for _, q := range l.Waiting[:n] {
			lines = append(lines, questionLine(q, width))
		}
		if more := len(l.Waiting) - n; more > 0 {
			text := questionsMoreSeen
			for _, q := range l.Waiting[n:] {
				if q.ListedAt.IsZero() {
					text = questionsMore
				}
			}
			lines = append(lines, fmt.Sprintf(text, more))
		}
		return strings.Join(append(lines, tail...), "\n")
	}
	all := len(l.Waiting)
	for _, width := range questionWidths {
		if text := render(width, all); len(text) <= want {
			return text, all
		}
	}
	least := questionWidths[len(questionWidths)-1]
	for n := all; ; n-- {
		if text := render(least, n); len(text) <= most || n == 0 {
			return text, n
		}
	}
}

// questionLine is one question: its label, what is held and how to answer.
func questionLine(q constraints.CatalystQuestion, width questionWidth) string {
	label := q.Label()
	text := "- " + label + ": " + questionEffect(q.Summary, q.Reason, width.effect) + questionAct(" It is ", q.Act, width.act, ".") + " Reply \"" + label + ": Allow once\" or \"" + label + ": No\"."
	if q.Bypass != "" {
		text += " Allow once bypasses " + strings.TrimSuffix(oneStopLine(q.Protection, 60), ".") + ", so the developer also confirms it in " + catalystConfirmPlace() + "."
	}
	return text
}

// questionAct is the saved command or edit in backquotes between before and
// after. When there is no space for it, the text says that it is not shown.
func questionAct(before, act string, width int, after string) string {
	if act == "" {
		return ""
	}
	act = cutMiddle(strings.ReplaceAll(oneStopLine(act, 0), "`", "'"), width)
	if act == "" {
		return questionActLeftOut
	}
	return before + "`" + act + "`" + after
}

const (
	questionActLeftOut = " The command or edit is not shown here."
	// questionReasonLeast is the space that the fixed reason of a question
	// always gets, so that it is never cut.
	questionReasonLeast = 150
)

// questionEffect is a saved question as one sentence of about width bytes. The
// summary is already redacted. Quotes are changed, so that nothing in it looks
// like a reply form. reason is the fixed text that says why. It and the
// recommended answer always come first, and the folder is left out when the
// whole question does not fit.
func questionEffect(summary, reason string, width int) string {
	text := oneStopLine(summary, 0)
	if reason != "" {
		if len(text) > width {
			text = strings.TrimSuffix(oneStopLine(reason, max(width-len(recommendedAnswer)-1, questionReasonLeast)), ".") + recommendedAnswer
		}
		return strings.TrimSuffix(text, ".") + "."
	}
	// The question comes from an earlier version, or has no route. The folder
	// is in the middle of its text, so the last " because " starts the reason.
	if at := strings.LastIndex(text, " because "); at >= 0 && strings.Contains(text[at:], recommendedAnswer) {
		if len(text) > width {
			what, _, _ := strings.Cut(text[:at], " in ")
			why, _, _ := strings.Cut(text[at:], recommendedAnswer)
			text = oneStopLine(what+why, max(width-len(recommendedAnswer)-1, questionReasonLeast)) + recommendedAnswer
		}
		return strings.TrimSuffix(text, ".") + "."
	}
	if what, why, ok := strings.Cut(text, ". "); ok {
		why, _, _ = strings.Cut(why, ". ")
		if width < questionWidths[0].effect {
			what, _, _ = strings.Cut(what, " in ")
		}
		text = what + ": " + why
	}
	if text == "" {
		text = "Catalyst paused an action"
	}
	return strings.TrimSuffix(oneStopLine(text, width), ".") + "."
}

// oneStopLine is s on one line, cut to width bytes when width is not zero.
func oneStopLine(s string, width int) string {
	s = strings.ReplaceAll(strings.Join(strings.Fields(s), " "), "\"", "'")
	if width > 0 && len(s) > width {
		s = strings.TrimSpace(TruncateBytes(s, width-len("…"))) + "…"
	}
	return s
}

// shortenLines keeps the first line of a handoff and as many more as fit room
// bytes, and then says where the rest is.
func shortenLines(text string, room int) string {
	if len(text) <= room || text == "" {
		return text
	}
	lines := strings.Split(text, "\n")
	out := lines[0]
	for _, line := range lines[1:] {
		if len(out)+len(line)+len(handoffRest)+2 > room {
			break
		}
		out += "\n" + line
	}
	return out + "\n" + handoffRest
}

// shortenList leaves out the last "- " lines of text until it fits room bytes
// and counts them. Text that still does not fit is left out whole.
func shortenList(text string, room int) string {
	if len(text) <= room {
		return text
	}
	lines := strings.Split(text, "\n")
	last := -1
	for i, line := range lines {
		if strings.HasPrefix(line, "- ") {
			last = i
		}
	}
	for dropped := 1; last >= 0 && strings.HasPrefix(lines[last], "- "); dropped++ {
		lines = append(lines[:last], lines[last+1:]...)
		last--
		if last < 0 || !strings.HasPrefix(lines[last], "- ") {
			return "" // no file is named any more
		}
		short := strings.Join(lines[:last+1], "\n") + fmt.Sprintf("\n- and %d more", dropped) + "\n" + strings.Join(lines[last+1:], "\n")
		if len(short) <= room {
			return short
		}
	}
	return ""
}

// StopMessage is the one answer to the main agent's Stop with guided routing.
// It reports whether it wrote the hook's one line. It ends by stopBudget after
// the hook started. When the state is locked or unreadable for that long, it
// changes nothing: the actions stay blocked, and the next Stop shows the same
// questions.
func StopMessage(ctx context.Context, logger *log.Logger, stdout io.Writer, ev StopEvent) (wrote bool) {
	if ev.Hook != "Stop" || ev.Scope.SessionID == "" {
		return false
	}
	withCleanup := false
	deadline := ev.Start.Add(stopBudget)
	if ev.Start.IsZero() {
		deadline = time.Now().Add(stopBudget)
	}
	if ev.Personal {
		defer func() {
			if time.Until(deadline) < stopLeast {
				return
			}
			if localConstraintsOn() {
				QueueReviewAdvisory(logger, ev.Scope, ev.NativeSession)
			}
			if !withCleanup {
				queueCleanupAdvisory(logger, ev.Scope.Provider, ev.NativeSession, ev.Cleanup)
			}
		}()
	}
	if !localConstraintsOn() {
		return !ev.Personal && cleanupHold(ctx, logger, stdout, ev, false)
	}
	constraints.SetLogger(logger)
	handoff := proposesHandoff(ev.LastAssistantMessage)
	cleanup := cleanupText(ev)
	before, loadErr := constraints.Load(ev.Scope)
	if loadErr == nil && !handoff && !before.Run.ReviewSent && (ev.Personal || cleanup == "" && len(before.Run.Flagged) == 0) &&
		len(before.CatalystChat.Questions) == 0 && len(before.CatalystChat.Closed) == 0 && !before.CatalystChat.Unasked {
		return false
	}
	late := func(why string) {
		if loadErr == nil && len(before.Run.Flagged) > 0 && !before.Run.ReviewSent {
			traceReviewSkipped(ctx, ev, reviewStep{action: "skipped", reason: why, flagged: before.Run.Flagged})
		}
	}
	if time.Until(deadline) < stopLeast {
		logger.Printf("stop message: no time left in this hook")
		late(reviewSkipNoTime)
		return false
	}
	// A setting that cannot be read is taken as its default: the developer
	// decides.
	autonomous, err := reviewPreference()
	settingKnown := err == nil
	autonomous = autonomous && settingKnown

	var (
		rule   handoffStep
		review reviewStep
		parts  stopParts
		text   stopText
		line   []byte
		// wouldDrift is set when the silent check has a line that it leaves out.
		sequences, wouldDrift = devconfig.GuidedSequences(), false
	)
	lctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	_, err = constraints.UpdateCtx(lctx, ev.Scope, func(s *constraints.State) error {
		rule, review, parts, line = handoffStep{}, reviewStep{}, stopParts{}, nil
		if handoff {
			hctx, done := context.WithDeadline(lctx, deadline.Add(-stopReserve))
			rule = decideHandoff(hctx, s, ev)
			done()
			parts.handoff = shortHandoff(rule.reason)
		}
		if settingKnown {
			constraints.ClearCatalystChat(s, autonomous)
		}
		parts.questions = constraints.CatalystQuestionsForStop(s, autonomous, time.Now())
		held := parts.handoff != "" || parts.questions.Due()
		switch {
		case time.Until(deadline) < stopLeast:
			if n := len(s.Run.Flagged); n > 0 && !s.Run.ReviewSent {
				review, parts.late = reviewStep{action: "skipped", reason: reviewSkipNoTime, flagged: s.Run.Flagged}, n
			}
		case !ev.Personal || held || s.Run.ReviewSent:
			review = decideReview(s, ev.StopHookActive, ev.NoNativeAsk)
		}
		if review.action == "sent" {
			held, parts.review = true, &review.state
		}
		// The request follows the review's rules, as it does without guided
		// routing.
		if (review.action == "" || review.action == "sent") && !ev.StopHookActive && (held || !ev.Personal) &&
			!s.DriftQuestionInRun() && !(ev.NoNativeAsk && s.OpenAskInRun()) {
			parts.cleanup = cleanup
			held = held || cleanup != ""
		}
		if !held {
			return nil
		}
		if sequences == devconfig.SequencesOn {
			parts.drift = stopDriftLine(*s)
		}
		wouldDrift = sequences == devconfig.SequencesSilent && stopDriftLine(*s) != ""
		var err error
		if line, text, err = parts.line(ev.MaxReasonBytes, ev.MaxLineBytes); err != nil {
			return err
		}
		constraints.MarkCatalystListed(s, parts.questions, text.listed, time.Now())
		// The agent may send the message back as a prompt. That is this run
		// going on, not a new prompt of the developer's.
		s.Run.ReviewReason = constraints.TextHash(text.reason)
		return nil
	})
	if err != nil {
		logger.Printf("stop message: nothing was saved: %v", err)
		late(reviewSkipStateError)
		return handoff && writeHandoffFailure(stdout, ev)
	}
	if line == nil {
		if rule.event != "" {
			TraceRuleReview(ev.Scope, rule.event, rule.reference)
		}
		traceReviewEnd(ctx, ev, review)
		return false
	}
	n, err := stdout.Write(line)
	if err != nil {
		logger.Printf("stop message: write: %v", err)
	}
	if review.action == "sent" {
		review.question = text.review
		application := ApplyResult{Decision: "block", Refused: true, Emitted: err == nil}
		application.WriteState, application.BytesExpected, application.BytesWritten = applicationWrite(len(line), n, err)
		traceReviewActivity(ctx, ev, review, &application)
	}
	if err != nil || n != len(line) {
		undoStopMessage(ctx, logger, ev, rule, review, parts, text)
		return n > 0 // a torn line still owns stdout
	}
	if rule.event != "" {
		TraceRuleReview(ev.Scope, rule.event, rule.reference)
	}
	if review.action == "sent" {
		traceReviewSent(ev.Scope, review)
	} else {
		traceReviewEnd(ctx, ev, review)
	}
	if text.withCleanup {
		withCleanup = true
		cleanupSent(ev)
	}
	traceQuestionsListed(ev.Scope, parts.questions, text.listed)
	if parts.drift != "" || wouldDrift {
		trace.Emit(trace.Record{Provider: ev.Scope.Provider, SessionID: ev.Scope.SessionID, Stage: stageSequence, Outcome: "stop_line",
			Detail: map[string]any{"mode": sequences, "pattern": sequenceDrift}})
	}
	return true
}

// traceReviewEnd records a review that ended or was left out at this Stop.
func traceReviewEnd(ctx context.Context, ev StopEvent, step reviewStep) {
	switch step.action {
	case "done":
		traceReviewActivity(ctx, ev, step, nil)
		traceReviewDone(ev, step)
	case "skipped":
		traceReviewSkipped(ctx, ev, step)
	}
}

// undoStopMessage takes back what a message that was not delivered recorded, so
// the next Stop carries the same parts.
func undoStopMessage(ctx context.Context, logger *log.Logger, ev StopEvent, rule handoffStep, review reviewStep, parts stopParts, text stopText) {
	ctx, cancel := context.WithTimeout(ctx, stopUndo)
	defer cancel()
	if _, err := constraints.UpdateCtx(ctx, ev.Scope, func(s *constraints.State) error {
		if rule.reason != "" {
			undoHandoff(s, rule.reference)
		}
		if review.action == "sent" && !s.Run.ReviewDone {
			s.Run.ReviewSent, s.Run.ReviewFiles = false, nil
		}
		if s.Run.ReviewReason == constraints.TextHash(text.reason) {
			s.Run.ReviewReason = ""
		}
		constraints.UnmarkCatalystListed(s, parts.questions, text.listed)
		return nil
	}); err != nil {
		logger.Printf("stop message: undo: %v", err)
	}
}

// traceQuestionsListed records how many questions the developer was shown. It
// has only numbers and labels.
func traceQuestionsListed(scope constraints.Scope, l constraints.CatalystStopList, listed int) {
	if len(l.Waiting) == 0 && !l.Due() {
		return
	}
	labels := []string{}
	for _, q := range l.Waiting[:listed] {
		labels = append(labels, q.Label())
	}
	lmstrace.Timeline(trace.Record{Provider: scope.Provider, SessionID: scope.SessionID, Stage: "catalyst.questions.listed", Outcome: "sent",
		Detail: map[string]any{"action_labels": labels, "not_shown": len(l.Waiting) - listed, "shown_before": len(l.Shown),
			"closed": len(l.Closed) + l.ClosedMore, "unasked": l.Unasked}})
}
