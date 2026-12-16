package constraints

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
)

const (
	IntentSourcePrompt = "developer_prompt"
	IntentSourcePlan   = "developer_plan"

	IntentPending     = "pending"
	IntentApplied     = "applied"
	IntentUnavailable = "unavailable"
	IntentMissingPlan = "missing_plan"

	maxRecentIntentTurns = 32
)

// IntentCapture records the most recent gated developer submission. Only
// Status, Source and PromptRevision are projected to session readers.
type IntentCapture struct {
	Status         string `json:"status,omitempty"`
	Source         string `json:"source,omitempty"`
	PromptRevision int    `json:"prompt_revision"`

	RecentTurns      []string `json:"recent_turns,omitempty"`
	PromptKey        string   `json:"prompt_key,omitempty"`
	StagedExpansion  string   `json:"staged_expansion,omitempty"`
	ExpansionMatched bool     `json:"expansion_matched,omitempty"`
}

// OnlyPromptMatches verifies the one recorded submission without retaining its text.
func (i *IntentCapture) OnlyPromptMatches(text string) bool {
	return i != nil && len(i.RecentTurns) == 1 &&
		i.PromptKey == intentKey(i.RecentTurns[0]+strings.TrimSpace(text))
}

// Submitted reports whether the prompt with this native turn id passed the
// submit gate as an allowed, non-private developer submission (QueueIntent
// recorded its turn). It reads the capture only.
func (i *IntentCapture) Submitted(id string) bool {
	turn := intentKey(id)
	return i != nil && turn != "" && slices.Contains(i.RecentTurns, turn)
}

// QueueIntent records an allowed developer submission and queues its redacted
// extraction input atomically. missingPlan records that the developer asked
// for a plan OpenBox could not read: input is then the developer's own words,
// queued like any prompt, and the status says the plan is missing. An empty
// input queues nothing.
func QueueIntent(scope Scope, id, original, input, source string, missingPlan bool) (int, error) {
	var revision int
	turn := intentKey(id)
	key := intentPromptKey(id, original)
	s, err := Update(scope, func(s *State) error {
		intent := intentCapture(s)
		if turn != "" && slices.Contains(intent.RecentTurns, turn) {
			return nil
		}
		if turn != "" {
			keep := intent.RecentTurns[max(0, len(intent.RecentTurns)-maxRecentIntentTurns+1):]
			intent.RecentTurns = append(keep, turn)
		}
		intent.PromptKey = key
		intent.ExpansionMatched = key != "" && key == intent.StagedExpansion
		intent.StagedExpansion = ""
		intent.Source = source
		intent.PromptRevision = s.PromptRevision
		intent.Status = IntentPending
		if missingPlan {
			intent.Status = IntentMissingPlan
		}
		if input == "" {
			return nil
		}
		queuePrompt(s, input)
		s.PendingExtraction.PromptID = id
		intent.PromptRevision = s.PromptRevision
		revision = s.PromptRevision
		return nil
	})
	if err == nil && revision != 0 {
		traceQueuedPrompt(s)
	}
	return revision, err
}

// ObserveIntentExpansion correlates provider metadata only. An expansion may
// arrive on either side of prompt submission and can never queue extraction.
func ObserveIntentExpansion(scope Scope, id, original string) error {
	key := intentPromptKey(id, original)
	if key == "" || strings.TrimSpace(original) == "" {
		return nil
	}
	turn := intentKey(id)
	_, err := Update(scope, func(s *State) error {
		intent := intentCapture(s)
		switch {
		case key == intent.PromptKey:
			intent.ExpansionMatched = true
		case !slices.Contains(intent.RecentTurns, turn):
			intent.StagedExpansion = key
		}
		return nil
	})
	return err
}

func intentCapture(s *State) *IntentCapture {
	if s.IntentCapture == nil {
		s.IntentCapture = &IntentCapture{}
	}
	return s.IntentCapture
}

func intentKey(id string) string {
	if id == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}

func intentPromptKey(id, original string) string {
	if turn := intentKey(id); turn != "" {
		return intentKey(turn + strings.TrimSpace(original))
	}
	return ""
}

func recordIntentExtraction(s *State, revision int, status string) {
	if intent := s.IntentCapture; intent != nil && intent.PromptRevision == revision &&
		(intent.Status == IntentPending || intent.Status == IntentUnavailable) {
		intent.Status = status
	}
}
