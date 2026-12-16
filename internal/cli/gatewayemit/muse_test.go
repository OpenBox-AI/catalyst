package gatewayemit

import (
	"context"
	"strings"
	"testing"
)

const museTestDID = "did:aip:00000000-0000-5000-a000-0000000000c3"

// museUserAgent is the shape Muse 1.4.15 sends on its model calls.
const museUserAgent = "muse-build/1.4.15 (macos; arm64)"

// museHeaders is a Muse model call's identifying headers, in the measured
// shape: the thread id is the session, the user-agent is Muse's own signal.
func museHeaders(thread string) map[string]string {
	return map[string]string{
		"X-Tbh-Thread-Id":       thread,
		"X-Tbh-Root-Session-Id": thread,
		"X-Tbh-Session-Id":      thread,
		"X-Tbh-Agent-Role":      "main",
		"X-Client-Id":           "tbh:exec",
		"User-Agent":            museUserAgent,
		"Accept":                "text/event-stream",
	}
}

// newMuseRig is the multi-provider rig with a Muse lane, elected or not.
func newMuseRig(museElected bool, parentOf func(string) string) *multiProviderRig {
	r := newMultiProviderRig(true, codexTestDID)
	r.em.Providers["muse"] = ProviderLane{
		DID:         func() string { return museTestDID },
		Elected:     func() bool { return museElected },
		ElectedName: func() string { return "telemetry" },
		ParentOf:    parentOf,
	}
	return r
}

// TestMuseCallOnTheSharedHostIsRecordedUnderItsThreadID: a Muse model call
// carrying its thread id and Muse's own user-agent is Muse's, signed by Muse's
// identity, under the Muse session id, with its bodies.
func TestMuseCallOnTheSharedHostIsRecordedUnderItsThreadID(t *testing.T) {
	r := newMuseRig(true, nil)
	c := relayedCall("https://api.meta.ai/v1/responses", museHeaders("muse-session-1"))
	c.RequestBody = `{"model":"muse-spark","input":[]}`
	c.ResponseBody = "event: response.completed\ndata: {\"type\":\"response.completed\"}\n\n"
	r.em.Emit(context.Background(), c)

	evs := r.delivery.forSession("muse-session-1")
	if len(evs) != 2 {
		t.Fatalf("recorded %d events for the Muse session, want the pair (verbose: %s)", len(evs), r.verbose)
	}
	for _, ev := range evs {
		if ev.Tool.Name != "muse" || ev.DeveloperDID != museTestDID {
			t.Errorf("event is %s signed %s, want muse signed %s", ev.Tool.Name, ev.DeveloperDID, museTestDID)
		}
		if ev.AgentID != "" {
			t.Errorf("a Muse call carries Claude Code's agent id %q", ev.AgentID)
		}
		if ev.Metadata != nil {
			t.Errorf("a main-session call carries fold metadata %v", ev.Metadata)
		}
	}
	if evs[0].Span.RequestBody == "" || evs[1].Span.ResponseBody == "" {
		t.Error("a Muse model call lost its bodies")
	}
}

// TestMuseAttributionTable: on api.meta.ai, which all three providers' rows
// list, the carrier decides, and nothing is guessed.
func TestMuseAttributionTable(t *testing.T) {
	for _, tc := range []struct {
		name     string
		headers  map[string]string
		wantTool string // "" = nothing recorded
		wantSkip string
	}{
		{"muse carrier and user-agent", museHeaders("m-1"), "muse", ""},
		{"muse thread id without muse's user-agent", map[string]string{"X-Tbh-Thread-Id": "m-2", "X-Client-Id": "tbh:exec"}, "", "no_provider_carrier"},
		{"claude code's carrier", map[string]string{"X-Claude-Code-Session-Id": "cc-1"}, "claude-code", ""},
		{"claude code's carrier with a stray muse thread id", map[string]string{"X-Claude-Code-Session-Id": "cc-2", "X-Tbh-Thread-Id": "m-3"}, "claude-code", ""},
		{"codex's carrier and originator", map[string]string{"X-Client-Request-Id": "th-1", "Originator": "codex_cli_rs"}, "codex", ""},
		{"no carrier", map[string]string{"User-Agent": museUserAgent}, "", "no_provider_carrier"},
		{"muse and claude code carriers", func() map[string]string {
			h := museHeaders("m-4")
			h["X-Claude-Code-Session-Id"] = "cc-3"
			return h
		}(), "", "ambiguous_carrier"},
		{"muse and codex carriers", func() map[string]string {
			h := museHeaders("m-5")
			h["X-Client-Request-Id"] = "th-2"
			h["Originator"] = "codex_cli_rs"
			return h
		}(), "", "ambiguous_carrier"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newMuseRig(true, nil)
			r.em.Emit(context.Background(), relayedCall("https://api.meta.ai/v1/responses", tc.headers))

			var tools []string
			r.delivery.mu.Lock()
			for _, evs := range r.delivery.events {
				for _, ev := range evs {
					tools = append(tools, ev.Tool.Name)
				}
			}
			r.delivery.mu.Unlock()
			if tc.wantTool == "" {
				if len(tools) != 0 {
					t.Errorf("recorded %v, want nothing", tools)
				}
				if !strings.Contains(r.verbose.String(), tc.wantSkip) {
					t.Errorf("the skip does not name %q: %s", tc.wantSkip, r.verbose)
				}
				return
			}
			if len(tools) != 2 || tools[0] != tc.wantTool || tools[1] != tc.wantTool {
				t.Errorf("recorded %v, want the %s pair", tools, tc.wantTool)
			}
		})
	}
}

