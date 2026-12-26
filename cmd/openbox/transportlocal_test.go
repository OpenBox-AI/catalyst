package main

import (
	"context"
	"net/url"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/sessionkey"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/proxy"
)

func TestPersonalBrowserPromptInspection(t *testing.T) {
	for _, tc := range []struct {
		name, shape, body, wantPrompt string
		personal, undecodable         bool
	}{
		{"Personal browser chat", relayChatPromptShape, `{"prompt":" hello "}`, "hello", true, false},
		{"Organization browser chat", relayChatPromptShape, `{"prompt":"hello"}`, "", false, false},
		{"Personal coding model call", "messages", `{"prompt":"injected context"}`, "", true, false},
		{"unknown body", relayChatPromptShape, "not json", "", true, false},
		{"unreadable encoding", relayChatPromptShape, `{"prompt":"hello"}`, "", true, true},
		{"missing prompt", relayChatPromptShape, `{"model":"m"}`, "", true, false},
		{"empty prompt", relayChatPromptShape, `{"prompt":" "}`, "", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.personal {
				seedStandaloneWithCredentials(t)
			} else {
				isolateHomeOnly(t)
			}
			c := chatCapturedCall(testChatConv)
			u, err := url.Parse(c.HTTPURL)
			if err != nil {
				t.Fatal(err)
			}
			sid, ok := sessionkey.ResolveChat(u.Host, u.Path)
			if !ok {
				t.Fatal("invalid chat fixture")
			}
			var checked []string
			inspectRelayedChatPrompt(context.Background(), proxy.Request{
				Provider: "claude-code", SessionID: sid, Shape: tc.shape, Body: []byte(tc.body), Undecodable: tc.undecodable,
			}, func(_ context.Context, provider, sessionRef, prompt string) bool {
				if provider != "claude-code" || sessionRef != "chat-claude-ai-"+testChatConv {
					t.Fatalf("incorrect chat attribution: %q / %q", provider, sessionRef)
				}
				checked = append(checked, prompt)
				return true
			})
			if tc.wantPrompt == "" {
				if len(checked) != 0 {
					t.Fatalf("unexpected browser prompt inspection of %q", checked)
				}
			} else if len(checked) != 1 || checked[0] != tc.wantPrompt {
				t.Fatalf("checked %q, want %q once", checked, tc.wantPrompt)
			}
		})
	}
}

// The relay's spool sweepers deliver to the server, so a standalone tool's
// is not started: its cloud-era backlog must not leave after the switch.
func TestRelaySweepsOnlyCloudToolSpools(t *testing.T) {
	seedStandaloneWithCredentials(t) // claude-code standalone, codex not installed
	got := cloudSweepers(
		hookflow.Sweeper{Provider: "claude-code"},
		hookflow.Sweeper{Provider: "codex"},
	)
	if len(got) != 1 || got[0].Provider != "codex" {
		t.Errorf("sweepers started for %+v, want codex only", got)
	}
}

func TestDeliverLocalOrRemoteKeepsStandaloneRecordsHere(t *testing.T) {
	seedStandaloneWithCredentials(t)
	remote := 0
	deliver := deliverLocalOrRemote("proxy", "relay", func(context.Context, client.DevEvent) bool { remote++; return true })

	chat := client.DevEvent{SessionID: "chat:claude-ai:abc", EventType: client.EventModelCallRequested}
	chat.Tool.Name = "claude-ai"
	cli := client.DevEvent{SessionID: "sess-1", EventType: client.EventModelCallRequested}
	cli.Tool.Name = "claude-code"
	for _, ev := range []client.DevEvent{chat, cli} {
		if !deliver(context.Background(), ev) {
			t.Errorf("a standalone record was reported undelivered: %+v", ev)
		}
	}
	if remote != 0 {
		t.Errorf("%d standalone record(s) were sent to the server path", remote)
	}

	codex := client.DevEvent{SessionID: "thread-1"}
	codex.Tool.Name = "codex"
	deliver(context.Background(), codex)
	if remote != 1 {
		t.Errorf("a cloud tool's record reached the server path %d time(s), want 1", remote)
	}
}

// The telemetry receiver uses the same split as the relay: in standalone the
// telemetry lane stays and records a standalone tool's model calls here.
func TestTelemetryDeliveryKeepsStandaloneRecordsHere(t *testing.T) {
	seedStandaloneWithCredentials(t) // claude-code standalone, codex cloud
	remote := 0
	deliver := deliverLocalOrRemote("otel", "telemetry", func(context.Context, client.DevEvent) bool { remote++; return true })

	cc := client.DevEvent{SessionID: "sess-1", EventType: client.EventModelCallRequested}
	cc.Tool.Name = "claude-code"
	if !deliver(context.Background(), cc) {
		t.Error("a standalone telemetry record was reported undelivered")
	}
	if remote != 0 {
		t.Errorf("a standalone telemetry record reached the server path %d time(s)", remote)
	}
	codex := client.DevEvent{SessionID: "thread-1"}
	codex.Tool.Name = "codex"
	deliver(context.Background(), codex)
	if remote != 1 {
		t.Errorf("a cloud tool's telemetry record reached the server path %d time(s), want 1", remote)
	}
	if did := laneDID(nil, "claude-code")(); did == "" || did != localDID() {
		t.Errorf("a standalone tool's lane DID = %q, want the local identity %q", did, localDID())
	}
}

func TestPersonalChatGPTOnlyInspectsTheLatestUserText(t *testing.T) {
	isolateHomeOnly(t)
	t.Setenv("OPENBOX_MODE", "standalone")
	var seen []string
	check := func(_ context.Context, p, ref, prompt string) bool {
		if p != "codex" || ref != "chat-chatgpt-"+testChatConv {
			t.Fatalf("incorrect owner or scope: %s %s", p, ref)
		}
		seen = append(seen, prompt)
		return false
	}
	for _, body := range []string{
		`{"messages":[{"author":{"role":"assistant"},"content":{"parts":["prior"]}},{"author":{"role":"user"},"content":{"parts":["hello",{"asset":"ignored"},"there"]}}]}`,
		`{"prompt":"other surface","messages":[{"author":{"role":"assistant"},"content":{"parts":["prior"]}}]}`,
	} {
		inspectRelayedChatPrompt(context.Background(), proxy.Request{Shape: relayChatPromptShape, Provider: "codex", SessionID: "chat:chatgpt:" + testChatConv, Body: []byte(body)}, check)
	}
	if len(seen) != 1 || seen[0] != "hello\nthere" {
		t.Fatalf("unexpected inspected text: %q", seen)
	}
}
