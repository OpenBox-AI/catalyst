package devconfig

import (
	"strings"
	"testing"
)

// A hosted organization is sent to the hosted billing page; a self-hosted one has no
// page OpenBox can name, so it is sent to its administrator instead.
func TestPlanUpgradeURLOnlyForTheHostedPlatform(t *testing.T) {
	for _, backend := range []string{"", DefaultBackendURL, DefaultBackendURL + "/", " HTTPS://API.OPENBOX.AI "} {
		if got := PlanUpgradeURL(backend); got != hostedPlanUpgradeURL {
			t.Errorf("PlanUpgradeURL(%q) = %q, want the hosted billing page", backend, got)
		}
		if advice := TeamPlanAdvice(backend); !strings.Contains(advice, hostedPlanUpgradeURL) {
			t.Errorf("TeamPlanAdvice(%q) = %q", backend, advice)
		}
	}
	for _, backend := range []string{"https://openbox.internal.example.com", "http://localhost:3000", "https://api.openbox.ai.example.com"} {
		if got := PlanUpgradeURL(backend); got != "" {
			t.Errorf("PlanUpgradeURL(%q) = %q, want no link for a self-hosted platform", backend, got)
		}
		advice := TeamPlanAdvice(backend)
		if !strings.Contains(advice, "Ask your OpenBox administrator to enable the Team plan") || strings.Contains(advice, "https://") {
			t.Errorf("TeamPlanAdvice(%q) = %q", backend, advice)
		}
	}
}
