package main

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"strings"
	"sync"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/sessionkey"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/identity"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proxy"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The relay in standalone: a standalone tool's relayed calls are recorded and
// inspected on this machine and never sent to an OpenBox server. The mode is per
// tool and re-read per record, so a machine with one tool in each mode sends
// only the cloud tool's records.

// A coding client can supply a session identifier with the chat prefix.
// Only the relay assigns a consumer tool name.
func chatRecord(ev client.DevEvent) bool {
	return sessionkey.IsChatKey(ev.SessionID) && (ev.Tool.Name == sessionkey.ChatSurfaceClaudeAI || ev.Tool.Name == sessionkey.ChatSurfaceGPT)
}

// Consumer chats follow the provider governing the corresponding host.
func recordProvider(ev client.DevEvent) string {
	if chatRecord(ev) {
		return string(sessionkey.ChatProvider(ev.SessionID))
	}
	return ev.Tool.Name
}

// deliverLocalOrRemote sends a cloud tool's record through remote and keeps a
// standalone tool's on this machine. lane and stage name the daemon in the
// local trace: the relay ("proxy", trace.StageRelay) or the telemetry
// receiver ("otel", trace.StageTelemetry).
func deliverLocalOrRemote(lane, stage string, remote func(context.Context, client.DevEvent) bool) func(context.Context, client.DevEvent) bool {
	return func(ctx context.Context, ev client.DevEvent) bool {
		capture := timelineCaptureFor(recordProvider(ev))
		evidence := hookflow.EventActivity(ctx, ev, lane, capture)
		if lane == "proxy" && chatRecord(ev) {
			if kind, ok := ev.Metadata["chat_client"].(string); ok && (kind == "browser" || kind == "desktop") {
				evidence.Activity.Tool = ev.Tool.Name + "-" + kind
			}
		}
		hookflow.CollectFinopsEvent(ctx, ev, evidence, "")
		trace.Emit(evidence)
		if toolStandalone(recordProvider(ev)) {
			ok := recordLocally(lane, stage, ev)
			traceTimelineDelivery(evidence, "recorded_local")
			return ok
		}
		ok := remote(ctx, hookflow.BindEventProvenance(ev, evidence))
		status := "queue_refused"
		if ok {
			status = "queued"
		}
		traceTimelineDelivery(evidence, status)
		return ok
	}
}

func traceTimelineDelivery(evidence trace.Record, status string) {
	evidence.Detail = nil
	evidence.Stage = "activity.delivery"
	evidence.Activity = &trace.ActivityEvidence{Version: 1, Kind: evidence.Activity.Kind, Source: evidence.Activity.Source, Tool: evidence.Activity.Tool, Delivery: status}
	trace.Emit(evidence)
}

func timelineCaptureFor(provider string) bool {
	switch provider {
	case "claude-code", "codex", "muse":
		capture, err := devconfig.ResolveContentCaptureFor(provider)
		return err == nil && capture
	}
	return false
}

// recordLocally writes one lane record to the local trace, the store
// `openbox trace <session>` and the desktop timeline read. Only the record's
// shape is kept, never prompt or reply content. It always succeeds: a trace
// write that fails is the trace's own problem, not a dropped record.
func recordLocally(lane, stage string, ev client.DevEvent) bool {
	trace.Emit(trace.Record{
		Provider:  recordProvider(ev),
		SessionID: ev.SessionID,
		RunID:     ev.RunID,
		EventID:   ev.EventID,
		EventType: string(ev.EventType),
		Lane:      lane,
		Stage:     stage,
		Outcome:   "recorded_local",
	})
	return true
}

// laneDID is the identity a lane record of tool is signed with: the local
// one for a standalone tool, which has no server identity, else the tool's
// own. Resolved per record, so a mode switch takes effect without a restart.
func laneDID(identities map[string]providerIdentity, tool string) func() string {
	return func() string {
		if toolStandalone(tool) {
			return localDID()
		}
		return identities[tool].DID
	}
}

