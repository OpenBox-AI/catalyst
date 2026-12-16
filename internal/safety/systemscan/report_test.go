package systemscan

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/provider"
)

func TestReportContractManifest(t *testing.T) {
	limits := DefaultLimits()
	limits.ReportBytes = 2048
	location := Location{Provider: provider.Codex, Scope: "user", Label: "AGENTS.md"}
	r := Result{ScannedAt: time.Unix(0, 0).UTC(), Scope: Scope{Limits: limits}, Corpus: Corpus{Version: "fixture", RuleCount: 1},
		Providers: []ProviderState{{Name: provider.Codex, Installed: true, ProviderCoverage: ProviderCoverage{Discovered: 1, Scanned: 1}}},
		Summary:   Summary{Scanned: 1, Discovered: 1, Findings: 3}}
	for _, id := range []string{"C", "B", "A"} {
		r.Findings = append(r.Findings, Finding{Kind: Instruction, Locations: []Location{location}, RuleID: id, Title: strings.Repeat("€", 250), Category: "fixture", Severity: "high"})
	}
	line, err := Finalize(&r)
	if err != nil || len(line) > limits.ReportBytes || !json.Valid(line) || line[len(line)-1] != '\n' {
		t.Fatalf("len=%d error=%v", len(line), err)
	}
	if r.Outcome != "partial" || r.Summary.FindingsOmitted == 0 || r.Summary.StringsTruncated != 3 || r.Findings[0].RuleID != "A" || !strings.HasSuffix(r.Findings[0].Title, "…") {
		t.Fatalf("%+v", r)
	}
	if !strings.HasPrefix(string(line), `{"schema_version":1,`) {
		t.Fatal("missing schema envelope")
	}
	r.Summary.Findings++
	if _, err := Finalize(&r); err == nil {
		t.Fatal("accepted inconsistent counts")
	}
}