// TestMuseCallIsSkippedWhileTelemetryIsItsProducer: the relay records a Muse
// call only once it is Muse's elected producer; until then it is quiet.
func TestMuseCallIsSkippedWhileTelemetryIsItsProducer(t *testing.T) {
	r := newMuseRig(false, nil)
	r.em.Emit(context.Background(), relayedCall("https://api.meta.ai/v1/responses", museHeaders("m-6")))
	if r.delivery.any() {
		t.Error("an unelected Muse call was recorded")
	}
	if r.warnings.Len() != 0 {
		t.Errorf("another lane winning is healthy and must be quiet: %q", r.warnings.String())
	}
	if !strings.Contains(r.verbose.String(), "not_elected") && !strings.Contains(r.verbose.String(), "another lane") {
		t.Errorf("verbose log does not say another lane produces it: %q", r.verbose.String())
	}
}

// TestMuseSubagentCallFoldsIntoItsRecordedParent: a subagent's call lands in
// the session the hook path recorded as its parent, marked as a subagent's,
// the way the telemetry lane records the same call; a session with no
// recorded parent stays its own.
func TestMuseSubagentCallFoldsIntoItsRecordedParent(t *testing.T) {
	parents := map[string]string{"child-1": "parent-1", "bad-parent": "../escape"}
	r := newMuseRig(true, func(child string) string { return parents[child] })

	child := museHeaders("child-1")
	child["X-Tbh-Agent-Role"] = "reminder:skill-reminder"
	child["X-Tbh-Parent-Thread-Id"] = "parent-1"
	child["X-Tbh-Root-Session-Id"] = "parent-1"
	r.em.Emit(context.Background(), relayedCall("https://api.meta.ai/v1/responses", child))
	r.em.Emit(context.Background(), relayedCall("https://api.meta.ai/v1/responses", museHeaders("unlinked-1")))
	r.em.Emit(context.Background(), relayedCall("https://api.meta.ai/v1/responses", museHeaders("bad-parent")))

	folded := r.delivery.forSession("parent-1")
	if len(folded) != 2 {
		t.Fatalf("parent session holds %d events, want the child's pair", len(folded))
	}
	for _, ev := range folded {
		if ev.Metadata["agent_type"] != "subagent" {
			t.Errorf("a folded call carries metadata %v, want agent_type=subagent", ev.Metadata)
		}
	}
	if got := r.delivery.forSession("child-1"); len(got) != 0 {
		t.Errorf("the child's own session also holds %d events", len(got))
	}
	if got := r.delivery.forSession("unlinked-1"); len(got) != 2 {
		t.Errorf("an unlinked session holds %d events, want its own pair", len(got))
	}
	if got := r.delivery.forSession("bad-parent"); len(got) != 2 {
		t.Errorf("a session whose recorded parent is unusable holds %d events, want its own pair", len(got))
	}
}

// TestMuseServiceCallsArePassedThroughAndNeverRecorded: Muse's key, model
// list and telemetry upload share the model host and may carry its carrier,
// but they are not model calls and nothing of them is recorded.
func TestMuseServiceCallsArePassedThroughAndNeverRecorded(t *testing.T) {
	for _, path := range []string{"/muse-code/key", "/muse-code/models", "/muse-code/telemetry/logs", "/muse-code/telemetry/traces"} {
		r := newMuseRig(true, nil)
		r.em.Emit(context.Background(), relayedCall("https://api.meta.ai"+path, museHeaders("m-7")))
		if r.delivery.any() {
			t.Errorf("%s was recorded", path)
		}
		if !strings.Contains(r.verbose.String(), "not a model call") {
			t.Errorf("%s: the skip gives no reason: %s", path, r.verbose)
		}
		if r.warnings.Len() != 0 {
			t.Errorf("%s warned: %s", path, r.warnings)
		}
	}
}

// TestMuseServicePathsAreHostScoped: /muse-code/ means Muse's service only on
// Muse's host; anywhere else it is an unknown path like any other, and no
// Muse service path keeps a body.
func TestMuseServicePathsAreHostScoped(t *testing.T) {
	if got := classifyPath("https://api.meta.ai/muse-code/key"); got != ClassToolService {
		t.Errorf("api.meta.ai /muse-code/key = %v, want ClassToolService", got)
	}
	if got := classifyPath("https://API.META.AI:443/muse-code/telemetry/logs"); got != ClassToolService {
		t.Errorf("upper-case host with port = %v, want ClassToolService", got)
	}
	if got := classifyPath("https://example.com/muse-code/key"); got != ClassUnknown {
		t.Errorf("another host's /muse-code/key = %v, want ClassUnknown", got)
	}
	if got := classifyPath("https://api.meta.ai/v1/responses"); got != ClassCompletion {
		t.Errorf("Muse's model call = %v, want ClassCompletion", got)
	}
	if CapturesBodyAt("api.meta.ai", "/muse-code/key") {
		t.Error("Muse's key call keeps a body")
	}
	if !CapturesBodyAt("api.meta.ai", "/v1/responses") {
		t.Error("Muse's model call keeps no body")
	}
	if got := RequestShape("api.meta.ai", "/v1/responses"); got != ShapeResponses {
		t.Errorf("Muse's model call shape = %q, want responses", got)
	}
}
