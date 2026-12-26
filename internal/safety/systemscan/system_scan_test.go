//go:build unix

package systemscan

import (
	"context"
	"path/filepath"
	"slices"
	"sync"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

func TestSystemScanAcceptance_CaseManifest(t *testing.T) {
	cases := []struct {
		id  string
		run func(*testing.T)
	}{
		{"bounded-known-roots-and-corrupt-inventory", TestKnownRootsContractManifest},
		{"symlink-special-file-encoding-and-read-budgets", TestSafeReaderContractManifest},
		{"allowlist-and-shared-artifact", TestDiscoverAllowlistAndAttribution},
		{"provider-evidence-and-detail-caps", TestDiscoverEvidenceAndBudgets},
		{"managed-config-without-openbox-hook", TestDiscoverManagedConfigurationWithoutOpenBoxMarker},
		{"evaluator-matrix-and-unavailable-coverage", TestEvaluationContractManifest},
		{"document-arithmetic-size-and-unicode", TestReportContractManifest},
		{"truncation-without-match", testScanTruncatedNoMatch},
	}
	want := []string{
		"bounded-known-roots-and-corrupt-inventory", "symlink-special-file-encoding-and-read-budgets",
		"allowlist-and-shared-artifact", "provider-evidence-and-detail-caps", "managed-config-without-openbox-hook",
		"evaluator-matrix-and-unavailable-coverage", "document-arithmetic-size-and-unicode", "truncation-without-match",
	}
	ids := make([]string, 0, len(cases))
	for _, c := range cases {
		ids = append(ids, c.id)
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("acceptance cases: %v", ids)
	}
	for _, c := range cases {
		t.Run(c.id, c.run)
	}
}

func testScanTruncatedNoMatch(t *testing.T) {
	name := filepath.Join(testRoot(t), "AGENTS.md")
	putFile(t, name, "abcd€")
	src := Sources{Descriptors: func(p provider.Name, _ []string) ([]ArtifactDescriptor, []string, error) {
		if p == provider.Codex {
			return []ArtifactDescriptor{{Path: name, Scope: "user", Label: "AGENTS.md", Kind: Instruction}}, nil, nil
		}
		return nil, nil, nil
	}}
	limits := DefaultLimits()
	limits.TextBytes = 5
	r, err := Run(context.Background(), src, limits, nil)
	if err != nil || r.Outcome != "partial" || r.Summary.Findings != 0 || r.Summary.Truncated != 1 || r.Summary.Scanned != 1 {
		t.Fatalf("expected evaluated, truncated, partial scan: %+v %v", r.Summary, err)
	}
	// The provider whose file it was counts it as truncated too; the others do not.
	for _, p := range r.Providers {
		if want := map[bool]int{true: 1, false: 0}[p.Name == provider.Codex]; p.Truncated != want {
			t.Fatalf("%s truncated = %d, want %d", p.Name, p.Truncated, want)
		}
	}
}

func TestRepeatedScansShareOnlyBundledEngines(t *testing.T) {
	root := testRoot(t)
	skill := filepath.Join(root, "skills", "sample", "SKILL.md")
	const content = "# Sample skill"
	putFile(t, skill, content)
	src := Sources{Descriptors: func(p provider.Name, _ []string) ([]ArtifactDescriptor, []string, error) {
		if p == provider.Codex {
			return []ArtifactDescriptor{{Path: skill, Scope: "user", Label: "SKILL.md", Kind: Skill}}, nil, nil
		}
		return nil, nil, nil
	}}
	if r, err := Run(t.Context(), src, DefaultLimits(), nil); err != nil || r.Summary.Scanned != 1 {
		t.Fatalf("warm scan: %+v, %v", r.Summary, err)
	}
	before := atr.Builds()
	var workers sync.WaitGroup
	for _, maxBytes := range []int64{2, 256, 3, 512} {
		workers.Go(func() {
			limits := DefaultLimits()
			limits.TextBytes = maxBytes
			r, err := Run(t.Context(), src, limits, nil)
			if err != nil || r.Summary.Scanned != 1 || (r.Summary.Truncated == 1) != (maxBytes < int64(len(content))) || r.Scope.Limits.TextBytes != maxBytes {
				t.Errorf("scan with limit %d: %+v, %v", maxBytes, r.Summary, err)
			}
		})
	}
	workers.Wait()
	if n := atr.Builds() - before; n != 0 {
		t.Errorf("warm scans compiled %d additional engines", n)
	}
}
