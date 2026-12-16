package hookflow

import (
	"context"
	"math/big"
	"path/filepath"
	"strconv"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/finops"
	"github.com/openbox-ai/openbox-shift-left/internal/launchcontext"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// CollectFinopsEvent is called once at the producer, before delivery. Evidence
// is the live allowlisted projection, never a replay of expiring trace files.
func CollectFinopsEvent(ctx context.Context, ev client.DevEvent, evidence trace.Record, checkout string) {
	defer func() { _ = recover() }()
	if lms.InferenceChild() || evidence.Activity == nil || evidence.Provider == "" || ev.SessionID == "" {
		return
	}
	if ev.EventType != client.EventPromptSubmitted && ev.EventType != client.EventTurnCompleted && ev.EventType != client.EventModelCallFinished {
		return
	}
	if evidence.Lane == "hook" && (evidence.Provider == "claude-code" || evidence.Provider == "codex") && ev.EventType != client.EventPromptSubmitted {
		return
	}
	// Local capture is permanent. The per-tool finops key governs only the
	// turn event sent to core, which the adapters gate on their own.
	store, err := openFinopsHookStore()
	if err != nil {
		return
	}
	defer store.Close()
	status, err := store.Status()
	if err != nil {
		return
	}
	if checkout == "" {
		if launch, ok := launchcontext.FromContext(ctx); ok && launch.Provider == evidence.Provider {
			checkout = launch.Checkout
		}
	}
	if checkout != "" {
		checkout, err = filepath.Abs(checkout)
		if err != nil {
			return
		}
	}
	if ev.EventType == client.EventPromptSubmitted {
		origin := TraceActivityFrom(ctx)
		if !origin.FinopsPromptEligible || origin.ContentPrivate {
			return
		}
		queueFinopsPrompt(store, status, ev, evidence, checkout)
		return
	}
	if ev.EventType != client.EventTurnCompleted && ev.EventType != client.EventModelCallFinished {
		return
	}
	// Native source readers own Claude/Codex hook accounting. Their metadata
	// preserves nulls and native IDs that the legacy mapped turn cannot carry.
	if evidence.Lane == "hook" && (evidence.Provider == "claude-code" || evidence.Provider == "codex") {
		return
	}
	o := finopsEventObservation(ev, evidence)
	o.Epoch = status.Epoch
	o.Checkout = checkout
	enqueueFinopsCollection(store, finops.CollectionRequest{Kind: "observation", SessionRef: evidence.SessionRef, Epoch: status.Epoch, Provider: evidence.Provider, SessionID: ev.SessionID, Checkout: checkout, Observation: &o})
}

func finopsEventObservation(ev client.DevEvent, r trace.Record) finops.Observation {
	identity := r.RequestID
	if identity == "" {
		identity = r.ActivityID
	}
	if identity == "" {
		identity = ev.EventID
	}
	o := finops.Observation{ID: finopsHash(r.Provider + "\x00" + ev.SessionID + "\x00" + r.SessionRef + "\x00" + r.Lane + "\x00" + identity), Provider: r.Provider, Tool: r.Provider, SessionID: ev.SessionID, SessionRef: r.SessionRef, RunID: ev.RunID, Lane: r.Lane, SourceID: r.Lane, NativeID: identity, Granularity: "call", Model: ev.Model, Purpose: "coding", SourceTime: r.OccurredAt, ObservedAt: time.Now().UTC(), Evidence: "normalized_event_metadata"}
	o.CanonicalID = o.ID
	if o.SourceTime.IsZero() {
		o.SourceTime = o.ObservedAt
		o.Issues = append(o.Issues, "source_time_unreported")
	}
	if r.Correlation != nil {
		o.TurnID = r.Correlation.TurnID
		o.ParentID = r.Correlation.ParentID
	}
	if r.Activity.Usage != nil {
		o.Granularity = r.Activity.Usage.Scope
		// Cache accounting comes from whoever read the usage; an undeclared
		// one leaves cache counts unpriced rather than mispriced.
		o.CacheSemantics = r.Activity.Usage.CacheSemantics
	}
	if ev.SessionRollup {
		o.Granularity = "session"
		o.Model = "mixed"
	}
	ptr := func(v *int) *int64 {
		if v == nil {
			return nil
		}
		return finops.Ptr(int64(*v))
	}
	if t := ev.Tokens; t != nil {
		o.Raw = finops.Tokens{Input: ptr(t.Input), Output: ptr(t.Output), CacheRead: ptr(t.CacheRead), CacheWrite: ptr(t.CacheCreationInput), Total: ptr(t.Total)}
	}
	if ev.Cost != nil {
		o.Reported = FinopsReportedMoney(strconv.FormatFloat(ev.Cost.Amount, 'f', -1, 64), ev.Cost.Currency)
		if o.Reported == nil {
			o.Issues = append(o.Issues, "reported_cost_not_representable")
		}
	}

	if r.Correlation != nil && r.Correlation.RequestIdentity == "synthetic_observation" {
		o.Overlap = "synthetic_observation"
		o.Granularity = "observation"
		o.NativeID = ""
	} else if r.Lane != "hook" && (r.Provider == "claude-code" || r.Provider == "codex") {
		// Request IDs do not prove coverage equality with transcript message IDs.
		o.Overlap = "hook_model_overlap_unresolved"
	}
	if ev.Tokens == nil && ev.Cost == nil {
		o.Overlap = "usage_unreported"
		o.Granularity = "observation"
	}
	return o
}

func queueFinopsPrompt(store *finops.Store, status finops.Status, ev client.DevEvent, r trace.Record, checkout string) {
	if checkout == "" {
		return
	}
	if r.Correlation != nil && r.Correlation.ParentID != "" {
		return
	}
	content, ok := r.Detail["content"].(map[string]trace.ContentField)
	if !ok {
		return
	}
	field := content["prompt"]
	// Capture-off/private/unchecked prompts create no retained classification
	// text; manual labels and metadata accounting remain available.
	if field.State != "captured" || field.Value == nil {
		return
	}
	safe := trace.CaptureField(*field.Value, true, true)
	if safe.Value == nil {
		return
	}
	contextText := TruncateBytes(*safe.Value, 8<<10)
	if contextText == "" {
		return
	}
	boundary := ""
	if r.Correlation != nil {
		boundary = r.Correlation.TurnID
	}
	enqueueFinopsCollection(store, finops.CollectionRequest{Kind: "prompt", Epoch: status.Epoch, Provider: r.Provider, SessionRef: r.SessionRef, EvidencePolicy: "capture_permitted_nonprivate", SessionID: ev.SessionID, TurnID: boundary, Checkout: checkout, Context: contextText})
}

// FinopsReportedMoney preserves a source decimal exactly. Unsupported currency
// or precision remains unknown; silently rounding would invent source evidence.
func FinopsReportedMoney(decimal, currency string) *finops.Money {
	if len(decimal) > 128 || len(currency) != 3 {
		return nil
	}
	amount, ok := new(big.Rat).SetString(decimal)
	if !ok || amount.Sign() < 0 {
		return nil
	}
	amount.Mul(amount, big.NewRat(1_000_000_000, 1))
	if !amount.IsInt() || !amount.Num().IsInt64() {
		return nil
	}
	return &finops.Money{Currency: currency, Nanos: amount.Num().Int64(), Source: "provider_reported"}
}
