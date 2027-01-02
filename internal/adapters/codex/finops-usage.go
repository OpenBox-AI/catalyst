package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"strconv"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
)

// Only numbers, native turn identity and model context are bound. Neither
// response_item bodies nor encrypted/summary reasoning can enter the ledger.
type finopsRolloutLine struct {
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
	Payload   *struct {
		Type   string `json:"type"`
		Model  string `json:"model"`
		TurnID string `json:"turn_id"`
		Info   *struct {
			Total *struct {
				Input      *int64 `json:"input_tokens"`
				Output     *int64 `json:"output_tokens"`
				CacheRead  *int64 `json:"cached_input_tokens"`
				CacheWrite *int64 `json:"cache_write_input_tokens"`
				Reasoning  *int64 `json:"reasoning_output_tokens"`
				Total      *int64 `json:"total_tokens"`
			} `json:"total_token_usage"`
			Last *struct {
				Input *int64 `json:"input_tokens"`
			} `json:"last_token_usage"`
		} `json:"info"`
	} `json:"payload"`
}

func parseFinopsRollout(raw []byte, cursor hookflow.FinopsSourceCursor) ([]finops.Observation, hookflow.FinopsSourceCursor) {
	next := cursor
	var observations []finops.Observation
	for offset := cursor.Offset; offset < cursor.Base+int64(len(raw)); {
		rest := raw[offset-cursor.Base:]
		end := bytes.IndexByte(rest, '\n')
		if end < 0 {
			break
		}
		lineEnd := offset + int64(end) + 1
		offset = lineEnd
		next.Offset = lineEnd
		// Most of a long chat is tool output; only these lines need decoding.
		if !bytes.Contains(rest[:end], []byte(`"total_token_usage"`)) && !bytes.Contains(rest[:end], []byte(`"turn_context"`)) {
			continue
		}
		var line finopsRolloutLine
		err := json.Unmarshal(rest[:end], &line)
		if err != nil || line.Payload == nil {
			continue
		}
		p := line.Payload
		if line.Type == "turn_context" {
			if next.Model != "" && p.Model != "" && next.Model != p.Model {
				next.Mixed = true
			}
			next.Model = p.Model
			if p.TurnID != "" {
				next.TurnID = p.TurnID
			}
		}
		if p.Info == nil || p.Info.Total == nil {
			continue
		}
		u := p.Info.Total
		current := finops.Tokens{Input: u.Input, Output: u.Output, CacheRead: u.CacheRead, CacheWrite: u.CacheWrite, Reasoning: u.Reasoning, Total: u.Total}
		if cursor.Anchor {
			next.Baseline = current
			next.BaselineOffset = lineEnd
			continue
		}
		unknownBaseline := next.Baseline.Input == nil && next.Baseline.Output == nil && next.Baseline.Total == nil
		delta, reset, changed := finopsDelta(current, next.Baseline)
		windowStart := next.BaselineOffset
		next.Baseline, next.BaselineOffset = current, lineEnd
		if !changed {
			continue
		}
		occurred, _ := time.Parse(time.RFC3339Nano, line.Timestamp)
		o := finops.Observation{SourceID: strconv.FormatInt(lineEnd, 10), WindowID: strconv.FormatInt(windowStart, 10) + ":" + strconv.FormatInt(lineEnd, 10), TurnID: next.TurnID, Granularity: "window", Model: next.Model, SourceTime: occurred, Raw: delta, CacheSemantics: "subset", Evidence: "metadata_only"}
		if unknownBaseline {
			o.Raw = finops.Tokens{}
			o.Overlap = "cumulative_baseline_unknown"
			o.Issues = []string{"initial_cumulative_baseline_unavailable"}
		}
		if reset {
			o.Raw = finops.Tokens{}
			o.Overlap = "cumulative_reset"
			o.Issues = []string{"cumulative_baseline_reset"}
		}
		if last := p.Info.Last; last != nil && last.Input != nil && o.Raw.Input != nil && *last.Input == *o.Raw.Input {
			o.Evidence = finops.EvidenceSingleRequest
		}
		if next.Mixed {
			o.Model = "mixed"
			o.Issues = append(o.Issues, "mixed_model_window")
		}
		observations = append(observations, o)
		next.Mixed = false
		if len(observations) >= hookflow.FinopsSourceBatch {
			break
		}
	}
	return observations, next
}

func finopsDelta(current, previous finops.Tokens) (finops.Tokens, bool, bool) {
	var reset, changed bool
	sub := func(now, before *int64) *int64 {
		if now == nil {
			return nil
		}
		// A newly appearing dimension has no established baseline. Keep unknown.
		if before == nil {
			changed = true
			return nil
		}
		if *now < *before {
			reset = true
			changed = true
			return nil
		}
		if *now != *before {
			changed = true
		}
		return finops.Ptr(*now - *before)
	}
	d := finops.Tokens{Input: sub(current.Input, previous.Input), Output: sub(current.Output, previous.Output), CacheRead: sub(current.CacheRead, previous.CacheRead), CacheWrite: sub(current.CacheWrite, previous.CacheWrite), Reasoning: sub(current.Reasoning, previous.Reasoning), Total: sub(current.Total, previous.Total)}
	// Missing baseline dimensions remain unknown. The caller separately marks
	// an entirely missing baseline as a nonadditive observation.
	if previous.Input == nil && previous.Output == nil && previous.Total == nil {
		changed = true
	}
	return d, reset, changed
}

func collectFinopsHook(hook HookName, ev *HookEvent) hookflow.FinopsCaptureResult {
	switch hook {
	case HookSessionStart, HookSubagentStart, HookUserPromptSubmit, HookStop, HookSubagentStop, HookSessionEnd:
	default:
		return hookflow.FinopsCaptureResult{Outcome: "not_applicable"}
	}
	if hook == HookSubagentStop && ev.AgentID == "" {
		return hookflow.FinopsCaptureResult{Outcome: "not_applicable"}
	}
	return hookflow.CollectFinopsSource(hookflow.FinopsSource{StartTurn: hook == HookUserPromptSubmit, NewSession: hook == HookSessionStart && (ev.Source == "startup" || ev.Source == "clear"), Provider: provider, SessionID: ev.SessionID, AgentID: ev.AgentID, TurnID: ev.TurnID, Checkout: ev.Cwd, Path: ev.TranscriptPath}, parseFinopsRollout)
}

// ProcessFinopsCollection parses queued native metadata outside the hook.
func ProcessFinopsCollection(ctx context.Context, req finops.CollectionRequest) error {
	return hookflow.ProcessFinopsCollection(ctx, req, parseFinopsRollout)
}
