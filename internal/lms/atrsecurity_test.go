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

func TestSecurityWindowsAndWithheldToolEvidence(t *testing.T) {
	const proofID = "proof.cmd/structural"
	input := ATRSecurityEvidence{Checkpoint: "tool_call", Tool: "private-tool-name", Proofs: []string{proofID}, Content: "withheld-value", Structural: true}
	var payload ATRSecurityEvidence
	c := Client{Respond: func(_ context.Context, r Request) (Result, error) {
		payload = ATRSecurityEvidence{}
		if err := json.Unmarshal(r.Payload, &payload); err != nil {
			t.Fatal(err)
		}
		return Result(`{"verdict":"DENY"}`), nil
	}}
	ask := func() {
		t.Helper()
		if answer, err := c.DecideATRSecurity(t.Context(), testSession("structural"), input); err != nil || answer != ATRSecurityDeny {
			t.Fatalf("decision %q: %v", answer, err)
		}
	}
	ask()
	if !payload.Structural || payload.Content != "" || payload.Tool != "tool" || len(payload.Proofs) != 1 || payload.Proofs[0] != proofID {
		t.Fatal("private action crossed the local boundary or lost its proof")
	}
	input.Structural = false
	input.Content = "begin " + strings.Repeat("界", 4000) + "center " + strings.Repeat("界", 4000) + "end"
	input.MatchOffsets = []int{strings.Index(input.Content, "center")}
	ask()
	if !payload.Windowed || len(payload.Content) > atrEvidenceLimit || !strings.HasPrefix(payload.Content, "begin") || !strings.Contains(payload.Content, "center") || !strings.HasSuffix(payload.Content, "end") || strings.Contains(payload.Content, "�") {
		t.Fatal("invalid action windows")
	}
	input.Proofs = []string{"proof.invalid/private value"}
	if _, err := c.DecideATRSecurity(t.Context(), testSession("structural"), input); err == nil {
		t.Fatal("accepted free text as a proof")
	}
}

func TestPrivateSecurityRequestBoundary(t *testing.T) {
	ctx := WithPrivate(t.Context(), true)
	session := testSession("private")
	calls := 0
	c := Client{Respond: func(_ context.Context, r Request) (Result, error) {
		calls++
		var e ATRSecurityEvidence
		if json.Unmarshal(r.Payload, &e) != nil || e.Content != "" || !e.Structural || e.Windowed || e.Tool != "tool" || strings.Contains(string(r.Payload), "withheld") {
			t.Fatal("unsafe private evidence")
		}
		return Result(`{"verdict":"DENY"}`), nil
	}}
	in := ATRSecurityEvidence{Checkpoint: "tool_call", Tool: "withheld", Content: "withheld", Structural: true, RuleIDs: []string{"ATR-2026-00010"}}
	if _, err := c.DecideATRSecurity(ctx, session, in); err != nil || calls != 1 {
		t.Fatalf("private summary: calls=%d err=%v", calls, err)
	}
	for _, bad := range []any{in, &in, ATRSecurityEvidence{Checkpoint: "tool_call", Tool: "withheld", Structural: true}, ATRSecurityEvidence{Checkpoint: "tool_call", Tool: "Bash", Structural: true, Windowed: true}, ATRSecurityEvidence{Checkpoint: "tool_call", Tool: "Bash", Structural: true, Proofs: []string{"free text"}}, ATRSecurityEvidence{Checkpoint: "tool_call", Tool: "Bash"}} {
		if _, err := c.Do(ctx, session, OpATRSecurity, bad); err == nil || calls != 1 {
			t.Fatal("unvalidated evidence reached inference")
		}
	}
}
