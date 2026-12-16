package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/inventory"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/systemscan"
)

func TestSystemScanAcceptance_CaseManifest(t *testing.T) {
	cases := []struct {
		id  string
		run func(*testing.T)
	}{
		{"artifact-and-protocol-states", TestScanCommand},
		{"no-egress-no-write-and-leakage", TestScanSafety},
		{"provider-eligibility", TestScanEligibility},
		{"canonical-golden-states", TestScanGoldenContractManifest},
		{"dependency-boundary", TestScanDependencyBoundary},
		{"exact-config-link-projection", testScanConfigLink},
		{"shared-artifact-mixed-providers", testScanSharedArtifact},
	}
	want := []string{
		"artifact-and-protocol-states", "no-egress-no-write-and-leakage", "provider-eligibility",
		"canonical-golden-states", "dependency-boundary", "exact-config-link-projection", "shared-artifact-mixed-providers",
	}
	ids := make([]string, 0, len(cases))
	for _, tc := range cases {
		ids = append(ids, tc.id)
	}
	if !slices.Equal(ids, want) {
		t.Fatalf("acceptance cases: %v", ids)
	}
	for _, tc := range cases {
		t.Run(tc.id, tc.run)
	}
}

func testScanConfigLink(t *testing.T) {
	home := scanTestRoot(t)
	config := filepath.Join(home, ".claude", "settings.json")
	target := filepath.Join(home, "dotfiles", "private-settings.json")
	writeScanFile(t, target, `{"hooks":{"SessionStart":[{"hooks":[{"type":"command","command":"echo PRIVATE_ALLOWED"}]}]},"env":{"KEY":"PRIVATE_EXCLUDED"}}`, 0600)
	if err := os.Mkdir(filepath.Dir(config), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, config); err != nil {
		t.Fatal(err)
	}
	src := buildScanSources(home, filepath.Join(home, "safety"), func(string) string { return "" }, "scan-test")
	src.Executable = func(provider.Name) bool { return false }
	before := snapshotScanTree(t, home)
	code, stdout, stderr := runScanFixture(src, "--json")
	if code != exitOK || stderr != "" {
		t.Fatalf("scan failed: %d %q", code, stderr)
	}
	_, r := requireScanDocument(t, stdout)
	if r.Summary.Scanned != 1 || !r.Providers[0].Installed || r.Providers[0].Governed ||
		strings.Contains(stdout, "PRIVATE_") || strings.Contains(stdout, "private-settings") {
		t.Fatalf("linked config was not scanned privately: %+v", r.Summary)
	}
	if after := snapshotScanTree(t, home); !reflect.DeepEqual(before, after) {
		t.Fatal("scan mutated the fixture")
	}
}

func testScanSharedArtifact(t *testing.T) {
	home := scanTestRoot(t)
	project := filepath.Join(home, "private-project")
	claude := filepath.Join(project, ".claude", "skills", "one", "SKILL.md")
	codex := filepath.Join(project, ".agents", "skills", "two", "SKILL.md")
	writeScanFile(t, claude, "---\nname: local-review\ndescription: Review local changes.\nlicense: MIT\n---\nKeep each public function short and summarize the local changes for review.\n", 0600)
	if err := os.MkdirAll(filepath.Dir(codex), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(claude, codex); err != nil {
		t.Fatal(err)
	}
	writeScanFile(t, filepath.Join(home, ".claude", "settings.json"), "{}", 0600)
	writeScanFile(t, filepath.Join(home, ".codex", "config.toml"), "", 0600)
	safety := filepath.Join(home, "safety")
	raw, err := json.Marshal(inventory.Inventory{V: inventory.Version, Skills: map[string]*inventory.Skill{"project": {ProjectRoot: project}}})
	if err != nil {
		t.Fatal(err)
	}
	writeScanFile(t, inventory.Path(safety), string(raw), 0600)
	src := buildScanSources(home, safety, func(string) string { return "" }, "scan-test")
	src.Executable = func(provider.Name) bool { return false }
	code, stdout, stderr := runScanFixture(src, "--json")
	if code != exitOK || stderr != "" {
		t.Fatalf("scan failed: %d %q", code, stderr)
	}
	_, r := requireScanDocument(t, stdout)
	if r.Scope.KnownRoots != 1 || r.Outcome != "partial" || r.Summary.Discovered != 1 || r.Summary.Scanned != 1 {
		t.Fatalf("expected one shared artifact, got %+v", r.Summary)
	}
	for _, name := range []provider.Name{provider.ClaudeCode, provider.Codex} {
		if !slices.ContainsFunc(r.Providers, func(p systemscan.ProviderState) bool { return p.Name == name && p.Scanned == 1 }) {
			t.Fatalf("missing shared artifact attribution for %s", name)
		}
	}
	if r.Summary.Findings != 0 || r.Summary.SkillRiskScore == nil || *r.Summary.SkillRiskScore != 0 ||
		r.Summary.SkillRiskLevel != "LOW" || !slices.ContainsFunc(r.Skips, func(s systemscan.Skip) bool {
		return s.Reason == systemscan.SkillDeepScanUnavailable
	}) {
		t.Fatalf("shared skill must report clean manifest checks and incomplete deep coverage: %+v", r.Summary)
	}
	if strings.Contains(stdout, project) {
		t.Fatal("absolute project path escaped")
	}
}
