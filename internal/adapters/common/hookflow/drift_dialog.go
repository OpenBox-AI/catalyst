package hookflow

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func dialogDigest(text string) string {
	d := sha256.Sum256([]byte(text))
	return fmt.Sprintf("%x", d)
}

func driftChatQuestion(s constraints.State, p constraints.DriftPending) string {
	label := fmt.Sprintf("Action %d", p.Sequence)
	if p.Sequence == 0 {
		label = "Action paused at " + p.At.UTC().Format(time.RFC3339Nano)
	}
	question := p.Question
	if strings.HasPrefix(question, "Original goal (recorded):") {
		question = "Review this proposed action."
		if _, assessment, ok := strings.Cut(p.Question, "Assessment:"); ok && strings.TrimSpace(assessment) != "" {
			question += " " + strings.TrimSpace(assessment)
		}
	}
	return fmt.Sprintf("%s: %s\n\n%s\n\nAllow once permits this exact call for the rest of the session; a changed call is asked again. Marking the warning wrong accepts the same signal for this goal (an uncheckable action is allowed only as that exact call). No keeps this action blocked. Security checks and explicit constraints still apply.", label, question, constraints.DriftExplanation(s, p.Result, nil))
}

func driftChatHint(scope constraints.Scope, id string) string {
	s, err := constraints.Load(scope)
	if err != nil {
		return "\nExplain the held action and ask for a decision here in chat. Do not direct the user to a desktop app or terminal."
	}
	for _, p := range constraints.PendingDriftQuestions(s) {
		if p.ID == id {
			return chatQuestionHint(s, p)
		}
	}
	return ""
}

func chatQuestionHint(s constraints.State, p constraints.DriftPending) string {
	text := "\nExplain the concrete command or edit and its expected effects. Keep review IDs internal. If request_user_input_async is available and its tool call is delivered to OpenBox, use this exact title with choices Allow once; This drift warning is wrong; No. Put only approval questions in that call. Question title: " + strconv.Quote(driftChatQuestion(s, p))
	if p.Sequence > 0 {
		text += fmt.Sprintf("\nA regular trusted chat reply also works without a question tool or desktop app: Action %d: Allow once; Action %d: This drift warning is wrong; or Action %d: No. Present these as readable chat choices when the question tool is unavailable.", p.Sequence, p.Sequence, p.Sequence)
	} else {
		text += "\nThis review predates readable action labels. Retry the held action to refresh its question before presenting regular chat choices."
	}
	return text
}

func pendingDriftChatHints(scope constraints.Scope) string {
	s, err := constraints.Load(scope)
	if err != nil {
		return "Session state is unavailable; no approval was saved."
	}
	// Newest first, at most three: the pause the developer is looking at is
	// always among the choices, however many older questions are open.
	var hints strings.Builder
	open := constraints.PendingDriftQuestions(s)
	for i := len(open) - 1; i >= 0 && i >= len(open)-3; i-- {
		hints.WriteString(chatQuestionHint(s, open[i]))
	}
	return hints.String()
}

var chatActionReply = regexp.MustCompile(`(?i)^action ([1-9][0-9]*):\s*(allow once|this drift warning is wrong|no)[.!]?$`)

// Human action labels are immutable within a session. They are merely a
// readable reference; the trusted answer and exact action checks still apply.
func resolveChatActionLabel(scope constraints.Scope, prompt string) string {
	m := chatActionReply.FindStringSubmatch(strings.TrimSpace(prompt))
	if m == nil {
		return prompt
	}
	sequence, err := strconv.ParseUint(m[1], 10, 64)
	if err != nil {
		return prompt
	}
	s, err := constraints.Load(scope)
	if err != nil {
		return prompt
	}
	for _, p := range constraints.PendingDriftQuestions(s) {
		if p.Sequence == sequence {
			return p.ID + ": " + m[2]
		}
	}
	for _, receipt := range s.Drift.Receipts {
		if receipt.Sequence == sequence && !receipt.Closed() {
			return receipt.QuestionID + ": " + m[2]
		}
	}
	return prompt
}

