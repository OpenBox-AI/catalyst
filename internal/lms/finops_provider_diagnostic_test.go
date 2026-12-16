package lms

import (
	"context"
	"os"
	"testing"
	"time"

	"github.com/google/uuid"
)

// Runs one frozen synthetic case through the actual configured provider.
// Error text comes from the runner's sanitized provider-error mapping; raw
// provider streams, credentials and environment values are never logged.
func TestFinopsLiveProviderDiagnostic(t *testing.T) {
	provider := os.Getenv("OPENBOX_FINOPS_PROVIDER_DIAGNOSTIC")
	if provider == "" {
		t.Skip("explicit live diagnostic opt-in required")
	}
	if provider != Codex && provider != Claude {
		t.Fatal("unsupported provider")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	cfg, err := LoadInference()
	if err != nil {
		t.Fatal(err)
	}
	selection := cfg.ProviderPair(provider)
	if selection.Reason != "" {
		t.Fatalf("provider unavailable: %s", selection.Reason)
	}
	fixture, _ := loadFinopsBenchmark(t)
	ctx = WithInvocationObserver(ctx, InvocationIdentity{Epoch: uuid.NewString(), JobID: uuid.NewString(), Revision: 1}, func(e InvocationEvent) error {
		t.Logf("phase=%s attempt=%d usage_known=%t code=%s", e.Phase, e.Attempt, e.UsageKnown, e.ErrorCode)
		return nil
	})
	client := Client{Selection: selection}
	result, err := client.ClassifyFinops(ctx, Session{Provider: provider, AgentID: "finops-diagnostic", SessionID: uuid.NewString(), CheckoutKey: CheckoutKey("synthetic-finops-diagnostic"), PromptRevision: 1}, fixture.Cases[0].Payload)
	if err != nil {
		t.Fatalf("provider=%s model=%s error=%v", provider, selection.Model, err)
	}
	t.Logf("provider=%s type=%s confidence=%s usage_known=%t", provider, result.Type, result.Confidence, len(client.LastInvocation().Usage) > 0)
}
