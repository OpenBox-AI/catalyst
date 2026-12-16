package localcore

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
)

func TestV2FileSourceServesLockedChecksOnly(t *testing.T) {
	f := newFileSourceFixture(t)
	writeFile(t, f.repo, `version: 2
rules:
  - id: no-backend
    text: Do not change example-backend
  - text: New API endpoints need input validation
    scope: { paths: ["src/api/**"] }
`)
	rules, err := rulefile.Parse([]byte(`version: 2
rules:
  - id: no-backend
    text: Do not change example-backend
`))
	if err != nil {
		t.Fatal(err)
	}
	var lock rulelock.File
	if err := lock.Put(rules[0], rulelock.Entry{Method: rulelock.MethodExact,
		Check: map[string]any{"kind": "path_scope", "deny": []any{"example-backend/**"}}}, "m", "p"); err != nil {
		t.Fatal(err)
	}
	if err := rulelock.Write(rulelock.PathFor(f.repo), lock); err != nil {
		t.Fatal(err)
	}
	p := fetchPack(t, f.src)
	if len(p.Rules) != 1 || p.Rules[0].Label != "no-backend" || p.Rules[0].CheckKind != "path_scope" {
		t.Fatalf("served = %+v", p.Rules)
	}
	servedThroughCache(t, f.src)
	rep, err := FileSource{RepoRoot: f.src.RepoRoot}.Inspect()
	if err != nil {
		t.Fatal(err)
	}
	if rep.Format != 2 || strings.Join(rep.MissingID, ",") != "new-api-endpoints-need-input-validation" ||
		strings.Join(rep.Uncompiled, ",") != "new-api-endpoints-need-input-validation" {
		t.Fatalf("report = %+v", rep)
	}
}

func TestV2FileSourceBrokenLockFailsThePack(t *testing.T) {
	f := newFileSourceFixture(t)
	writeFile(t, f.repo, "version: 2\nrules:\n  - id: a\n    text: Keep it\n")
	writeFile(t, rulelock.PathFor(f.repo), "version: 9\nentries: []\n")
	if _, err := f.src.Pack(testRepo); err == nil || !strings.Contains(err.Error(), "constraints.lock.yaml") {
		t.Fatalf("a broken lockfile must fail the pack and name the lockfile: %v", err)
	}
}

func TestV2PersonalRulesDefaultToTheDeveloper(t *testing.T) {
	f := newFileSourceFixture(t)
	writeFile(t, f.user, "version: 2\nrules:\n  - id: a\n    text: Keep it\n")
	rules, _, err := readRuleFile(f.user, f.src.userOptions())
	if err != nil {
		t.Fatal(err)
	}
	if rules[0].Owner != DefaultUserOwner {
		t.Fatalf("owner = %q", rules[0].Owner)
	}
}

// A rule compiled to an exact check blocks unless its file says otherwise; a
// judged rule keeps asking (acknowledge), and an explicit on_violation is
// kept as written.
func TestV2ExactRulesBlockByDefault(t *testing.T) {
	f := newFileSourceFixture(t)
	text := `version: 2
rules:
  - id: no-backend
    text: Do not change files under example-backend
  - id: tokens
    text: Use design tokens for every colour in example-fe
  - id: no-legacy
    text: Never edit the legacy folder
    on_violation: acknowledge
`
	writeFile(t, f.repo, text)
	rules, err := rulefile.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	cel := map[string]any{"engine": "cel", "input_version": 1, "expr": `changed("example-backend/**")`}
	var lock rulelock.File
	for _, put := range []struct {
		i     int
		entry rulelock.Entry
	}{
		{0, rulelock.Entry{Method: rulelock.MethodExact, Check: cel}},
		{1, rulelock.Entry{Method: rulelock.MethodJudged, Check: map[string]any{"engine": "judge", "family": "text-criterion",
			"criterion": "Use design tokens for every colour in example-fe"}}},
		{2, rulelock.Entry{Method: rulelock.MethodExact, Check: map[string]any{"engine": "cel", "input_version": 1, "expr": `changed("legacy/**")`}}},
	} {
		if err := lock.Put(rules[put.i], put.entry, "m", "p"); err != nil {
			t.Fatal(err)
		}
	}
	if err := rulelock.Write(rulelock.PathFor(f.repo), lock); err != nil {
		t.Fatal(err)
	}
	got := map[string][2]string{}
	revs := map[string]string{}
	for _, r := range fetchPack(t, f.src).Rules {
		got[r.Label] = [2]string{r.OnViolation, r.OnTimeout}
		revs[r.Label] = r.RuleRevisionUID
	}
	want := map[string][2]string{
		"no-backend": {"block", "block"},
		"tokens":     {"acknowledge", "allow"},
		"no-legacy":  {"acknowledge", "allow"},
	}
	for label, w := range want {
		if got[label] != w {
			t.Errorf("%s on_violation/on_timeout = %v, want %v", label, got[label], w)
		}
	}
	// The blocking rule is a different revision from the asking one it would
	// be without the default, so an acknowledgement never carries over.
	asking, err := rulefile.ToPack([]rulefile.FileRule{withCheck(t, rules[0], cel)}, rulefile.ScopeRepo, "agent", testRepo)
	if err != nil {
		t.Fatal(err)
	}
	if asking.Rules[0].RuleRevisionUID == revs["no-backend"] {
		t.Error("the blocking default kept the asking rule's revision")
	}
}