func resolveDialogDrift(ctx context.Context, scope constraints.Scope, replies []dialogDriftReply, client *lms.Client) string {
	s, err := constraints.Load(scope)
	if err != nil {
		return "OpenBox could not read the pending actions. Nothing was approved."
	}
	var requests []constraints.DriftReply
	redactor := decision.NewRedactor()
	for _, reply := range replies {
		id, form, reason := parseNaturalDrift(reply.prompt)
		// Replays of an interpreted answer must not need the interpreter again.
		// ResolveDrift still verifies the original fingerprint and rejects edits.
		if form == "" {
			for _, receipt := range s.Drift.Receipts {
				if receipt.QuestionID == id && !receipt.Closed() {
					form = receipt.Form
					break
				}
			}
		}
		var patch *constraints.DriftGoalPatch
		if form == "" {
			answer, interpretErr := interpretDriftReply(ctx, client, s, constraints.PendingDriftQuestions(s), RedactText(redactor, reply.prompt))
			if interpretErr != nil || answer.QuestionID != id || answer.Decision == "ambiguous" || answer.Decision == "unrelated" {
				return "OpenBox could not interpret that answer. No decisions in this batch were saved. Use the explicit choices in fresh chat questions." + pendingDriftChatHints(scope)
			}
			form = answer.Decision
			if form == constraints.DriftAckTask {
				patch, err = constraints.ParseDriftGoalPatch(answer.Scope)
				if err != nil {
					return "The task change could not be verified. Nothing was approved."
				}
				patch.Text = s.EffectiveGoal().Text + "; " + patch.Text
			}
		}
		revision := reply.revision
		if revision == 0 {
			revision = s.EffectiveGoal().Revision
		}
		requests = append(requests, constraints.DriftReply{SessionID: scope.SessionID, QuestionID: id, ExplicitID: true,
			GoalRevision: revision, Form: form, Reason: RedactText(redactor, reason), Patch: patch,
			EventID: reply.eventID, Fingerprint: constraints.DriftReplyFingerprint(RedactText(redactor, reply.prompt))})
	}
	results, err := applyDriftReplies(ctx, scope, requests)
	if nc, ok := needsConfirmation(err); ok {
		prompts := make([]string, 0, len(replies))
		for _, reply := range replies {
			prompts = append(prompts, reply.prompt)
		}
		return requestConfirmation(log.Default(), ConfirmRequest{Kind: ConfirmDrift, Scope: scope,
			Prompt: strings.Join(prompts, "\n"), Drift: requests}, nc)
	}
	if err != nil {
		return "OpenBox did not save any new decisions in this batch. " + err.Error() + pendingDriftChatHints(scope)
	}
	var lines []string
	for _, result := range results {
		lines = append(lines, driftContinuation(result))
	}
	return strings.Join(lines, "\n")
}

