package hookflow

import (
	"context"
	"errors"
	"io"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

var (
	// catalystLabelReply is the explicit answer, which always works and is
	// the only form that releases a hard block.
	catalystLabelReply = regexp.MustCompile(`(?i)^action ([1-9][0-9]{0,18}):\s*(allow once|no)[.!]?$`)
	// catalystWrongReply is the label form: the developer says the hold
	// itself was mistaken. It records a label, never an answer
	// (labelCatalystWrong), and only in this exact form.
	catalystWrongReply = regexp.MustCompile(`(?i)^action ([1-9][0-9]{0,18}):\s*wrong[.!]?$`)
	// A bare answer, matched on the whole trimmed reply, answers the one
	// question open in this run.
	catalystBareOnce = regexp.MustCompile(`(?i)^(?:approve|approved|accept|accepted|confirm|confirmed|yes|allow|allow once|go ahead)[.!]?$`)
	catalystBareNo   = regexp.MustCompile(`(?i)^(?:reject|rejected|deny|denied|no|stop|decline|declined)[.!]?$`)
)

var (
	// catalystAnyLabel is a label anywhere in a message; a message with two
	// or more is read by catalystSeveralLabels.
	catalystAnyLabel = regexp.MustCompile(`(?i)\baction ([1-9][0-9]{0,18}):\s*(allow once|no|wrong)\b`)
	// catalystLabelGap and catalystLabelEnd are all that may stand between
	// two labels and after the last one.
	catalystLabelGap = regexp.MustCompile(`(?i)^[.!]?(?:\s*[,;]\s*(?:and\s+)?|\s+and\s+|[ \t\r]*\n\s*(?:and\s+)?)$`)
	catalystLabelEnd = regexp.MustCompile(`^[.!]?\s*$`)
)

// catalystReplyRequest is one parsed answer to one question.
type catalystReplyRequest struct {
	id       string
	form     string
	explicit bool
	event    string
}

// resolveCatalystReply reads the developer's prompt as an answer to an open
// Catalyst chat question. It reports whether the prompt was consumed as an
// answer, in which case it wrote this run's one stdout line. A prompt that
// answers nothing is left to the drift questions and the goal memory.
//
// Only a prompt the adapter marks typed and trusted, from the main session,
// with the provider's event ID, can record an answer: the caller passes
// trusted, and the provider's event ID binds a redelivered prompt to the
// answer it already gave. An explicit Allow once for a hold that bypasses a
// protection records nothing here: it is handed to the out-of-band
// confirmation (answerCatalyst).
func resolveCatalystReply(ctx context.Context, stdout io.Writer, logger *log.Logger, scope constraints.Scope, eventID, prompt string, trusted bool, client *lms.Client) bool {
	if scope.SessionID == "" {
		return false
	}
	state, err := constraints.Load(scope)
	if err != nil {
		return false
	}
	if gone := catalystGoneLabels(state, prompt); gone != "" {
		line := "OpenBox: " + gone + " no longer waiting for an answer: it was settled, it expired, or its goal changed. Nothing was approved or declined. " +
			"If the action is still needed, try it again, and Catalyst checks it again."
		if err := WriteContext(stdout, "UserPromptSubmit", line, line); err != nil {
			logger.Printf("openbox catalyst reply: %v", err)
		}
		return true
	}
	open := constraints.OpenCatalystQuestions(state)
	wrongSequence, wrong := catalystWrongLabel(state, prompt)
	if len(open) == 0 && len(state.CatalystChat.Receipts) == 0 && !wrong {
		return false
	}
	untrusted := !trusted || eventID == ""
	// Every prompt of the developer's that reaches here while a question is
	// open is counted, answer or not and whatever its length: a reply that
	// names no action answers only a question asked after the previous
	// prompt (CatalystBareAnswerable). A prompt that may not be the
	// developer's (untrusted: a nested or unattended run, a delivered
	// message) answers nothing and is not counted, so it cannot use up the
	// developer's plain reply. state stays as it was before this prompt.
	stamped := true
	if len(open) > 0 && !untrusted {
		stamped = markCatalystPrompt(ctx, logger, scope)
	}
	if len(prompt) > 32768 {
		return false
	}
	write := func(message string) bool {
		if err := WriteContext(stdout, "UserPromptSubmit", message, message); err != nil {
			logger.Printf("openbox catalyst reply: %v", err)
		}
		return true
	}
	notVerified := "OpenBox: this provider did not supply a verified developer origin and turn identity for the reply. The held action stays blocked; nothing was approved." +
		unattendedReplyNote(ctx) + " Do not claim an approval was recorded."
	// A prompt that could not be counted is recorded with the answer it
	// gives, if any; a plain reply after it cannot be told from a reply to
	// something else, so it answers nothing (notCounted).
	promptAt := time.Time{}
	if !stamped {
		promptAt = time.Now()
	}
	answer := func(requests []catalystReplyRequest) bool {
		return write(answerCatalyst(ctx, logger, scope, prompt, requests, promptAt))
	}
	// A trusted prompt consumed without recording an answer is not an
	// answer. When it could not be counted, it starts the developer's next
	// run instead, as a prompt that answers nothing does
	// (markCatalystPrompt): either way a later plain reply cannot be taken
	// as the first reply to a question asked before it.
	notAnswer := func(message string) bool {
		if !stamped {
			rctx, cancel := context.WithTimeout(ctx, catalystPromptStampWait)
			promptRunCtx(rctx, logger, GoalEvent{Scope: scope, Prompt: prompt})
			cancel()
		}
		return write(message)
	}

	// A question tool's answers, bound when the question was asked.
	if strings.HasPrefix(strings.TrimSpace(prompt), dialogReplyOpen) {
		requests, mine, err := catalystDialogRequests(scope, state, prompt, eventID)
		switch {
		case !mine:
			return false
		case err != nil:
			return write("OpenBox could not verify that chat answer. Nothing was approved. " + err.Error() + catalystOpenChoices(state))
		case untrusted:
			return write(notVerified)
		}
		return answer(requests)
	}

	// "Action N: Wrong" is a label, not an answer: it leaves the question
	// and any answer as they are, and releases nothing.
	if wrong {
		if untrusted {
			return write("OpenBox: this provider did not supply a verified developer origin and turn identity for the reply. Nothing was recorded; the held action stays blocked." +
				unattendedReplyNote(ctx) + " Do not claim the label was recorded.")
		}
		line, recorded := labelCatalystWrong(ctx, scope, wrongSequence, eventID, promptAt)
		if !recorded {
			return notAnswer(line)
		}
		return write(line)
	}

	text := strings.Join(strings.Fields(prompt), " ")
	if m := catalystLabelReply.FindStringSubmatch(text); m != nil {
		sequence, _ := strconv.ParseUint(m[1], 10, 64)
		form := constraints.CatalystDecline
		if strings.EqualFold(m[2], "allow once") {
			form = constraints.CatalystOnce
		}
		i := slices.IndexFunc(open, func(q constraints.CatalystQuestion) bool { return q.Sequence == sequence })
		if i < 0 {
			r, answered := constraints.CatalystReceiptForSequence(state, sequence)
			if !answered {
				return false // a drift question, or no action at all
			}
			if untrusted {
				return write(notVerified)
			}
			return answer([]catalystReplyRequest{{id: r.QuestionID, form: form, explicit: true, event: eventID}})
		}
		if untrusted {
			return write(notVerified)
		}
		return answer([]catalystReplyRequest{{id: open[i].ID, form: form, explicit: true, event: eventID}})
	}

	if requests, problem, several := catalystSeveralLabels(state, prompt, eventID); several {
		switch {
		case untrusted:
			return write(notVerified)
		case problem != "":
			return notAnswer("OpenBox took none of the answers in that message: " + problem + " Nothing was approved or declined. " +
				"Several held actions can be answered in one message that holds only their labels, separated by commas or new lines." + catalystOpenChoices(state))
		}
		return answer(requests)
	}

	inRun := constraints.InRunCatalystQuestions(state)
	if len(inRun) == 0 {
		return false
	}
	driftInRun := constraints.InRunDriftQuestions(state)
	bareOnce, bareNo := catalystBareOnce.MatchString(text), catalystBareNo.MatchString(text)
	if bareOnce || bareNo {
		if untrusted {
			return write(notVerified)
		}
		if len(inRun)+len(driftInRun) > 1 {
			return notAnswer(catalystAmbiguous(inRun, len(driftInRun)))
		}
		if !stamped || !constraints.CatalystBareAnswerable(state, inRun[0]) {
			return notAnswer(catalystNotBareAnswer(inRun[0]))
		}
		form := constraints.CatalystOnce
		if bareNo {
			form = constraints.CatalystDecline
		}
		return answer([]catalystReplyRequest{{id: inRun[0].ID, form: form, event: eventID}})
	}
	// Any other wording: the natural-language interpreter picks the question
	// and the answer, among this run's questions only. A reply that may not be
	// the developer's is never read for what it says. A drift question open
	// in this run leaves the reply to the drift path.
	if untrusted {
		return write(notVerified)
	}
	if len(driftInRun) > 0 || len(text) > 4096 {
		return false
	}
	redactor := decision.NewRedactor()
	interpreted, err := interpretDriftReply(ctx, client, state, catalystInterpreterQuestions(inRun), RedactText(redactor, prompt))
	if err != nil {
		return notAnswer("OpenBox could not interpret that answer. Nothing was approved. The explicit chat choices work without the model." + catalystOpenChoices(state))
	}
	form := ""
	switch interpreted.Decision {
	case "unrelated":
		return false
	case constraints.DriftAckWrong:
		// A reply read as "the hold is wrong" is neither answer, and the
		// label is taken only in its exact form.
		q := inRun[len(inRun)-1]
		if i := slices.IndexFunc(inRun, func(q constraints.CatalystQuestion) bool { return q.ID == interpreted.QuestionID }); i >= 0 {
			q = inRun[i]
		}
		return notAnswer("OpenBox did not take that reply as an answer. Nothing was approved or recorded. To note that the hold itself is mistaken, the developer replies \"" +
			q.Label() + ": Wrong\", which releases nothing; the held action still needs \"" + q.Label() + ": Allow once\" or \"" + q.Label() + ": No\".")
	case constraints.DriftAckOnce:
		form = constraints.CatalystOnce
	case constraints.DriftAckDecline:
		form = constraints.CatalystDecline
	}
	// The interpreted reply names no action either, so it answers only one
	// of this run's questions, and only as a plain reply may.
	if i := slices.IndexFunc(inRun, func(q constraints.CatalystQuestion) bool { return q.ID == interpreted.QuestionID }); form != "" && i >= 0 {
		if !stamped || !constraints.CatalystBareAnswerable(state, inRun[i]) {
			return notAnswer(catalystNotBareAnswer(inRun[i]))
		}
		return answer([]catalystReplyRequest{{id: inRun[i].ID, form: form, event: eventID}})
	}
	return notAnswer("OpenBox needs a clear answer for the held action: Allow once or No. Nothing was approved." + catalystOpenChoices(state))
}

// catalystSeveralLabels reads a message that answers several held actions by
// their labels. It is taken whole or not at all: problem says why none of it
// was taken. several is false for a message with fewer than two labels, or
// one whose labels all belong to other questions.
func catalystSeveralLabels(state constraints.State, prompt, eventID string) (requests []catalystReplyRequest, problem string, several bool) {
	if len(prompt) > 4096 {
		return nil, "", false
	}
	labels := catalystAnyLabel.FindAllStringSubmatchIndex(prompt, -1)
	if len(labels) < 2 {
		return nil, "", false
	}
	open := constraints.OpenCatalystQuestions(state)
	seen := map[uint64]bool{}
	known := false
	end := 0
	refuse := func(why string) {
		if problem == "" {
			problem = why
		}
	}
	for i, m := range labels {
		gap := prompt[end:m[0]]
		if i == 0 && strings.TrimSpace(gap) != "" || i > 0 && !catalystLabelGap.MatchString(gap) {
			refuse("it holds other text beside the labels.")
		}
		end = m[1]
		sequence, err := strconv.ParseUint(prompt[m[2]:m[3]], 10, 64)
		label := "Action " + prompt[m[2]:m[3]]
		id := ""
		if q := slices.IndexFunc(open, func(q constraints.CatalystQuestion) bool { return q.Sequence == sequence }); err == nil && q >= 0 {
			id = open[q].ID
		} else if r, answered := constraints.CatalystReceiptForSequence(state, sequence); err == nil && answered {
			id = r.QuestionID
		}
		known = known || id != ""
		form := constraints.CatalystDecline
		switch answer := strings.ToLower(prompt[m[4]:m[5]]); {
		case answer == "wrong":
			refuse("\"" + label + ": Wrong\" is a note about the hold, not an answer, and is sent on its own.")
		case answer != "no":
			form = constraints.CatalystOnce
		}
		switch {
		case seen[sequence]:
			refuse(label + " is answered twice.")
		case id == "":
			refuse(label + " is not waiting for this kind of answer.")
		}
		seen[sequence] = true
		requests = append(requests, catalystReplyRequest{id: id, form: form, explicit: true, event: eventID})
	}
	if !catalystLabelEnd.MatchString(prompt[end:]) {
		refuse("it holds other text beside the labels.")
	}
	if !known {
		return nil, "", false
	}
	return requests, problem, true
}

// catalystOnlyLabels finds the labels of a message that holds nothing else, as
// catalystAnyLabel's submatch indexes. It is empty for any other message.
func catalystOnlyLabels(prompt string) [][]int {
	labels := catalystAnyLabel.FindAllStringSubmatchIndex(prompt, -1)
	end := 0
	for i, m := range labels {
		if gap := prompt[end:m[0]]; i == 0 && strings.TrimSpace(gap) != "" || i > 0 && !catalystLabelGap.MatchString(gap) {
			return nil
		}
		end = m[1]
	}
	if !catalystLabelEnd.MatchString(prompt[end:]) {
		return nil
	}
	return labels
}

// approvalReply reports a message that only answers a held action, whether or
// not one waits for it. It never states a goal or a rule.
func approvalReply(prompt string) bool {
	text := strings.Join(strings.Fields(prompt), " ")
	return catalystBareOnce.MatchString(text) || catalystBareNo.MatchString(text) || len(catalystOnlyLabels(prompt)) > 0
}

// catalystGoneLabels names the actions of a message that holds only labels,
// when OpenBox asked about all of them and none waits or was answered any
// more. It is empty for any other message.
func catalystGoneLabels(state constraints.State, prompt string) string {
	if len(prompt) > 4096 {
		return ""
	}
	var gone []string
	for _, m := range catalystOnlyLabels(prompt) {
		sequence, err := strconv.ParseUint(prompt[m[2]:m[3]], 10, 64)
		if err != nil || sequence > state.Drift.QuestionSequence || strings.EqualFold(prompt[m[4]:m[5]], "wrong") ||
			slices.ContainsFunc(constraints.OpenCatalystQuestions(state), func(q constraints.CatalystQuestion) bool { return q.Sequence == sequence }) ||
			slices.ContainsFunc(constraints.PendingDriftQuestions(state), func(p constraints.DriftPending) bool { return p.Sequence == sequence }) ||
			slices.ContainsFunc(state.Drift.Receipts, func(r constraints.DriftReceipt) bool { return r.Sequence == sequence }) {
			return ""
		}
		if _, answered := constraints.CatalystReceiptForSequence(state, sequence); answered {
			return ""
		}
		gone = append(gone, "Action "+prompt[m[2]:m[3]])
	}
	switch {
	case len(gone) == 0:
		return ""
	case len(gone) == 1:
		return gone[0] + " is"
	}
	return strings.Join(gone, " and ") + " are"
}

// catalystWrongLabel reads prompt as "Action N: Wrong". A number that names
// an open drift question is left to the drift path; any other number is the
// Catalyst label's, including one OpenBox no longer has a question for,
// which is told that nothing was recorded.
func catalystWrongLabel(state constraints.State, prompt string) (uint64, bool) {
	if len(prompt) > 4096 {
		return 0, false
	}
	m := catalystWrongReply.FindStringSubmatch(strings.Join(strings.Fields(prompt), " "))
	if m == nil {
		return 0, false
	}
	sequence, err := strconv.ParseUint(m[1], 10, 64)
	if err != nil || slices.ContainsFunc(constraints.PendingDriftQuestions(state), func(p constraints.DriftPending) bool { return p.Sequence == sequence }) {
		return 0, false
	}
	return sequence, true
}

// labelCatalystWrong records the developer's "Action N: Wrong" and returns
// the line for the agent, and whether it was recorded (now or by an earlier
// prompt). The label changes no question, answer, release or check; it is
// traced for `openbox checks report`, where it counts toward nothing. A
// non-zero promptAt is recorded as the developer's last prompt with it
// (markCatalystPrompt).
func labelCatalystWrong(ctx context.Context, scope constraints.Scope, sequence uint64, eventID string, promptAt time.Time) (string, bool) {
	var res constraints.CatalystWrongResolution
	_, err := constraints.UpdateCtx(ctx, scope, func(s *constraints.State) error {
		if s.CreatedAt.IsZero() || s.Recovery != nil {
			return errors.New("session state unavailable")
		}
		res = constraints.LabelCatalystWrong(s, scope.SessionID, sequence, eventID, time.Now())
		if res.Status != constraints.CatalystApplied {
			return errNoCatalystRelease
		}
		if !promptAt.IsZero() {
			constraints.MarkCatalystPrompt(s, promptAt)
		}
		return nil
	})
	label := "Action " + strconv.FormatUint(sequence, 10)
	if err != nil && !errors.Is(err, errNoCatalystRelease) {
		return "OpenBox: the label for " + label + " could not be saved. Nothing was recorded or approved; the developer may send it again.", false
	}
	still := " The developer's earlier answer to it stands."
	if res.Open {
		still = " The action stays held: the developer still answers \"" + label + ": Allow once\" or \"" + label + ": No\"."
	}
	switch res.Status {
	case constraints.CatalystApplied:
		constraints.EmitCatalystWrongLabels(scope.Provider, scope.SessionID, res)
		return "OpenBox recorded the developer's label that " + label + " was held by mistake, for their later review outside the chat. It releases nothing and changes no check." + still, true
	case constraints.CatalystAlreadyApplied:
		return "OpenBox already recorded the developer's label for " + label + ". Nothing changed." + still, true
	}
	return "OpenBox: " + label + " is not a held action OpenBox can still label: it expired, or its goal changed. Nothing was recorded or approved.", false
}

// catalystNotBareAnswer refuses a plain yes or no that may answer something
// other than q: the developer replied after an earlier prompt, or OpenBox
// asked another question since. The question stays open.
func catalystNotBareAnswer(q constraints.CatalystQuestion) string {
	return "OpenBox did not take that reply as an answer to " + catalystQuestionName(q) + ": a plain reply answers a held action only as the developer's first reply after it was asked, with no other question asked since. Nothing was approved or declined. " +
		"If the developer meant the held action, ask them to reply \"" + q.Label() + ": Allow once\" or \"" + q.Label() + ": No\"."
}

// catalystPromptStampWait bounds the wait for the state lock to count a
// prompt, within the hook's own budget. A test shortens it.
var catalystPromptStampWait = 2 * time.Second

// markCatalystPrompt records that a developer's main-session prompt arrived
// while a question was open, and reports whether it did. When it could not
// (the state lock stayed busy, the state needs recovery, a write failed),
// the caller takes no plain reply from this prompt and records any answer
// it gives together with the stamp; a prompt that answers nothing then
// starts the developer's next run (PromptRun), which also ends every plain
// reply to an earlier question (CatalystBareAnswerable).
func markCatalystPrompt(ctx context.Context, logger *log.Logger, scope constraints.Scope) bool {
	ctx, cancel := context.WithTimeout(ctx, catalystPromptStampWait)
	defer cancel()
	if _, err := constraints.UpdateCtx(ctx, scope, func(s *constraints.State) error {
		if s.Recovery != nil {
			return errNoCatalystRelease
		}
		constraints.MarkCatalystPrompt(s, time.Now())
		return nil
	}); err != nil {
		if !errors.Is(err, errNoCatalystRelease) {
			logger.Printf("openbox catalyst reply: record the prompt: %v", err)
		}
		return false
	}
	return true
}

// catalystInterpreterQuestions presents the questions to the reply
// interpreter in its drift-question shape. The interpreter can only pick a
// question and an answer; the answer is still checked like any other.
func catalystInterpreterQuestions(qs []constraints.CatalystQuestion) []constraints.DriftPending {
	out := make([]constraints.DriftPending, 0, len(qs))
	for _, q := range qs {
		out = append(out, constraints.DriftPending{ID: q.ID, Sequence: q.Sequence, Question: catalystChatTitle(q), At: q.At})
	}
	return out
}

// catalystAmbiguous lists the questions a reply that named none could mean.
func catalystAmbiguous(inRun []constraints.CatalystQuestion, drift int) string {
	names := make([]string, 0, len(inRun))
	for _, q := range inRun {
		names = append(names, catalystQuestionName(q))
	}
	line := "OpenBox: " + strconv.Itoa(len(inRun)+drift) + " actions are waiting for an answer"
	if len(names) > 0 {
		line += ": " + strings.Join(names, "; ")
	}
	return line + ". Nothing was approved. Ask the developer to answer each by its label, for example \"" + inRun[len(inRun)-1].Label() + ": Allow once\" or \"" + inRun[len(inRun)-1].Label() + ": No\"."
}

func catalystQuestionName(q constraints.CatalystQuestion) string {
	if q.Tool == "" {
		return q.Label()
	}
	return q.Label() + " (" + q.Tool + ")"
}

// catalystOpenChoices restates the open questions' choices.
func catalystOpenChoices(state constraints.State) string {
	open := constraints.OpenCatalystQuestions(state)
	var b strings.Builder
	for i := len(open) - 1; i >= 0 && i >= len(open)-3; i-- {
		q := open[i]
		b.WriteString("\n" + catalystQuestionName(q) + ": reply \"" + q.Label() + ": Allow once\" or \"" + q.Label() + ": No\".")
	}
	return b.String()
}

// answerCatalyst records the developer's chat answers and returns the line
// for the agent. An explicit Allow once for a hold that bypasses a
// protection is not recorded from the chat: it is handed to the
// out-of-band confirmation, and only the developer's yes there records it.
// Where this machine has no such confirmation, it is not releasable at all.
func answerCatalyst(ctx context.Context, logger *log.Logger, scope constraints.Scope, prompt string, requests []catalystReplyRequest, promptAt time.Time) string {
	line, err := applyCatalystReplies(ctx, scope, requests, promptAt, false)
	nc, needs := needsConfirmation(err)
	if !needs {
		return line
	}
	if !CatalystConfirmAvailable() {
		return "OpenBox: releasing this held action bypasses an OpenBox protection, which needs the developer's confirmation in a system prompt outside the chat, and this machine has no such prompt OpenBox can use. " +
			"It cannot be released from the chat. Nothing was approved. Continue the task another way, or stop and report it."
	}
	// Only the hard blocks' Allow once go to the confirmation; the batch's
	// other answers are recorded here, under their own checks, as a reply
	// that gave only them would be.
	state, err := constraints.Load(scope)
	if err != nil {
		return "OpenBox: the answer could not be saved. The action stays blocked; please send your answer again."
	}
	var hard, ordinary []catalystReplyRequest
	for _, req := range requests {
		if catalystHardBlockAnswer(state, req) {
			hard = append(hard, req)
		} else {
			ordinary = append(ordinary, req)
		}
	}
	var lines []string
	if len(ordinary) > 0 {
		line, _ := applyCatalystReplies(ctx, scope, ordinary, promptAt, false)
		lines = append(lines, line)
	}
	answers := make([]CatalystConfirmAnswer, 0, len(hard))
	for _, req := range hard {
		answers = append(answers, CatalystConfirmAnswer{QuestionID: req.id, Form: req.form})
	}
	if len(answers) > 0 {
		lines = append(lines, requestConfirmation(logger, ConfirmRequest{Kind: ConfirmCatalyst, Scope: scope, Prompt: prompt, Catalyst: answers}, nc)+
			". The held action stays blocked until the developer confirms there: do not retry it before then, and do not claim an approval was recorded.")
	}
	return strings.Join(lines, "\n")
}

// catalystHardBlockAnswer reports an Allow once for an open question whose
// release bypasses a protection: the only answer the out-of-band
// confirmation records.
func catalystHardBlockAnswer(s constraints.State, req catalystReplyRequest) bool {
	return req.form == constraints.CatalystOnce && slices.ContainsFunc(constraints.OpenCatalystQuestions(s), func(q constraints.CatalystQuestion) bool {
		return strings.EqualFold(q.ID, req.id) && q.Bypass != ""
	})
}

// catalystNoHardBlockLine refuses a confirmation that seals no hard block.
const catalystNoHardBlockLine = "OpenBox: this confirmation releases no held action that bypasses a protection, so it records nothing. Answer an ordinary held action in the chat."

// errCatalystNotRecorded is an answer batch that recorded nothing.
var errCatalystNotRecorded = errors.New("the answer was not recorded")

// applyCatalystReplies records the answers in one transaction: a refused
// answer records none of the batch. It returns the line for the agent, and
// an error when nothing was recorded: one wrapping the
// *approvalsig.NeedsConfirmation when an answer needs the out-of-band
// confirmation (in a hook), errCatalystNotRecorded otherwise. A non-zero
// promptAt is also recorded as the developer's last prompt
// (markCatalystPrompt). sealing marks a batch from the out-of-band
// confirmation: it exists only to seal a hard block's release, so it
// records only the hard blocks' Allow once (catalystHardBlockAnswer). Any
// other answer in it is ignored, since a chat reply records those under
// their own checks, and a batch that seals none records nothing.
func applyCatalystReplies(ctx context.Context, scope constraints.Scope, requests []catalystReplyRequest, promptAt time.Time, sealing bool) (string, error) {
	var results []constraints.CatalystResolution
	refused := ""
	var refusal error
	const notSaved = "OpenBox: the answer could not be saved. The action stays blocked; please send your answer again."
	if err := ctx.Err(); err != nil {
		return notSaved, errors.Join(errCatalystNotRecorded, err)
	}
	_, err := constraints.UpdateCtx(ctx, scope, func(s *constraints.State) error {
		if s.CreatedAt.IsZero() || s.Recovery != nil {
			return errors.New("session state unavailable")
		}
		results, refused, refusal = results[:0], "", nil
		batch := requests
		if sealing {
			batch = slices.DeleteFunc(slices.Clone(requests), func(req catalystReplyRequest) bool { return !catalystHardBlockAnswer(*s, req) })
		}
		for _, req := range batch {
			if err := ctx.Err(); err != nil {
				return err
			}
			res := constraints.AnswerCatalyst(s, constraints.CatalystAnswer{SessionID: scope.SessionID, QuestionID: req.id,
				Explicit: req.explicit, Form: req.form, EventID: req.event}, time.Now())
			if res.Status != constraints.CatalystApplied && res.Status != constraints.CatalystAlreadyApplied {
				refused, refusal = catalystResolutionLine(res, req.form), res.Err
				return errNoCatalystRelease
			}
			results = append(results, res)
		}
		if sealing && len(batch) == 0 {
			refused = catalystNoHardBlockLine
			return errNoCatalystRelease
		}
		if !slices.ContainsFunc(results, func(r constraints.CatalystResolution) bool { return r.Status == constraints.CatalystApplied }) {
			return errNoCatalystRelease // nothing new to write
		}
		if sealing && !slices.ContainsFunc(results, func(r constraints.CatalystResolution) bool {
			return r.Status == constraints.CatalystApplied && r.Receipt.Bypass != "" && r.Receipt.Sig != ""
		}) {
			refused = catalystNoHardBlockLine
			return errNoCatalystRelease
		}
		if !promptAt.IsZero() {
			constraints.MarkCatalystPrompt(s, promptAt)
		}
		return nil
	})
	switch {
	case refused != "":
		if refusal == nil {
			refusal = errors.New(refused)
		}
		return refused, errors.Join(errCatalystNotRecorded, refusal)
	case err != nil && !errors.Is(err, errNoCatalystRelease):
		return notSaved, errors.Join(errCatalystNotRecorded, err)
	}
	var lines []string
	for _, res := range results {
		if res.Status == constraints.CatalystApplied {
			emitCatalystChatAnswer(ctx, res.Receipt)
		}
		lines = append(lines, catalystResolutionLine(res, res.Receipt.Form))
	}
	return strings.Join(lines, "\n"), nil
}

// emitCatalystChatAnswer traces the developer's answer on the prompt that
// gave it, linked to the hold by its finding references and its thread.
func emitCatalystChatAnswer(ctx context.Context, r constraints.CatalystReceipt) {
	a := TraceActivityFrom(ctx)
	if a.InvocationID == "" {
		return
	}
	outcome := "developer_allow_once"
	if r.Form == constraints.CatalystDecline {
		outcome = "developer_declined"
	}
	for _, ref := range r.Refs {
		detail := map[string]any{"finding_ref": ref, "actor": "developer", "channel": "chat", "confirmation": catalystConfirmation(r)}
		if r.Bypass != "" {
			detail["protection_bypass"] = true
		}
		rec := a.Record(trace.Record{Stage: trace.StageDecisionResponse, Outcome: outcome, Detail: detail})
		if rec.Correlation != nil && r.Thread != "" {
			rec.Correlation.ThreadID = correlationID(r.Thread)
		}
		trace.Emit(rec)
	}
}

// catalystResolutionLine tells the agent what the answer did.
func catalystResolutionLine(res constraints.CatalystResolution, form string) string {
	label := res.Question.Label()
	if res.Question.ID == "" {
		label = "Action " + strconv.FormatUint(res.Receipt.Sequence, 10)
	}
	switch res.Status {
	case constraints.CatalystApplied:
		if form == constraints.CatalystDecline {
			return "OpenBox recorded the developer's No for " + label + ". Do not retry that action or ask for the same approval again. Choose a different approach or stop."
		}
		line := "OpenBox recorded the developer's Allow once for " + label + ". Retry the same action exactly once now, with the same input (only its description may differ); a changed action is asked again."
		if res.Receipt.Bypass != "" {
			line += " This release bypasses " + res.Receipt.Bypass + " once."
		}
		return line + " Report the actual result."
	case constraints.CatalystAlreadyApplied:
		if res.Receipt.Form == constraints.CatalystDecline {
			return "OpenBox already recorded the developer's No for " + label + ". Do not retry that action."
		}
		return "OpenBox already recorded the developer's Allow once for " + label + ". It releases one retry of the same action; a further retry is asked again."
	case constraints.CatalystConflicting:
		return "OpenBox already recorded a different answer for " + label + ". Nothing changed. If the developer meant another action, ask them to reply with its label, such as \"Action N: Allow once\"."
	case constraints.CatalystNeedsExplicit:
		return "OpenBox: " + label + " would bypass " + res.Question.Bypass + ", so only the exact reply \"" + label + ": Allow once\", confirmed by the developer in a system prompt outside the chat, releases it. Nothing was approved. Ask the developer again with that choice."
	case constraints.CatalystUnverified:
		return "OpenBox: " + label + " does not match the question OpenBox asked, so it cannot be confirmed. Nothing was approved; the action stays blocked. Retry the action to be asked again."
	case constraints.CatalystNeedsConfirmation:
		return "OpenBox: " + label + " would bypass " + res.Question.Bypass + ", and the developer's confirmation outside the chat was not received. Nothing was approved; the action stays blocked."
	case constraints.CatalystStale:
		return "OpenBox: that action is no longer waiting for an answer: its input, its rules or the goal changed. Nothing was approved. Retry the action to get a fresh question."
	}
	return "OpenBox could not record that answer. Nothing was approved."
}

// catalystDialogRequests reads a question tool's bound answers to Catalyst
// questions. It reports mine when any answer belongs to a Catalyst question;
// an answer batch mixing Catalyst and drift questions is refused whole.
func catalystDialogRequests(scope constraints.Scope, state constraints.State, prompt, eventID string) ([]catalystReplyRequest, bool, error) {
	ids := map[string]bool{}
	for _, q := range constraints.OpenCatalystQuestions(state) {
		ids[q.ID] = true
	}
	for _, r := range state.CatalystChat.Receipts {
		ids[r.QuestionID] = true
	}
	replies, dialog, err := parseBoundDialogReplies(scope, prompt, eventID)
	if !dialog || errors.Is(err, errUnrelatedDialog) {
		return nil, false, nil
	}
	if err != nil {
		// Unbound or changed: it is ours only if it names a Catalyst question.
		for id := range ids {
			if strings.Contains(strings.ToUpper(prompt), id) {
				return nil, true, err
			}
		}
		return nil, false, nil
	}
	var out []catalystReplyRequest
	mine, other := false, false
	for _, reply := range replies {
		m := driftReference.FindStringSubmatch(reply.prompt)
		if len(m) == 0 || !ids[strings.ToUpper(m[1])] {
			other = true
			continue
		}
		mine = true
		answer := strings.TrimSpace(reply.prompt[len(m[0]):])
		form := ""
		switch {
		case strings.EqualFold(strings.TrimRight(answer, ".!"), "allow once"):
			form = constraints.CatalystOnce
		case catalystBareNo.MatchString(answer):
			form = constraints.CatalystDecline
		}
		if form == "" {
			return nil, true, errors.New("Answer with Allow once or No.")
		}
		out = append(out, catalystReplyRequest{id: strings.ToUpper(m[1]), form: form, explicit: true, event: reply.eventID})
	}
	if mine && other {
		return nil, true, errors.New("Present held-action questions separately from other questions.")
	}
	return out, mine, nil
}