func withCheck(t *testing.T, fr rulefile.FileRule, check map[string]any) rulefile.FileRule {
	t.Helper()
	if err := fr.SetCheck(check); err != nil {
		t.Fatal(err)
	}
	return fr
}

// An explicit warn is kept as written on an exact rule and on a judged one:
// the exact-block default applies only to a rule that writes no on_violation.
func TestV2ExplicitWarnIsNeverTurnedIntoBlock(t *testing.T) {
	f := newFileSourceFixture(t)
	text := `version: 2
rules:
  - id: no-secrets
    text: Never write files under secrets
    on_violation: warn
  - id: tokens
    text: Use design tokens for every colour in example-fe
    on_violation: warn
`
	writeFile(t, f.repo, text)
	rules, err := rulefile.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	var lock rulelock.File
	if err := lock.Put(rules[0], rulelock.Entry{Method: rulelock.MethodExact,
		Check: map[string]any{"engine": "cel", "input_version": 1, "expr": `changed("secrets/**")`}}, "m", "p"); err != nil {
		t.Fatal(err)
	}
	if err := lock.Put(rules[1], rulelock.Entry{Method: rulelock.MethodJudged, Check: map[string]any{"engine": "judge",
		"family": "text-criterion", "criterion": "Use design tokens for every colour in example-fe"}}, "m", "p"); err != nil {
		t.Fatal(err)
	}
	if err := rulelock.Write(rulelock.PathFor(f.repo), lock); err != nil {
		t.Fatal(err)
	}
	for _, r := range fetchPack(t, f.src).Rules {
		if r.OnViolation != "warn" || r.OnTimeout != "allow" {
			t.Errorf("%s on_violation/on_timeout = %s/%s, want warn/allow", r.Label, r.OnViolation, r.OnTimeout)
		}
	}
}

// A judged rule set to block or approve (by hand, or by an older OpenBox)
// runs as a judged rule does by default: it asks and allows on timeout, so
// it never blocks every change, and the file's report names it.
func TestV2JudgedBlockRuleAsksInstead(t *testing.T) {
	f := newFileSourceFixture(t)
	text := `version: 2
rules:
  - id: validate
    text: New API endpoints need input validation
    scope: { paths: ["src/api/**"] }
    on_violation: block
  - id: tidy
    text: Keep the code tidy
    on_violation: approve
`
	writeFile(t, f.repo, text)
	rules, err := rulefile.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	var lock rulelock.File
	for _, r := range rules {
		if err := lock.Put(r, rulelock.Entry{Method: rulelock.MethodJudged, Check: map[string]any{"engine": "judge",
			"family": "text-criterion", "criterion": r.Instruction}}, "m", "p"); err != nil {
			t.Fatal(err)
		}
	}
	if err := rulelock.Write(rulelock.PathFor(f.repo), lock); err != nil {
		t.Fatal(err)
	}
	for _, r := range fetchPack(t, f.src).Rules {
		if r.OnViolation != "acknowledge" || r.OnTimeout != "allow" {
			t.Errorf("%s on_violation/on_timeout = %s/%s, want acknowledge/allow", r.Label, r.OnViolation, r.OnTimeout)
		}
	}
	rep, err := FileSource{RepoRoot: f.src.RepoRoot}.Inspect()
	if err != nil || strings.Join(rep.JudgedAsks, ",") != "validate,tidy" {
		t.Fatalf("report = %+v (%v); want both rules named", rep, err)
	}
}
