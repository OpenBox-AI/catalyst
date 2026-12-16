package hookflow

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/launchcontext"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

func TestTimelineMissingContentIsExplicit(t *testing.T) {
	for _, capture := range []bool{false, true} {
		for _, event := range []client.EventType{client.EventPromptSubmitted, client.EventToolCall, client.EventToolResult, client.EventTurnStarted, client.EventTurnCompleted} {
			a := NewTraceActivity("muse", "PostToolUse")
			a.SessionID, a.SessionRef = "native", "sref1_reference"
			r := EventActivity(WithTraceActivity(context.Background(), a), client.DevEvent{SessionID: "native", EventType: event}, "hook", capture)
			field := "input"
			if event == client.EventPromptSubmitted {
				field = "prompt"
			}
			if event == client.EventToolResult {
				field = "output"
			}
			want := "not_recorded"
			if !capture {
				want = "capture_disabled"
			}
			if r.Activity.Content[field].State != want {
				t.Fatalf("%s capture=%v: missing availability", event, capture)
			}
		}
	}
}

func TestTimelineModelWithholdingPreservesAvailability(t *testing.T) {
	for _, capture := range []bool{false, true} {
		for _, span := range []bool{false, true} {
			for _, private := range []bool{false, true} {
				t.Run(fmt.Sprintf("capture=%v/span=%v/private=%v", capture, span, private), func(t *testing.T) {
					t.Setenv(devconfig.EnvContentCapture, strconv.FormatBool(capture))
					dir := t.TempDir()
					t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir}))
					a := NewTraceActivity("muse", "Stop")
					a.SessionID, a.SessionRef = "native", "sref1_"+strings.Repeat("a", 64)
					a.ContentPrivate = private
					ev := client.DevEvent{SessionID: "native", EventType: client.EventTurnCompleted, Content: &client.Content{Output: "withheld-canary"}}
					if span {
						ev.Content = nil
						ev.Span = &client.Span{RequestBody: "withheld-canary", ResponseBody: "withheld-canary"}
					}
					before, _ := json.Marshal(ev)
					a.Local(ev, private) // either explicit withholding or invocation privacy
					rows, _, err := trace.Read(dir, nil)
					if err != nil || len(rows) != 1 {
						t.Fatalf("rows=%d err=%v", len(rows), err)
					}
					want := "not_recorded"
					if !capture {
						want = "capture_disabled"
					}
					for _, field := range []string{"input", "output"} {
						if got := rows[0].Activity.Content[field].State; got != want {
							t.Errorf("%s availability=%s want %s", field, got, want)
						}
					}
					raw, _ := json.Marshal(rows[0])
					if strings.Contains(string(raw), "withheld-canary") {
						t.Fatal("withheld content leaked")
					}
					after, _ := json.Marshal(ev)
					if string(before) != string(after) {
						t.Fatal("caller event mutated")
					}
				})
			}
		}
	}
	a := NewTraceActivity("muse", "Stop")
	a.SessionID, a.SessionRef = "native", "sref1_"+strings.Repeat("a", 64)
	r := EventActivity(WithTraceActivity(context.Background(), a), client.DevEvent{SessionID: "native", EventType: client.EventTurnCompleted, Content: &client.Content{}}, "hook", true)
	if r.Activity.Content["output"].State != "provider_unreported" {
		t.Fatal("genuine omission changed")
	}
}

func TestTimelineHookTurnPreservesReportedOutput(t *testing.T) {
	a := NewTraceActivity("muse", "Stop")
	a.SessionID, a.SessionRef = "native", "sref1_reference"
	r := EventActivity(WithTraceActivity(context.Background(), a), client.DevEvent{SessionID: "native", EventType: client.EventTurnCompleted, Content: &client.Content{Output: "reported reply"}}, "hook", true)
	b, _ := json.Marshal(r.Detail)
	if r.Activity.Content["output"].State != "captured" || !strings.Contains(string(b), "reported reply") {
		t.Fatal("reported turn reply lost")
	}
}

