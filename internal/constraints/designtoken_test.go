package constraints

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// legacyFixture is the login form from the synthetic fixture, copied into a
// temp tree so the edit is real, with line 3's legacy gradient hex.
func legacyFixture(t *testing.T) (file string, line199, line200 string, check Check) {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("testdata", "example-fe-legacy", "src", "components", "pages", "login", "organization-login-form.tsx"))
	if err != nil {
		t.Fatal(err)
	}
	root, _ := buildTree(t, map[string]string{"example-fe/src/components/pages/login/organization-login-form.tsx": string(src)}, nil)
	ls := strings.Split(string(src), "\n")
	line199, line200 = ls[2], ls[3]
	if !strings.Contains(line199, "from-[#142b57] via-[#19468f] to-[#1750b6] p-4") {
		t.Fatalf("fixture line 3 moved: %q", line199)
	}
	file = filepath.Join(root, "example-fe/src/components/pages/login/organization-login-form.tsx")
	check = Check{Kind: KindDesignTokens, Status: CheckProposed, Root: root, Allowlist: &TokenAllowlist{
		// An allowlist without the legacy values, so only the occurrence
		// counts can keep line 3 from being a finding.
		Values: []string{"#3b9eff"},
		Files:  []string{filepath.Join(root, "example-fe/src") + "/**/*.{ts,tsx,css}"},
	}}
	return file, line199, line200, check
}

func edit(t *testing.T, file, oldS, newS string) FileChange {
	t.Helper()
	fcs := Normalise("Edit", mustJSON(map[string]any{"file_path": file, "old_string": oldS, "new_string": newS}), filepath.Dir(file), nil)
	if len(fcs) != 1 || fcs[0].Coverage != CoverageFull {
		t.Fatalf("Normalise = %+v", fcs)
	}
	return fcs[0]
}

func matches(fs []Finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, f.Match)
	}
	sort.Strings(out)
	return out
}

func TestCheckTokens_LegacyLineEditedElsewhereNoFinding(t *testing.T) {
	file, line199, _, check := legacyFixture(t)
	fc := edit(t, file, line199, strings.Replace(line199, " p-4", " p-6", 1))
	if got := CheckTokens(check, fc); len(got) != 0 {
		t.Fatalf("p-4 -> p-6 on the legacy line: findings %+v, want none", got)
	}
	// Not vacuous: the same line added on its own is three findings.
	if got := CheckTokens(check, FileChange{Path: file, CanonicalPath: Canonical(file), Op: OpEdit, Added: []string{line199}, Coverage: CoverageFull}); len(got) != 3 {
		t.Fatalf("the legacy line as new content: %d findings, want 3: %+v", len(got), got)
	}
}

func TestCheckTokens_NewHexFinding(t *testing.T) {
	file, _, _, check := legacyFixture(t)
	old := `<h2 className="text-card-foreground mb-6 text-xl font-semibold">`
	fc := edit(t, file, old, strings.Replace(old, "text-card-foreground", "text-[#ff5a1f]", 1))
	got := CheckTokens(check, fc)
	if len(got) != 1 {
		t.Fatalf("%d findings, want 1: %+v", len(got), got)
	}
	f := got[0]
	if f.Result != ResultViolation || f.Match != "text-[#ff5a1f]" || f.Kind != KindDesignTokens || f.Path != Canonical(file) {
		t.Errorf("finding = %+v", f)
	}
	if len(f.Fingerprint) != 64 {
		t.Errorf("fingerprint %q", f.Fingerprint)
	}
}

func TestCheckTokens_MovedLegacyLineNoFinding(t *testing.T) {
	file, line199, line200, check := legacyFixture(t)
	fc := edit(t, file, line199+"\n"+line200, line200+"\n"+line199)
	if got := CheckTokens(check, fc); len(got) != 0 {
		t.Fatalf("moving the legacy line: findings %+v, want none", got)
	}
}

func TestCheckTokens_DuplicatedLegacyValueIsFinding(t *testing.T) {
	file, line199, _, check := legacyFixture(t)
	fc := edit(t, file, line199, line199+"\n"+line199)
	got := CheckTokens(check, fc)
	want := []string{"from-[#142b57]", "to-[#1750b6]", "via-[#19468f]"}
	if m := matches(got); strings.Join(m, ",") != strings.Join(want, ",") {
		t.Fatalf("duplicated legacy line: matches %v, want %v", m, want)
	}
	for _, f := range got {
		if f.Result != ResultViolation {
			t.Errorf("finding %+v", f)
		}
	}
}

func TestCheckTokens_ThemeVarExempt(t *testing.T) {
	file, _, _, check := legacyFixture(t)
	check.Allowlist.Values = append(check.Allowlist.Values, "#ffffff", "16px")
	added := `<p className="bg-[var(--primary)] text-[#3B9EFF] border-[#FFF] w-[16px]" style={undefined} data-c="rgb(var(--chart-1))" />`
	fc := FileChange{Path: file, CanonicalPath: Canonical(file), Op: OpEdit, Added: []string{added}, Coverage: CoverageFull}
	if got := CheckTokens(check, fc); len(got) != 0 {
		t.Fatalf("var(--...) and allowlisted values: findings %+v, want none", got)
	}
	// Not vacuous: without the allowlist the literal values are findings.
	check.Allowlist.Values = nil
	if got := matches(CheckTokens(check, fc)); strings.Join(got, ",") != "border-[#FFF],text-[#3B9EFF]" {
		t.Fatalf("without the allowlist: %v", got)
	}
}
