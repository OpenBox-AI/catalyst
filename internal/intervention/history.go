// Package intervention stores local alignment history independently of
// optional diagnostics.
package intervention

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Outcomes describe the observable action or answer represented by an entry.
const (
	Blocked  = "blocked"
	Notify   = "notify"
	Resolved = "resolved"
	Retry    = "retry"

	// These assessments distinguish an observed signal from a coverage gap.
	GoalDrift       = "drift"
	GoalUnavailable = "unavailable"
	GoalBoth        = "drift_and_unavailable"

	maxLineBytes = 2048
)

// Entry records fixed intervention metadata. ActionKey is a digest and
// QuestionID is a correlation reference; the stream has no free-form payload.
type Entry struct {
	ID             string    `json:"id"`
	SessionID      string    `json:"session_id"`
	SessionRef     string    `json:"session_ref,omitempty"`
	Provider       string    `json:"provider"`
	Cause          string    `json:"cause"`
	Outcome        string    `json:"outcome"`
	QuestionID     string    `json:"question_id,omitempty"`
	Policy         string    `json:"policy,omitempty"`
	Form           string    `json:"form,omitempty"`
	ActionKey      string    `json:"action_key,omitempty"`
	At             time.Time `json:"at"`
	GoalRevision   int       `json:"goal_revision"`
	GoalAssessment string    `json:"goal_assessment,omitempty"`
	// InvocationID is the hook run that blocked the action, which its trace
	// record carries too.
	InvocationID string `json:"invocation_id,omitempty"`
}

var token = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.:@-]*$`)

// Dir is the private alignment history directory under an OpenBox home.
func Dir(home string) string { return filepath.Join(home, "interventions") }

// WindowStart is the earliest retained event time a review can report under
// a retention window; the caller supplies the configured one. A window below
// one day, the shortest the setting allows, is read as one day, so a
// mis-wired zero cannot empty the history.
func WindowStart(now time.Time, window time.Duration) time.Time {
	return now.UTC().Add(-max(window, 24*time.Hour))
}

// FileName names an event's UTC day shard.
func FileName(at time.Time) string {
	return "alignment-" + at.UTC().Format(time.DateOnly) + ".jsonl"
}

// StableID is shared by the writer and readers that can prove a legacy
// intervention came from the observed tool occurrence in the same scope.
func StableID(scopeKey, outcome, occurrence string, revision int) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{scopeKey, outcome, occurrence, strconv.Itoa(revision)}, "\x00")))
	return hex.EncodeToString(sum[:])
}

func (e Entry) valid() bool {
	if e.At.IsZero() || e.GoalRevision < 0 || len(e.ID) > 160 || !token.MatchString(e.ID) ||
		len(e.SessionID) > 256 || !token.MatchString(e.SessionID) ||
		len(e.SessionRef) > 80 || (e.SessionRef != "" && !token.MatchString(e.SessionRef)) ||
		len(e.InvocationID) > 128 || (e.InvocationID != "" && !token.MatchString(e.InvocationID)) ||
		len(e.QuestionID) > 64 || (e.QuestionID != "" && !token.MatchString(e.QuestionID)) {
		return false
	}
	switch e.Provider {
	case "claude-code", "codex", "muse":
	default:
		return false
	}
	switch e.Outcome {
	case Blocked, Notify, Resolved, Retry:
	default:
		return false
	}
	switch e.Policy {
	case "", "off", "block", "warn", "notify":
	default:
		return false
	}
	switch e.Form {
	case "", "once", "exception", "wrong", "task", "decline", "continue", "stop", "keep-asking":
	default:
		return false
	}
	if len(e.Cause) > 64 {
		return false
	}
	for cause := range strings.SplitSeq(e.Cause, ",") {
		switch cause {
		case "constraint", "drift", "judged", "intent_pending", "self_ack":
		default:
			return false
		}
	}
	switch e.GoalAssessment {
	case "", GoalDrift, GoalUnavailable, GoalBoth:
	default:
		return false
	}
	if e.ActionKey != "" {
		if len(e.ActionKey) != 64 {
			return false
		}
		if _, err := hex.DecodeString(e.ActionKey); err != nil {
			return false
		}
	}
	return true
}

// DecodeLine parses one entry as the file reader and derived index do.
// Unrecognized JSON fields are discarded.
func DecodeLine(line []byte) (Entry, bool) {
	var e Entry
	if len(line) > maxLineBytes || json.Unmarshal(line, &e) != nil || !e.valid() {
		return Entry{}, false
	}
	e.At = e.At.UTC()
	return e, true
}

// InWindow sorts entries and retains the first occurrence of each stable ID
// in the retention window. Deduplication precedes the requested since filter
// so a redelivery in a shorter review interval cannot inflate that interval.
func InWindow(entries []Entry, since, now time.Time, window time.Duration) []Entry {
	slices.SortStableFunc(entries, func(a, b Entry) int {
		if n := a.At.Compare(b.At); n != 0 {
			return n
		}
		return strings.Compare(a.ID, b.ID)
	})
	floor := WindowStart(now, window)
	seen := make(map[string]struct{}, len(entries))
	var out []Entry
	for _, e := range entries {
		if e.At.Before(floor) || e.At.After(now) {
			continue
		}
		if _, ok := seen[e.ID]; ok {
			continue
		}
		seen[e.ID] = struct{}{}
		if !e.At.Before(since) {
			out = append(out, e)
		}
	}
	return out
}
