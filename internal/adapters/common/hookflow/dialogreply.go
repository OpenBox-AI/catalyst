package hookflow

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const dialogReplyOpen = "<send_user_message_question_reply>"
const dialogReplyClose = "</send_user_message_question_reply>"

var dialogReviewID = regexp.MustCompile(`(?i)\bD-[0-9A-F]{16}\b`)
var errUnrelatedDialog = errors.New("dialog does not name a review")

type dialogAnswer struct {
	QuestionItemID string `json:"questionItemId"`
	Question       string `json:"question"`
	Answer         string `json:"answer"`
}

type dialogDriftReply struct {
	prompt, eventID string
	revision        int
}

// The question supplies correlation only. Authorization must come from the
// submitted answer and the adapter's independently verified developer origin.
func parseDialogDriftReplies(prompt, eventID string) ([]dialogDriftReply, bool, error) {
	prompt = strings.TrimSpace(prompt)
	if !strings.HasPrefix(prompt, dialogReplyOpen) {
		return nil, false, nil
	}
	invalid := func() ([]dialogDriftReply, bool, error) {
		return nil, true, fmt.Errorf("invalid or ambiguous dialog reply")
	}
	if len(prompt) > 32768 || !strings.HasSuffix(prompt, dialogReplyClose) {
		return invalid()
	}
	body := strings.TrimSuffix(strings.TrimPrefix(prompt, dialogReplyOpen), dialogReplyClose)
	var answers []dialogAnswer
	if json.Unmarshal([]byte(body), &answers) != nil || len(answers) == 0 || len(answers) > 3 {
		return invalid()
	}
	reviewDialog := false
	for _, answer := range answers {
		reviewDialog = reviewDialog || dialogReviewID.MatchString(answer.Question)
	}
	if !reviewDialog {
		return nil, true, errUnrelatedDialog
	}
	var replies []dialogDriftReply
	seen := map[string]bool{}
	reviews := map[string]bool{}
	for _, answer := range answers {
		var item []json.RawMessage
		var tool, call string
		var index int
		if len(answer.QuestionItemID) > 512 || json.Unmarshal([]byte(answer.QuestionItemID), &item) != nil || len(item) != 3 {
			return invalid()
		}
		if json.Unmarshal(item[0], &tool) != nil || json.Unmarshal(item[1], &call) != nil || json.Unmarshal(item[2], &index) != nil || tool != "request_user_input_async" || call == "" || index < 0 || index > 2 {
			return invalid()
		}
		key := fmt.Sprintf("%s:%d", call, index)
		if seen[key] {
			return invalid()
		}
		seen[key] = true
		text := strings.TrimSpace(answer.Answer)
		if text == "" || len(text) > 4096 || len(answer.Question) > 8192 || strings.Contains(text, dialogReplyOpen) {
			return invalid()
		}
		ids := dialogReviewID.FindAllString(answer.Question, -1)
		id := ""
		for _, found := range ids {
			found = strings.ToUpper(found)
			if id != "" && id != found {
				return invalid()
			}
			id = found
		}
		if id == "" || reviews[id] {
			return invalid()
		}
		reviews[id] = true
		if id != "" {
			for _, found := range dialogReviewID.FindAllString(text, -1) {
				if !strings.EqualFold(found, id) {
					return invalid()
				}
			}
			if !driftReference.MatchString(text) {
				text = id + ": " + text
			}
		}
		// Multiple dialogs may be answered during the same provider turn.
		digest := sha256.Sum256([]byte(eventID + "\x00" + key))
		replies = append(replies, dialogDriftReply{prompt: text, eventID: fmt.Sprintf("dialog:%x", digest)})
	}
	return replies, true, nil
}