const relayChatPromptShape = "claude-ai-browser-chat"
const relayClaudeActionShape = "claude-ai-action"

type promptCheck func(ctx context.Context, providerName, sessionRef, prompt string) bool

// inspectRelayedChatPrompt records Personal-mode browser findings on the
// inspector worker. The browser protocol has no coding hook for model context.
// The trace keeps the relay's chat key; Safety uses a file-safe session ref.
func inspectRelayedChatPrompt(ctx context.Context, r proxy.Request, check promptCheck) bool {
	if r.Shape != relayChatPromptShape && r.Shape != relayClaudeActionShape {
		return false
	}
	if !toolStandalone(r.Provider) {
		return true
	}
	var chat struct {
		Prompt   *string `json:"prompt"`
		Messages []struct {
			Author  struct{ Role string }
			Content struct{ Parts []json.RawMessage }
		}
	}
	outcome, reason := "local_allow", ""
	readable := false
	if !r.Undecodable && r.Shape == relayClaudeActionShape {
		id, prompt, ok := sessionkey.ClaudeAction(string(r.Body))
		if ok && r.SessionID == "chat:claude-ai:"+id && r.Provider == "claude-code" {
			chat.Prompt, readable = &prompt, true
		}
	} else if !r.Undecodable {
		readable = json.Unmarshal(r.Body, &chat) == nil
	}
	if r.Provider == "codex" && readable {
		chat.Prompt = nil
		if len(chat.Messages) > 0 {
			last := chat.Messages[len(chat.Messages)-1]
			if last.Author.Role == "user" {
				var text []string
				for _, raw := range last.Content.Parts {
					var part string
					if json.Unmarshal(raw, &part) == nil && part != "" {
						text = append(text, part)
					}
				}
				joined := strings.Join(text, "\n")
				chat.Prompt = &joined
			}
		}
	}
	if !readable || chat.Prompt == nil {
		outcome, reason = "unchecked", "body_not_readable"
	} else if prompt := strings.TrimSpace(*chat.Prompt); prompt == "" {
		outcome, reason = "not_checked", "empty_prompt"
	} else if check(ctx, r.Provider, strings.ReplaceAll(r.SessionID, ":", "-"), prompt) {
		outcome = "local_warn"
	}
	detail := map[string]any{"source": "relay_local"}
	if reason != "" {
		detail["reason"] = reason
	}
	trace.Emit(trace.Record{Provider: r.Provider, SessionID: r.SessionID, Lane: "proxy",
		Stage: trace.StageGateVerdict, Outcome: outcome, Detail: detail})
	return true
}

func safetyPromptCheck(ctx context.Context, providerName, sessionRef, prompt string) bool {
	return hookflow.ObserveBrowserATR(ctx, log.New(io.Discard, "", 0), providerName, sessionRef, prompt)
}

// cloudSweepers is the spool sweepers the relay starts: a sweeper delivers
// its tool's spool to the server, so a standalone tool's is left alone and
// its cloud-era backlog never leaves after the switch. Read at start; a mode
// switch reinstalls and restarts the relay.
func cloudSweepers(all ...hookflow.Sweeper) []hookflow.Sweeper {
	var out []hookflow.Sweeper
	for _, s := range all {
		if !toolStandalone(s.Provider) {
			out = append(out, s)
		}
	}
	return out
}

var (
	localDIDMu  sync.Mutex
	localDIDVal string
)

// localDID is this machine's local developer identity, the one standalone
// hooks record under, minted on first use. "" when it cannot be read; the
// emitter then skips the record and says why.
func localDID() string {
	localDIDMu.Lock()
	defer localDIDMu.Unlock()
	if localDIDVal != "" {
		return localDIDVal
	}
	home, err := devconfig.Home()
	if err != nil {
		return ""
	}
	id, err := identity.Ensure(home)
	if err != nil {
		return ""
	}
	localDIDVal = id.DeveloperDID
	return localDIDVal
}
