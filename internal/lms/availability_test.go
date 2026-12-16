package lms

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestAvailabilityIsProviderScoped(t *testing.T) {
	fixtureCLI(t, Claude, "exit 0")
	for _, c := range []string{CodeTimeout, CodeRefusal, CodeQueuePressure} {
		RecordProviderAvailability(Selection{Provider: Claude}, &Error{Code: c})
		if got := KnownUnavailable(Claude); got != "" {
			t.Errorf("%s latched %s", c, got)
		}
	}
	RecordProviderAvailability(Selection{Provider: Claude}, &Error{Code: CodeModelNotReady})
	if KnownUnavailable(Claude) != CodeModelNotReady {
		t.Fatal("provider outage missing")
	}
	RecordProviderAvailability(Selection{Provider: Codex}, nil)
	if KnownUnavailable(Claude) == "" {
		t.Fatal("other provider cleared outage")
	}
	RecordProviderAvailability(Selection{Provider: Claude}, nil)
	if KnownUnavailable(Claude) != "" {
		t.Fatal("success did not clear outage")
	}
}

func TestCheckSelectionUsesClaudeModelDefaultAndLeavesReadinessAlone(t *testing.T) {
	fixtureCLI(t, Claude, `set -eu
case " $* " in *' --model draft-model '*) ;; *) exit 1 ;; esac
case " $* " in *' --effort '*) exit 1 ;; esac
[ "$(cat)" = 'Reply with OK.' ]
echo '{"type":"result","subtype":"success","result":"OK"}'`)
	saved := BuiltinPair(Claude)
	RecordProviderAvailability(saved, &Error{Code: CodeRateLimited})
	draft := Selection{Provider: Claude, Model: "draft-model", Effort: ModelDefault}
	if err := CheckSelection(t.Context(), draft); err != nil {
		t.Fatal(err)
	}
	if recent := recentAvailability(Claude); recent.Selection != saved || recent.Code != CodeRateLimited {
		t.Fatalf("draft check changed the saved pair's readiness: %+v", recent)
	}
}

func TestCheckSelectionTimeout(t *testing.T) {
	fixtureCLI(t, Codex, "exec sleep 30")
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	if err := CheckSelection(ctx, BuiltinPair(Codex)); err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("check = %v", err)
	}
}

func TestSelectionRejectionReasons(t *testing.T) {
	for _, tc := range []struct{ message, reason string }{
		{"The 'example' model is not supported when using Codex with a ChatGPT account.", "model is unavailable"},
		{"Unsupported value for reasoning.effort", "reasoning effort is not supported"},
		{"connection refused", "could not reach"},
		{"authentication required", "sign in"},
		{"rate limit", "quota or rate limit"},
	} {
		if err := providerError(Codex, tc.message); !strings.Contains(err.Error(), tc.reason) {
			t.Errorf("%q: %v, want %q", tc.message, err, tc.reason)
		}
	}
}
