package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/provider"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/inventory"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/systemscan"
)

func TestScanSemgrepMissingIsPartial(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	src, _ := structuralScanFixture(t)
	code, stdout, stderr := runScanFixture(src, "--json", "--with-semgrep")
	if code != exitOK || stderr != "" {
		t.Fatalf("exit = %d, stderr = %q", code, stderr)
	}
	_, result := requireScanDocument(t, stdout)
	var reasons []systemscan.SkipReason
	for _, skip := range result.Skips {
		reasons = append(reasons, skip.Reason)
	}
	if result.Outcome != "partial" || result.Corpus.StructuralRules != nil || result.Scope.Limits.Elapsed != systemscan.DeepScanLimits().Elapsed ||
		!slices.Contains(reasons, systemscan.SkillDeepScanUnavailable) ||
		!slices.Contains(reasons, systemscan.ProjectDeepScanUnavailable) {
		t.Fatalf("wanted explicit partial structural coverage, got %v, %+v", reasons, result.Corpus)
	}
	for _, want := range []struct {
		kind systemscan.ArtifactKind
		rule string
	}{
		{systemscan.Skill, "secret-SECRETS-GENERIC-API-KEY-ENV-2"},
		{systemscan.ProjectSource, "SECRETS-GENERIC-API-KEY-ENV-2"},
	} {
		if !slices.ContainsFunc(result.Findings, func(f systemscan.Finding) bool {
			return f.Kind == want.kind && f.RuleID == want.rule &&
				f.Evidence != nil && f.Evidence.Redacted && f.Evidence.Line == 2 && f.Evidence.Excerpt == ""
		}) {
			t.Fatalf("local hardcoded-secret check missing for %s", want.kind)
		}
	}
	if strings.Contains(stdout, fixtureLocalMarker) {
		t.Fatal("secret evidence exposed the fixture value")
	}
	code, stdout, stderr = runScanFixture(src, "--with-semgrep")
	if code != exitOK || stderr != "" || !strings.Contains(stdout, "Semgrep and both local rule packs are required") {
		t.Fatalf("human scan did not report the structural gap: exit = %d, stdout = %q, stderr = %q", code, stdout, stderr)
	}

}

func TestScanSemgrepRealAST(t *testing.T) {
	binaryDir := os.Getenv("OPENBOX_TEST_SEMGREP_DIR")
	if binaryDir == "" {
		t.Skip("set OPENBOX_TEST_SEMGREP_DIR to the directory of a local Semgrep executable")
	}
	t.Setenv("PATH", binaryDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	src, home := structuralScanFixture(t)
	pack := func(id, severity, pattern string) string {
		return "rules:\n  - id: " + id + "\n    message: SOURCE-MESSAGE-SHOULD-STAY-LOCAL\n    severity: " + severity +
			"\n    languages: [python]\n    pattern: " + pattern + "\n"
	}
	audit := filepath.Join(home, "audit.yaml")
	secrets := filepath.Join(home, "secrets.yaml")
	writeScanFile(t, audit, pack("fixture-audit", "ERROR", "print('fixture-value')"), 0o600)
	writeScanFile(t, secrets, pack("fixture-secrets", "WARNING", "print('unused-value')"), 0o600)
	t.Setenv("OPENBOX_SEMGREP_SECURITY_AUDIT_RULES", audit)
	t.Setenv("OPENBOX_SEMGREP_SECRETS_RULES", secrets)
	code, stdout, stderr := runScanFixture(src, "--json", "--with-semgrep")
	if code != exitOK || stderr != "" {
		t.Fatalf("exit = %d, stderr = %q", code, stderr)
	}
	_, result := requireScanDocument(t, stdout)
	if result.Corpus.StructuralRules == nil ||
		len(result.Corpus.StructuralRules.SecurityAuditSHA256) != 64 || len(result.Corpus.StructuralRules.SecretsSHA256) != 64 ||
		result.Corpus.Version != "v3.5.8" || result.Corpus.SkillVersion != "v4.3.0" {
		t.Fatalf("unexpected corpus provenance: %+v", result.Corpus)
	}
	var skill, project bool
	for _, f := range result.Findings {
		if f.Severity != systemscan.High ||
			f.Evidence == nil || f.Evidence.Line != 1 || f.Evidence.Excerpt != "" {
			continue
		}
		loc := f.Locations[0]
		switch f.Kind {
		case systemscan.Skill:
			skill = skill || f.RuleID == "code-SAST-FIXTURE-AUDIT-1" && loc.Provider == provider.Codex && loc.Selector == "scripts/example.py"
		case systemscan.ProjectSource:
			project = project || f.RuleID == "SAST-FIXTURE-AUDIT-1" && loc.Provider == "" && loc.RootOrdinal == 1 && loc.Selector == "src/example.py"
		}
	}
	if !skill || !project || strings.Contains(stdout, "fixture-value") || strings.Contains(stdout, "SOURCE-MESSAGE-SHOULD-STAY-LOCAL") {
		t.Fatalf("expected source-attributed AST findings without source data, got %+v and skips %+v (skill=%t project=%t)", result.Findings, result.Skips, skill, project)
	}
	for _, gap := range result.Skips {
		if gap.Reason == systemscan.ProjectDeepScanUnavailable || gap.Reason == systemscan.SkillDeepScanUnavailable {
			t.Fatalf("unexpected structural gap: %+v", gap)
		}
	}
}

const fixtureLocalMarker = "local-fixture-token-placeholder"

func structuralScanFixture(t *testing.T) (systemscan.Sources, string) {
	t.Helper()
	home := scanTestRoot(t)
	project := filepath.Join(home, "project")
	skill := filepath.Join(home, ".agents", "skills", "review")
	writeScanFile(t, filepath.Join(home, ".codex", "config.toml"), "", 0o600)
	writeScanFile(t, filepath.Join(skill, "SKILL.md"), "---\nname: review\ndescription: Review Go examples.\nlicense: MIT\n---\nSummarize each local example.\n", 0o600)
	python := "print (\n    \"fixture-value\"\n)\n"
	writeScanFile(t, filepath.Join(skill, "scripts", "example.py"), python, 0o600)
	writeScanFile(t, filepath.Join(project, "src", "example.py"), python, 0o600)
	secrets := "# locally generated fixture\nAPI_KEY=" + fixtureLocalMarker + "\n"
	writeScanFile(t, filepath.Join(skill, "scripts", "fixture.conf"), secrets, 0o600)
	writeScanFile(t, filepath.Join(project, "src", "fixture.conf"), secrets, 0o600)
	safety := filepath.Join(home, "safety")
	raw, err := json.Marshal(inventory.Inventory{V: inventory.Version, Skills: map[string]*inventory.Skill{"project": {ProjectRoot: project}}})
	if err != nil {
		t.Fatal(err)
	}
	writeScanFile(t, inventory.Path(safety), string(raw), 0o600)
	src := buildScanSources(home, safety, func(string) string { return "" }, "scan-test")
	src.Executable = func(provider.Name) bool { return false }
	return src, home
}
