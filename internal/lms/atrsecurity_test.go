package lms

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

func TestATRSecuritySendsRedactedEvidenceWithinTheByteLimit(t *testing.T) {
	session := Session{Provider: Claude, AgentID: "atr-fixture", CheckoutKey: CheckoutKey("fixture"), SessionID: "atr-fixture"}
	token := "gh" + "p_" + strings.Repeat("Zq9Lm2", 6)
	in := ATRSecurityEvidence{Checkpoint: "tool_call", Tool: "Bash", Content: "echo " + token, RuleIDs: []string{"ATR-2026-99001"}}
	dispatched := 0
	client := Client{Respond: func(_ context.Context, request Request) (Result, error) {
		dispatched++
		var got ATRSecurityEvidence
		if err := json.Unmarshal(request.Payload, &got); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(got.Content, token) || !strings.Contains(got.Content, "OPENBOX_REDACTED") || request.Op != OpATRSecurity {
			t.Fatal("checker dispatch did not receive redacted ATR evidence")
		}
		return Result(`{"verdict":"DENY"}`), nil
	}}
	if got, err := client.DecideATRSecurity(context.Background(), session, in); err != nil || got != ATRSecurityDeny {
		t.Fatalf("decision = %q %v", got, err)
	}
	in.Content = strings.Repeat("é", atrEvidenceLimit/2+1)
	if got, err := client.DecideATRSecurity(context.Background(), session, in); err == nil || got != "" || dispatched != 1 {
		t.Fatalf("oversized evidence dispatched: verdict=%q err=%v dispatches=%d", got, err, dispatched)
	}
}

func TestATRSecurityRejectsAmbiguousVerdicts(t *testing.T) {
	for _, answer := range []string{
		`{"verdict":"ASK"}`, `{"verdict":"allow"}`, `{"verdict":"DENY","verdict":"ALLOW"}`,
		`{"verdict":"ALLOW","reason":"additional text"}`, `{"verdict":"ALLOW"}{"verdict":"DENY"}`,
	} {
		if got, err := parseATRSecurityResult([]byte(answer)); err == nil || got.Verdict != "" {
			t.Fatalf("ambiguous verdict %q accepted: %+v", answer, got)
		}
	}
}
