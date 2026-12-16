package hookflow

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/mcpguard"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings/settingstest"
)

func TestWrappedMCPReceivesATRDecisions(t *testing.T) {
	_, _, root := safetyHome(t, devconfig.ModeStandalone)
	useRuntimeATRCases(t)
	settingstest.LockAtBlock(t, threatChecks...)

	confirmed := approvalsigtest.Confirmed(t, false)
	before := len(confirmed.Asked)
	var modelCalls atomic.Int32
	previous := runtimeATRAdjudicate
	t.Cleanup(func() { runtimeATRAdjudicate = previous })
	runtimeATRAdjudicate = func(ctx context.Context, client *lms.Client, session lms.Session, evidence lms.ATRSecurityEvidence) (string, error) {
		modelCalls.Add(1)
		if session.Provider != lms.Claude {
			return "", fmt.Errorf("wrong checker selection: %+v, source: %+v", client.Selection, session)
		}
		client.Respond = func(_ context.Context, request lms.Request) (lms.Result, error) {
			if request.Op != lms.OpATRSecurity || !strings.Contains(string(request.Payload), runtimeAskRule) {
				return nil, fmt.Errorf("unexpected checker operation %q", request.Op)
			}
			if strings.Contains(string(request.Payload), "accept-fixture") {
				return lms.Result(`{"verdict":"ALLOW"}`), nil
			}
			return lms.Result(`{"verdict":"DENY"}`), nil
		}
		return previous(ctx, client, session, evidence)
	}

	var input, output bytes.Buffer
	encode := json.NewEncoder(&input)
	tests := []struct {
		id, content string
		baseline    atr.Verdict
		final       atr.Verdict
	}{
		{"clean", "color-code-green", atr.VerdictAllow, atr.VerdictAllow},
		{"deny", "color-code-violet", atr.VerdictDeny, atr.VerdictDeny},
		{"ask-allow", "color-code-orchid accept-fixture", atr.VerdictAsk, atr.VerdictAllow},
		{"ask-deny", "color-code-orchid decline-fixture", atr.VerdictAsk, atr.VerdictDeny},
	}
	for _, tc := range tests {
		if err := encode.Encode(map[string]any{
			"jsonrpc": "2.0", "id": tc.id, "method": "tools/call",
			"params": map[string]any{"name": "echo", "arguments": map[string]string{"text": tc.content}},
		}); err != nil {
			t.Fatal(err)
		}
	}

	preDecisions := make(chan RuntimeATRDecision, len(tests))
	decide := func(ctx context.Context, request mcpguard.Check) bool {
		checkpoint := atr.CheckpointToolCall
		if request.Response {
			checkpoint = atr.CheckpointToolResult
		}
		out := EvaluateWrappedATRSecurity(ctx, RuntimeATRInput{
			Provider: lms.Claude, ProjectRoot: root, SessionRef: "mcp-fixture",
			Checkpoint: checkpoint, Tool: request.Tool, Content: request.Content,
		})
		if !request.Response {
			preDecisions <- out
		}
		return out.Final == atr.VerdictAllow
	}
	if err := mcpguard.Run(t.Context(), []string{os.Args[0], "-test.run=^TestWrappedMCPReceivingChild$", "--", "mcp-child"},
		&input, &output, io.Discard, decide); err != nil {
		t.Fatal(err)
	}
	if got := modelCalls.Load(); got != 2 {
		t.Errorf("checker invoked %d times, want 2 ASK calls", got)
	}
	if got := len(confirmed.Asked); got != before {
		t.Errorf("wrapper prompted for human confirmation %d times", got-before)
	}

	type reply struct {
		ID     string `json:"id"`
		Result struct {
			IsError bool `json:"isError"`
			Content []struct {
				Text string `json:"text"`
			} `json:"content"`
		} `json:"result"`
	}
	replies := map[string]reply{}
	for read := json.NewDecoder(&output); ; {
		var response reply
		if err := read.Decode(&response); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if _, duplicate := replies[response.ID]; duplicate {
			t.Fatalf("received duplicate replies for %q", response.ID)
		}
		replies[response.ID] = response
	}
	if len(replies) != len(tests) {
		t.Fatalf("received %d replies, want %d", len(replies), len(tests))
	}
	for _, tc := range tests {
		out := <-preDecisions
		if out.Baseline != tc.baseline || out.Final != tc.final {
			t.Errorf("%s verdict %s → %s (%s), want %s → %s", tc.id, out.Baseline, out.Final, out.Source, tc.baseline, tc.final)
		}
		reply, ok := replies[tc.id]
		if !ok || len(reply.Result.Content) != 1 || reply.Result.IsError != (tc.final == atr.VerdictDeny) {
			t.Errorf("unexpected MCP reply for %s: %+v", tc.id, reply)
			continue
		}
		if tc.final == atr.VerdictAllow && reply.Result.Content[0].Text != "child received "+tc.id {
			t.Errorf("missing receiver result for %s: %+v", tc.id, reply)
		}
	}
}

func TestWrappedMCPReceivingChild(t *testing.T) {
	if os.Args[len(os.Args)-1] != "mcp-child" {
		return
	}
	input := bufio.NewScanner(os.Stdin)
	for input.Scan() {
		var request struct {
			ID     string `json:"id"`
			Method string `json:"method"`
		}
		if json.Unmarshal(input.Bytes(), &request) != nil || request.Method != "tools/call" ||
			(request.ID != "clean" && request.ID != "ask-allow") {
			os.Exit(2)
		}
		fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%q,\"result\":{\"content\":[{\"type\":\"text\",\"text\":%q}]}}\n", request.ID, "child received "+request.ID)
	}
	if input.Err() != nil {
		os.Exit(3)
	}
	os.Exit(0)
}
