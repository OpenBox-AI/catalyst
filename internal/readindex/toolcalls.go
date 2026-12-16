package readindex

import (
	"bytes"
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The recorded tool calls a rule can be replayed over: each governed
// PreToolUse the trace holds, with the hook's recorded input when the store
// kept it. The trace is the only source; nothing here reads a coding tool's
// own transcript, and nothing writes.
//
// A call's input is the hook's stdin as the trace writer stored it: passed
// through the trace's redactor when it was written, and kept by its size
// only while content capture was off. Whether the call may be replayed is
// read from the same invocation's activity record, which records whether
// its input was captured, withheld as private, or not captured.

// OpenReadOnly opens the existing store under home for a read that must not
// change it: a read-only, query-only connection, with no ingest, no schema
// migration and no write of any kind. A store at another schema version is
// refused, never upgraded; a missing store is fs.ErrNotExist.
func OpenReadOnly(ctx context.Context, home string) (*DB, error) {
	return openReadOnly(ctx, home, "local store", 2000)
}

// States of a recorded call.
const (
	// CallReplayable is a call whose recorded input can be replayed.
	CallReplayable = "replayable"
	// CallCaptureOff is a call recorded while content capture was off: the
	// trace kept its size only.
	CallCaptureOff = "capture_off"
	// CallPrivate is a call of a session marked private, or one whose input
	// was withheld as private (a secret or personal-data match, a private
	// turn). Its input is never returned.
	CallPrivate = "private"
	// CallNoInput is a call whose input the store does not hold in full: too
	// large to keep, unreadable, or with no activity record to say it was
	// captured.
	CallNoInput = "no_input"
)

// RecordedCall is one governed tool call the trace recorded.
type RecordedCall struct {
	At           time.Time
	Provider     string
	SessionID    string
	SessionRef   string
	InvocationID string
	State        string
	// Payload is the hook's recorded stdin, as the store keeps it; set only
	// for a CallReplayable call.
	Payload []byte
	// HeldThen is set when the Catalyst evaluation of the call denied it.
	HeldThen bool
	// Declined lists the rules whose hold of this call the developer
	// declined in chat ("Action N: No"): the rule was right.
	Declined []string
}

// callFacts is what the first pass learns about one invocation.
type callFacts struct {
	inputState string // the activity record's input availability
	stdin      string // "string", "omitted", "truncated" or ""
	held       bool
	call       RecordedCall
}

// callHeader is the part of a trace line the reader decodes.
type callHeader struct {
	TS           time.Time `json:"ts"`
	Provider     string    `json:"provider"`
	SessionID    string    `json:"session_id"`
	SessionRef   string    `json:"session_ref"`
	InvocationID string    `json:"hook_invocation_id"`
	EventType    string    `json:"event_type"`
	Stage        string    `json:"stage"`
	Outcome      string    `json:"outcome"`
	Activity     *struct {
		Kind    string `json:"kind"`
		Content map[string]struct {
			State string `json:"state"`
		} `json:"content_availability"`
	} `json:"activity"`
	Detail map[string]json.RawMessage `json:"detail"`
}

func (h callHeader) session() string {
	return h.Provider + "\x00" + cmp.Or(h.SessionID, h.SessionRef)
}

func (h callHeader) str(key string) string {
	var s string
	_ = json.Unmarshal(h.Detail[key], &s)
	return s
}

// toolCallPrefilter keeps the rows the reader reads.
func toolCallPrefilter(line []byte) bool {
	has := func(s string) bool { return bytes.Contains(line, []byte(s)) }
	switch {
	case has(`"stage":"` + trace.StageHookIn + `"`):
		return has(`"event_type":"PreToolUse"`)
	case has(`"stage":"activity.local"`), has(`"stage":"activity.mapped"`):
		return has(`"event_type":"ToolCall"`) || has(`"event_type":"PromptSubmitted"`)
	case has(`"stage":"` + trace.StagePerCall + `"`):
		return has(`"outcome":"catalyst"`)
	case has(`"stage":"` + trace.StageDecisionFinding + `"`):
		return has(`"decision_required":true`)
	case has(`"stage":"` + trace.StageDecisionResponse + `"`):
		return has(`"outcome":"developer_declined"`)
	}
	return false
}

// stdinForm is how a hook.in record holds its input: a string, or the
// marker the trace writes in its place.
func stdinForm(raw json.RawMessage) string {
	raw = bytes.TrimSpace(raw)
	switch {
	case len(raw) == 0:
		return ""
	case raw[0] == '"':
		return "string"
	case raw[0] == '{':
		var m struct {
			Omitted   bool `json:"omitted"`
			Truncated bool `json:"truncated"`
		}
		if json.Unmarshal(raw, &m) == nil {
			switch {
			case m.Omitted:
				return "omitted"
			case m.Truncated:
				return "truncated"
			}
		}
	}
	return ""
}

// RecordedToolCalls calls each with every governed tool call recorded at or
// after since and at or before until (zero: unbounded), until each returns
// false. Calls that cannot be replayed come first, then the replayable ones
// with their input, each in recorded order. It reads the store only; the
// input of a call that is not replayable is never loaded.
func (d *DB) RecordedToolCalls(since, until time.Time, each func(RecordedCall) bool) error {
	facts := map[string]*callFacts{}
	var order []string
	private := map[string]bool{}
	findings := map[string]struct{ invocation, rule string }{}
	var declined []string
	fact := func(id string) *callFacts {
		f, ok := facts[id]
		if !ok {
			f = &callFacts{}
			facts[id] = f
		}
		return f
	}
	err := d.EachTrace(TraceScan{Since: since, Until: until, Headers: true, Prefilter: toolCallPrefilter}, func(line []byte) bool {
		var h callHeader
		if json.Unmarshal(line, &h) != nil {
			return true
		}
		switch h.Stage {
		case trace.StageHookIn:
			if h.InvocationID == "" || h.EventType != "PreToolUse" || h.Outcome != "ok" {
				return true
			}
			f := fact(h.InvocationID)
			if f.call.InvocationID == "" {
				order = append(order, h.InvocationID)
			}
			f.stdin = stdinForm(h.Detail["stdin"])
			f.call = RecordedCall{At: h.TS, Provider: h.Provider, SessionID: h.SessionID, SessionRef: h.SessionRef, InvocationID: h.InvocationID}
		case "activity.local", "activity.mapped":
			if h.Activity == nil {
				return true
			}
			switch h.EventType {
			case "ToolCall":
				if h.InvocationID != "" {
					if c, ok := h.Activity.Content["input"]; ok {
						f := fact(h.InvocationID)
						// The local and mapped records agree; a withheld one wins.
						if f.inputState == "" || c.State != "captured" {
							f.inputState = c.State
						}
					}
				}
			case "PromptSubmitted":
				// A prompt withheld as private marks its session private.
				if c, ok := h.Activity.Content["prompt"]; ok && c.State == "not_recorded" {
					private[h.session()] = true
				}
			}
		case trace.StagePerCall:
			if h.InvocationID != "" && h.str("verdict") == "DENY" {
				fact(h.InvocationID).held = true
			}
		case trace.StageDecisionFinding:
			if ref := h.str("finding_ref"); ref != "" && h.InvocationID != "" {
				findings[ref] = struct{ invocation, rule string }{h.InvocationID, h.str("rule_id")}
			}
		case trace.StageDecisionResponse:
			if ref := h.str("finding_ref"); ref != "" {
				declined = append(declined, ref)
			}
		}
		return true
	})
	if err != nil {
		return err
	}
	for _, ref := range declined {
		if f, ok := findings[ref]; ok && f.rule != "" {
			if c := facts[f.invocation]; c != nil {
				c.call.Declined = append(c.call.Declined, f.rule)
			}
		}
	}
	replayable := map[string]*callFacts{}
	for _, id := range order {
		f := facts[id]
		f.call.HeldThen = f.held
		switch {
		case private[f.call.Provider+"\x00"+cmp.Or(f.call.SessionID, f.call.SessionRef)]:
			f.call.State = CallPrivate
		case f.inputState == "not_recorded" || f.inputState == "unreadable":
			f.call.State = CallPrivate
		case f.stdin == "omitted" || f.inputState == "capture_disabled":
			f.call.State = CallCaptureOff
		case f.stdin != "string" || f.inputState != "captured":
			f.call.State = CallNoInput
		default:
			replayable[id] = f
			continue
		}
		if !each(f.call) {
			return nil
		}
	}
	if len(replayable) == 0 {
		return nil
	}
	stop := false
	err = d.EachTrace(TraceScan{Since: since, Until: until, Prefilter: func(header []byte) bool {
		if !bytes.Contains(header, []byte(`"stage":"`+trace.StageHookIn+`"`)) {
			return false
		}
		var h struct {
			InvocationID string `json:"hook_invocation_id"`
		}
		return json.Unmarshal(header, &h) == nil && replayable[h.InvocationID] != nil
	}}, func(line []byte) bool {
		var r struct {
			InvocationID string `json:"hook_invocation_id"`
			Detail       struct {
				Stdin json.RawMessage `json:"stdin"`
			} `json:"detail"`
		}
		if json.Unmarshal(line, &r) != nil {
			return true
		}
		f := replayable[r.InvocationID]
		if f == nil {
			return true
		}
		delete(replayable, r.InvocationID)
		var stdin string
		if json.Unmarshal(r.Detail.Stdin, &stdin) != nil || stdin == "" {
			f.call.State = CallNoInput
		} else {
			f.call.State, f.call.Payload = CallReplayable, []byte(stdin)
		}
		if !each(f.call) {
			stop = true
			return false
		}
		return true
	})
	if err != nil || stop {
		return err
	}
	// A row that went between the two passes (retention) is not replayable.
	for _, id := range order {
		if f := replayable[id]; f != nil {
			f.call.State = CallNoInput
			if !each(f.call) {
				return nil
			}
		}
	}
	return nil
}

// NewestTrace is the time of the newest trace row the store holds: how far
// the recorded history reaches. found is false for a store with none.
func (d *DB) NewestTrace() (at time.Time, found bool, err error) {
	var ns sql.NullInt64
	if err := d.sql.QueryRow(`SELECT MAX(ts_ns) FROM trace`).Scan(&ns); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, false, nil
		}
		return time.Time{}, false, wrap(err)
	}
	if !ns.Valid {
		return time.Time{}, false, nil
	}
	return time.Unix(0, ns.Int64).UTC(), true, nil
}