func TestTimelineLaneRetainsTimingAndOriginalThread(t *testing.T) {
	// Lane records look up hook pins; never read the developer's own home.
	t.Setenv(devconfig.EnvHome, t.TempDir())
	ev := client.DevEvent{SessionID: "parent", EventType: client.EventTurnCompleted, Tool: client.Tool{Name: "muse"}, GatewayRequestID: "request", StartedAt: "2026-11-14T00:00:00Z", EndedAt: "2026-11-14T00:00:00.012Z"}
	ctx := trace.WithOrigin(context.Background(), trace.Origin{Provider: "muse", ThreadID: "child", ParentID: "parent"})
	r := EventActivity(ctx, ev, "gateway", false)
	if r.Activity.Timing == nil || r.Activity.Timing.Scope != "call" || r.Activity.Timing.Value != 12 || r.Correlation.ThreadID != "child" || r.Correlation.ParentID != "parent" {
		t.Fatal("native duration or original thread lost")
	}
}

func TestTimelineModelEvidenceIsLocalAndAllowlisted(t *testing.T) {
	// Lane records look up hook pins; never read the developer's own home.
	t.Setenv(devconfig.EnvHome, t.TempDir())
	n := 17
	ev := client.DevEvent{EventID: "event", SessionID: "native", EventType: client.EventTurnCompleted, Tool: client.Tool{Name: "codex"}, OtelRequestID: "call", Model: "gpt-test", Tokens: &client.Tokens{Input: &n}, Span: &client.Span{ResponseBody: "heuristic-content", ResponseHeaders: map[string]string{"Authorization": "private-header"}}, Metadata: map[string]any{"private": "private-metadata"}}
	before, _ := json.Marshal(ev)
	ctx := launchcontext.WithContext(context.Background(), launchcontext.Context{ID: "launch", Provider: "codex", Bindings: map[string]string{"native": "sref1_reference"}})
	r := EventActivity(ctx, ev, "otel", true)
	if r.SessionRef != "sref1_reference" || r.Activity.Model != "gpt-test" || r.Activity.Usage.Scope != "observation" || *r.Activity.Usage.Input != 17 {
		t.Fatal("model facts missing")
	}
	if r.Activity.Content["output"].State != "not_recorded" {
		t.Fatal("heuristic body asserted as exact call content")
	}
	raw, _ := json.Marshal(r)
	for _, secret := range []string{"private-header", "private-metadata", "heuristic-content"} {
		if strings.Contains(string(raw), secret) {
			t.Fatal("unallowlisted data in local evidence")
		}
	}
	after, _ := json.Marshal(ev)
	if string(before) != string(after) {
		t.Fatal("remote event mutated")
	}
	r = EventActivity(context.Background(), ev, "otel", true)
	if r.SessionRef != "" {
		t.Fatal("native ID guessed into scope")
	}
}

func TestTimelineCaptureIsExplicitPerProvider(t *testing.T) {
	for _, capture := range []bool{true, false} {
		a := NewTraceActivity("muse", "PostToolUse")
		a.SessionRef = "sref1_reference"
		a.SessionID = "native"
		ev := client.DevEvent{EventID: "event", SessionID: "native", EventType: client.EventToolResult, Tool: client.Tool{Name: "muse"}, Content: &client.Content{ToolOutput: "private-output"}}
		r := EventActivity(WithTraceActivity(context.Background(), a), ev, "hook", capture)
		b, _ := json.Marshal(r)
		if strings.Contains(string(b), "private-output") != capture {
			t.Fatal("capture decision crossed providers")
		}
		if r.Activity.Execution != "result_received" {
			t.Fatal("unreported result claimed success")
		}
	}
}

func TestCommitActivityKeepsOnlyStructuralHashes(t *testing.T) {
	sha := strings.Repeat("a", 40)
	ev := client.DevEvent{EventType: client.EventCommitCreated, Metadata: map[string]any{
		"commit_sha": sha, "tree_sha": strings.Repeat("b", 64), "branch": "private-branch", "repo": "private-repo", "message": "private-message",
	}}
	r := EventActivity(context.Background(), ev, "hook", false)
	commit := r.Detail["commit"].(map[string]any)
	if len(commit) != 2 || commit["commit_sha"] != sha {
		t.Fatalf("commit facts lost: %v", commit)
	}
	raw, _ := json.Marshal(r)
	if strings.Contains(string(raw), "private-") {
		t.Fatal("commit metadata leaked into local trace")
	}
	ev.Metadata["commit_sha"] = strings.Repeat("z", 40)
	ev.Metadata["tree_sha"] = "short"
	r = EventActivity(context.Background(), ev, "hook", false)
	if len(r.Detail["commit"].(map[string]any)) != 0 {
		t.Fatal("invalid hashes were recorded")
	}
}