// Register only exact questions generated from current review evidence. A
// tool invocation or a preselected option never supplies user authorization.
func recordDriftDialog(ctx context.Context, scope constraints.Scope, tool string, input json.RawMessage, callID string) error {
	if tool != "request_user_input_async" && tool != "functions.request_user_input_async" {
		return nil
	}
	var request struct {
		Questions []struct {
			Title string `json:"title"`
		} `json:"questions"`
	}
	if len(input) > 32768 || json.Unmarshal(input, &request) != nil || len(request.Questions) == 0 || len(request.Questions) > 3 {
		return nil
	}
	_, err := constraints.UpdateCtx(ctx, scope, func(s *constraints.State) error {
		var bindings []constraints.DriftDialog
		seen := map[string]bool{}
		for index, item := range request.Questions {
			// A drift question or a Catalyst chat question, by its exact title.
			type asked struct{ id, action string }
			var matches []asked
			for _, p := range constraints.PendingDriftQuestions(*s) {
				if item.Title == driftChatQuestion(*s, p) {
					matches = append(matches, asked{p.ID, p.Result.ActionKey})
				}
			}
			for _, q := range constraints.OpenCatalystQuestions(*s) {
				if item.Title == catalystChatTitle(q) {
					matches = append(matches, asked{q.ID, q.Action})
				}
			}
			if len(matches) == 0 {
				if strings.HasPrefix(item.Title, "Action ") && (strings.Contains(item.Title, "Allow once permits this exact call for the rest of the session") ||
					strings.Contains(item.Title, "Allow once lets this exact action run one time")) {
					return errors.New("approval question is stale; regenerate it from the current action")
				}
				continue
			}
			if len(matches) != 1 || seen[matches[0].id] {
				return errors.New("ambiguous approval question; present one question per action")
			}
			p := matches[0]
			if callID == "" || len(callID) > 512 {
				return errors.New("the host did not identify this question tool call; use the regular Action-number chat reply")
			}
			seen[p.id] = true
			binding := constraints.DriftDialog{CallID: callID, Index: index, QuestionID: p.id, GoalRevision: s.EffectiveGoal().Revision, ActionKey: p.action, Digest: dialogDigest(item.Title)}
			found := false
			for _, old := range s.Drift.Dialogs {
				if old.CallID == callID && old.Index == index {
					if old != binding {
						return errors.New("approval question identity was reused")
					}
					found = true
				}
			}
			if !found {
				bindings = append(bindings, binding)
			}
		}
		if len(bindings) == 0 {
			return nil
		}
		if len(seen) != len(request.Questions) {
			return errors.New("present approval questions separately from other questions")
		}
		s.Drift.Dialogs = append(s.Drift.Dialogs, bindings...)
		if len(s.Drift.Dialogs) > 48 {
			s.Drift.Dialogs = s.Drift.Dialogs[len(s.Drift.Dialogs)-48:]
		}
		return nil
	})
	return err
}

func parseBoundDialogReplies(scope constraints.Scope, prompt, eventID string) ([]dialogDriftReply, bool, error) {
	trimmed := strings.TrimSpace(prompt)
	if !strings.HasPrefix(trimmed, dialogReplyOpen) {
		return nil, false, nil
	}
	var answers []dialogAnswer
	body := strings.TrimSuffix(strings.TrimPrefix(trimmed, dialogReplyOpen), dialogReplyClose)
	if len(prompt) > 32768 || !strings.HasSuffix(trimmed, dialogReplyClose) || json.Unmarshal([]byte(body), &answers) != nil || len(answers) == 0 || len(answers) > 3 {
		return nil, true, errors.New("invalid approval reply")
	}
	s, err := constraints.Load(scope)
	if err != nil {
		return nil, true, err
	}
	revisions := map[string]int{}
	bound := false
	for i := range answers {
		var item []json.RawMessage
		var tool, call string
		var index int
		if json.Unmarshal([]byte(answers[i].QuestionItemID), &item) != nil || len(item) != 3 || json.Unmarshal(item[0], &tool) != nil || json.Unmarshal(item[1], &call) != nil || json.Unmarshal(item[2], &index) != nil || tool != "request_user_input_async" {
			continue
		}
		for _, binding := range s.Drift.Dialogs {
			if binding.CallID != call || binding.Index != index {
				continue
			}
			bound = true
			if binding.Digest != dialogDigest(answers[i].Question) || binding.GoalRevision != s.EffectiveGoal().Revision {
				return nil, true, errors.New("approval question changed")
			}
			for _, p := range constraints.PendingDriftQuestions(s) {
				if p.ID == binding.QuestionID && p.Result.ActionKey != binding.ActionKey {
					return nil, true, errors.New("approval action changed")
				}
			}
			answers[i].Question = binding.QuestionID
			revisions[binding.QuestionID] = binding.GoalRevision
			break
		}
	}
	if !bound {
		return parseDialogDriftReplies(prompt, eventID)
	}
	data, err := json.Marshal(answers)
	if err != nil {
		return nil, true, err
	}
	replies, dialog, err := parseDialogDriftReplies(dialogReplyOpen+string(data)+dialogReplyClose, eventID)
	for i := range replies {
		id, _, _ := parseNaturalDrift(replies[i].prompt)
		replies[i].revision = revisions[id]
	}
	return replies, dialog, err
}
