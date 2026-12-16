package client

import (
	"context"
	"net/http"
	"path/filepath"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/client/fakecore"
	"github.com/openbox-ai/openbox-shift-left/internal/client/workloadauth"
)

// TestFailureClassNamesADisabledAgent a disabled agent is refused at bootstrap
// with 403 agent_inactive. It is not an outage, so it is not "network", and
// retrying inside the pass would only meet the negative cache's same answer.
// Every other bootstrap reason keeps the class it had.
func TestFailureClassNamesADisabledAgent(t *testing.T) {
	disabled := &workloadauth.Error{Stage: workloadauth.StageBootstrap, Status: 403, Reason: "agent_inactive"}
	if got := FailureClass(disabled); got != ClassAgentInactive {
		t.Fatalf("FailureClass(agent_inactive) = %q, want %q", got, ClassAgentInactive)
	}
	if RetryableDelivery(disabled) {
		t.Fatal("a disabled agent earned an in-pass retry")
	}
	if got := FailureClass(&workloadauth.Error{Stage: workloadauth.StageBootstrap, Status: 401, Reason: "invalid_api_key"}); got != "network" {
		t.Fatalf("FailureClass(invalid_api_key) = %q, want it unchanged (network)", got)
	}
	if got := FailureClass(&workloadauth.Error{Stage: workloadauth.StageExchange, Reason: "agent_inactive"}); got == ClassAgentInactive {
		t.Fatal("an exchange-stage error was classified as a disabled agent; only bootstrap says so")
	}

	// End to end: what Emit and ValidateDetailed return when core refuses the
	// agent still classifies, through every wrap on the way.
	fc := fakecore.New(t, fakecore.Script{})
	fc.SetBootstrapFailure(http.StatusForbidden, "agent_inactive")
	c, _ := newV3TestClient(t, fc.URL(), "")
	_, err := c.Emit(context.Background(), sampleEvent())
	if got := FailureClass(err); got != ClassAgentInactive {
		t.Fatalf("Emit: FailureClass(%v) = %q, want %q", err, got, ClassAgentInactive)
	}
	if RetryableDelivery(err) {
		t.Fatal("Emit: a disabled agent earned an in-pass retry")
	}
	if _, err := c.ValidateDetailed(context.Background()); FailureClass(err) != ClassAgentInactive {
		t.Fatalf("ValidateDetailed: FailureClass(%v) = %q, want %q", err, FailureClass(err), ClassAgentInactive)
	}
}

// TestADisabledAgentWithACachedTokenIsClassifiedDisabled within a cached
// token's lifetime core does not answer agent_inactive itself: it refuses the
// evaluate with 401. The client's one cold retry then invalidates the cache and
// re-bootstraps, and the bootstrap's 403 agent_inactive is what the error ends
// classified as -- a disabled agent, not a generic refusal.
func TestADisabledAgentWithACachedTokenIsClassifiedDisabled(t *testing.T) {
	fc := fakecore.New(t, fakecore.Script{})
	c, _ := newV3TestClient(t, fc.URL(), filepath.Join(t.TempDir(), "workload-token.json"))
	if _, err := c.Emit(context.Background(), sampleEvent()); err != nil {
		t.Fatalf("first Emit: %v", err)
	}
	bootstraps, evaluates := fc.BootstrapHits(), fc.V3EvaluateAttempts()

	// The agent is switched off: its live token now gets 401, and a fresh
	// bootstrap gets 403 agent_inactive.
	fc.Revoke()
	fc.SetBootstrapFailure(http.StatusForbidden, "agent_inactive")
	_, err := c.Emit(context.Background(), sampleEvent())
	if got := FailureClass(err); got != ClassAgentInactive {
		t.Fatalf("FailureClass(%v) = %q, want %q", err, got, ClassAgentInactive)
	}
	if got := fc.V3EvaluateAttempts() - evaluates; got != 1 {
		t.Errorf("evaluate attempts = %d, want 1 (the cached token's, refused with 401)", got)
	}
	if got := fc.BootstrapHits() - bootstraps; got != 1 {
		t.Errorf("bootstraps after the 401 = %d, want 1 (the cold retry's re-bootstrap)", got)
	}
}
