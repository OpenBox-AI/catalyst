package main

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/systemscan"
)

func TestScanCheckerAdviceRoutesFindingsWithoutChangingTheReport(t *testing.T) {
	finding := func(rule string, owners ...provider.Name) systemscan.Finding {
		f := systemscan.Finding{
			RuleID: rule, Severity: systemscan.Medium,
			Evidence: &systemscan.Evidence{Excerpt: "bounded example"},
		}
		for _, owner := range owners {
			f.Locations = append(f.Locations, systemscan.Location{Provider: owner, Path: "/local/work"})
		}
		return f
	}
	result := systemscan.Result{
		Providers: []systemscan.ProviderState{{Name: "claude-code"}, {Name: "codex"}, {Name: "muse"}},
		Findings: []systemscan.Finding{
			finding("ATR-2026-12345", "claude-code", "codex"),
			finding("ATR-2026-12346", "codex"),
			finding("ATR-2026-12347", "muse"),
		},
	}
	gotEvidence := map[provider.Name]lms.ATRSecurityEvidence{}
	got := scanCheckerAdvice(t.Context(), result, func(_ context.Context, source provider.Name, evidence lms.ATRSecurityEvidence) (string, error) {
		gotEvidence[source] = evidence
		if _, err := lms.Prepare(lms.OpATRSecurity, evidence); err != nil {
			t.Fatalf("LMS preparation rejected %s evidence: %v", source, err)
		}
		switch source {
		case "claude-code":
			return lms.ATRSecurityAllow, nil
		case "codex":
			return lms.ATRSecurityDeny, nil
		default:
			return "", errors.New("checker unavailable")
		}
	})
	want := []systemscan.CheckerAdvice{
		{Provider: "claude-code", Status: "no_additional_concern", Reviewed: 1},
		{Provider: "codex", Status: "review_recommended", Reviewed: 1},
		{Provider: "muse", Status: "unavailable"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("checker advice = %v, want %v", got, want)
	}
	if !reflect.DeepEqual(gotEvidence["claude-code"].RuleIDs, []string{"ATR-2026-12345"}) ||
		!reflect.DeepEqual(gotEvidence["codex"].RuleIDs, []string{"ATR-2026-12346"}) {
		t.Fatalf("wrong provider evidence: %+v", gotEvidence)
	}
	if gotEvidence["codex"].Content != "ATR-2026-12346 (medium): bounded example\n" ||
		!reflect.DeepEqual(result.Findings[1], finding("ATR-2026-12346", "codex")) {
		t.Fatalf("checker received unexpected content or changed the finding: %+v", gotEvidence["codex"])
	}
}
