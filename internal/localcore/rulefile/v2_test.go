package rulefile

import (
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

func packOne(t *testing.T, rules []FileRule, scope string) []orgconstraints.Rule {
	t.Helper()
	p, err := ToPack(rules, scope, testAgent, testRepo)
	if err != nil {
		t.Fatal(err)
	}
	return p.Rules
}

func mustParse(t *testing.T, text string) []FileRule {
	t.Helper()
	rules, err := Parse([]byte(text))
	if err != nil {
		t.Fatalf("Parse: %v\n%s", err, text)
	}
	return rules
}

// withChecks gives every rule the check it had before conversion, as the
// lockfile entry a conversion writes would.
func withChecks(t *testing.T, rules []FileRule, checks map[string]map[string]any) []FileRule {
	t.Helper()
	out := make([]FileRule, 0, len(rules))
	for _, r := range rules {
		if err := r.SetCheck(checks[r.Label]); err != nil {
			t.Fatalf("SetCheck %s: %v", r.Label, err)
		}
		out = append(out, r)
	}
	return out
}

func TestV2ParsesTextRules(t *testing.T) {
	rules := mustParse(t, `version: 2
rules:
  - id: dont-change-example-backend
    text: "Don't change example-backend"
  - id: new-api-endpoints-need-validation
    text: "  New API endpoints need input validation  "
    scope: { paths: ["src/api/**"] }
    status: advisory
    owner: api-team
    on_violation: block
    reference: https://example.com/api
`)
	if len(rules) != 2 {
		t.Fatalf("rules = %d", len(rules))
	}
	a, b := rules[0], rules[1]
	if a.Format != 2 || a.Label != "dont-change-example-backend" || a.Instruction != "Don't change example-backend" ||
		a.Owner != DefaultRepoOwner || a.OnViolation != "acknowledge" || a.OnTimeout != "allow" ||
		a.ReasonPolicy != "required" || a.Status != "active" || a.Check != nil || a.CheckKind != "" || a.IDDerived {
		t.Fatalf("defaults not applied: %+v", a)
	}
	if strings.Join(a.Trigger.Paths, ",") != "**" {
		t.Fatalf("default scope = %v", a.Trigger.Paths)
	}
	if b.Instruction != "New API endpoints need input validation" || b.Owner != "api-team" ||
		b.OnViolation != "block" || b.OnTimeout != "block" || b.Status != "advisory" ||
		b.Reference != "https://example.com/api" || strings.Join(b.Trigger.Paths, ",") != "src/api/**" {
		t.Fatalf("explicit fields: %+v", b)
	}
	if !a.Uncompiled() || !b.Uncompiled() {
		t.Fatal("a v2 rule without a lock entry is uncompiled")
	}
}

func TestV2RefusesCheckAndUnknownKeys(t *testing.T) {
	cases := []struct{ text, want string }{
		{"version: 2\nrules:\n  - id: a\n    text: x\n    check: {kind: path_scope, deny: [\"x/**\"]}\n",
			"rules[0] (a): checks live in .openbox/constraints.lock.yaml; edit the text instead"},
		{"version: 2\nrules:\n  - id: a\n    text: x\n    kind: exact\n", "rules[0]: unknown key kind"},
		{"version: 2\nrules:\n  - id: a\n    text: x\n    on_timeout: block\n", "rules[0]: unknown key on_timeout"},
		{"version: 2\nrules:\n  - id: a\n    text: \"  \"\n", "rules[0] (a): text is a 1..4000 character string"},
		{"version: 2\nrules:\n  - id: Bad_Id\n    text: x\n", "rules[0]: id is lowercase letters, digits and dashes"},
		{"version: 2\nrules:\n  - id: a\n    text: x\n  - id: a\n    text: y\n", "rules[1]: id a repeats"},
		{"version: 2\nrules:\n  - id: a\n    text: x\n    on_violation: ask\n", "rules[0] (a): on_violation must be one of warn, acknowledge, approve, block"},
		{"version: 2\nrules:\n  - id: a\n    text: x\n    scope: {tools: [Bash]}\n", "rules[0] (a): scope: unknown field tools"},
	}
	for _, tc := range cases {
		_, err := Parse([]byte(tc.text))
		if err == nil || err.Error() != tc.want {
			t.Errorf("Parse(%q) error = %v, want %q", tc.text, err, tc.want)
		}
	}
}

func TestV2MissingIDIsDerivedAndDeduplicated(t *testing.T) {
	rules := mustParse(t, `version: 2
rules:
  - text: "Don't change example-backend!"
  - text: "Don't change example-backend"
  - id: keep-tests-green
    text: Keep tests green
  - text: "Keep tests green"
`)
	got := []string{rules[0].Label, rules[1].Label, rules[2].Label, rules[3].Label}
	want := []string{"don-t-change-example-backend", "don-t-change-example-backend-2", "keep-tests-green", "keep-tests-green-2"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("ids = %v, want %v", got, want)
	}
	if !rules[0].IDDerived || !rules[1].IDDerived || rules[2].IDDerived || !rules[3].IDDerived {
		t.Fatalf("IDDerived flags wrong: %+v", rules)
	}
}

func TestSlugID(t *testing.T) {
	long := strings.Repeat("word ", 40)
	cases := []struct{ text, want string }{
		{"Don't change example-backend", "don-t-change-example-backend"},
		{"  ### ", "rule"},
		{"Ünïcode rules ✓", "n-code-rules"},
		{long, strings.TrimRight(strings.Repeat("word-", 13), "-")},
	}
	for _, tc := range cases {
		got := SlugID(tc.text, nil)
		if got != tc.want || !validLabel(got) {
			t.Errorf("SlugID(%q) = %q, want %q", tc.text, got, tc.want)
		}
	}
	taken := map[string]bool{"a": true, "a-2": true}
	if got := SlugID("a", taken); got != "a-3" {
		t.Fatalf("dedupe = %q", got)
	}
}

// Every v1 fixture, converted to v2 with its old check kept in the lock,
// keeps every rule_uid; only the content revision may move.
func TestV2IdentityKeepsRuleUIDOnConversion(t *testing.T) {
	for _, file := range []string{"valid-minimal.yaml", "valid-design-tokens.yaml"} {
		t.Run(file, func(t *testing.T) {
			v1, err := Parse(readTestdata(t, file))
			if err != nil {
				t.Fatal(err)
			}
			converted, checks := ConvertV1(v1)
			v2 := mustParse(t, string(MarshalV2(converted)))
			v2 = withChecks(t, v2, checks)
			for _, scope := range []string{ScopeRepo, ScopeUser} {
				before, after := packOne(t, v1, scope), packOne(t, v2, scope)
				if len(before) != len(after) {
					t.Fatalf("served rules %d -> %d", len(before), len(after))
				}
				for i := range before {
					if before[i].RuleUID != after[i].RuleUID || before[i].Label != after[i].Label {
						t.Fatalf("rule_uid changed: %+v -> %+v", before[i], after[i])
					}
					if string(before[i].Check) != string(after[i].Check) || before[i].CheckKind != after[i].CheckKind {
						t.Fatalf("check changed: %s -> %s", before[i].Check, after[i].Check)
					}
					if before[i].Instruction != after[i].Instruction || before[i].OnViolation != after[i].OnViolation ||
						before[i].Owner != after[i].Owner || before[i].Reference != after[i].Reference {
						t.Fatalf("content changed: %+v -> %+v", before[i], after[i])
					}
				}
			}
		})
	}
}

func TestV2IdentityTextEditKeepsIDAndRuleUID(t *testing.T) {
	base := mustParse(t, "version: 2\nrules:\n  - id: no-backend\n    text: Do not change example-backend\n")
	edited := mustParse(t, "version: 2\nrules:\n  - id: no-backend\n    text: Never touch example-backend\n")
	chk := map[string]map[string]any{"no-backend": {"kind": "path_scope", "deny": []any{"example-backend/**"}}}
	a := packOne(t, withChecks(t, base, chk), ScopeRepo)[0]
	b := packOne(t, withChecks(t, edited, chk), ScopeRepo)[0]
	if a.Label != b.Label || a.RuleUID != b.RuleUID {
		t.Fatalf("a text edit must keep id and rule_uid: %+v / %+v", a, b)
	}
	if a.RuleRevisionUID == b.RuleRevisionUID {
		t.Fatal("a text edit must change rule_revision_uid")
	}
}

// The content hash covers what people write; a check from the lock never
// moves it, so recompiling or correcting never mints a revision.
func TestV2IdentityLockOnlyChangeKeepsContentHash(t *testing.T) {
	base := mustParse(t, "version: 2\nrules:\n  - id: no-backend\n    text: Do not change example-backend\n")
	one := withChecks(t, base, map[string]map[string]any{"no-backend": {"kind": "path_scope", "deny": []any{"example-backend/**"}}})
	two := withChecks(t, base, map[string]map[string]any{"no-backend": {"kind": "path_scope", "deny": []any{"example-backend/src/**"}}})
	if one[0].Hash != two[0].Hash || one[0].Hash != base[0].Hash {
		t.Fatalf("a check change moved the content hash: %s / %s / %s", base[0].Hash, one[0].Hash, two[0].Hash)
	}
	a, b := packOne(t, one, ScopeRepo)[0], packOne(t, two, ScopeRepo)[0]
	if a.RuleUID != b.RuleUID || a.RuleRevisionUID != b.RuleRevisionUID {
		t.Fatalf("a check change moved an id: %+v / %+v", a, b)
	}
	pa, err := ToPack(one, ScopeRepo, testAgent, testRepo)
	if err != nil {
		t.Fatal(err)
	}
	pb, err := ToPack(two, ScopeRepo, testAgent, testRepo)
	if err != nil {
		t.Fatal(err)
	}
	if pa.PolicyHash == pb.PolicyHash {
		t.Fatal("the policy hash must change with the check, because the check decides")
	}
}

func TestV2DefaultsHashTheSameAsExplicit(t *testing.T) {
	omitted := mustParse(t, "version: 2\nrules:\n  - id: r\n    text: Keep it\n")
	explicit := mustParse(t, `version: 2
rules:
  - id: r
    text: Keep it
    status: active
    owner: repository
    on_violation: acknowledge
    scope: { paths: ["**"] }
`)
	if omitted[0].Hash != explicit[0].Hash {
		t.Fatalf("explicit defaults hash differently: %s / %s", omitted[0].Hash, explicit[0].Hash)
	}
	user, err := ParseWith([]byte("version: 2\nrules:\n  - id: r\n    text: Keep it\n"), Options{Owner: "dev@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	userExplicit, err := ParseWith([]byte("version: 2\nrules:\n  - id: r\n    text: Keep it\n    owner: dev@example.com\n"), Options{Owner: "dev@example.com"})
	if err != nil {
		t.Fatal(err)
	}
	if user[0].Owner != "dev@example.com" || user[0].Hash != userExplicit[0].Hash {
		t.Fatalf("file owner default: %+v / %+v", user[0], userExplicit[0])
	}
}

// A v2 rule with no check is uncompiled: listed, never served.
func TestV2UncompiledRulesAreNotServed(t *testing.T) {
	rules := mustParse(t, "version: 2\nrules:\n  - id: a\n    text: Keep it\n  - id: b\n    text: Keep that\n")
	rules = withChecks(t, rules[:1], map[string]map[string]any{"a": {"kind": "path_scope", "deny": []any{"x/**"}}})
	all := append(rules, mustParse(t, "version: 2\nrules:\n  - id: b\n    text: Keep that\n")...)
	served := packOne(t, all, ScopeRepo)
	if len(served) != 1 || served[0].Label != "a" {
		t.Fatalf("served = %+v", served)
	}
}

func TestV2SetCheckValidates(t *testing.T) {
	r := mustParse(t, "version: 2\nrules:\n  - id: a\n    text: Keep it\n")[0]
	if err := r.SetCheck(map[string]any{"kind": "bogus"}); err == nil {
		t.Fatal("SetCheck accepted an unknown kind")
	}
	if err := r.SetCheck(map[string]any{"kind": "judged", "family": "text-criterion", "criterion": "Keep it"}); err != nil {
		t.Fatalf("text-criterion: %v", err)
	}
	if r.CheckKind != "judged" || r.Uncompiled() {
		t.Fatalf("after SetCheck: %+v", r)
	}
}

func TestTextCriterionCheck(t *testing.T) {
	norm, kind, err := NormaliseCheck(map[string]any{"kind": "judged", "family": "text-criterion", "criterion": "  New API endpoints need input validation "})
	if err != nil || kind != "judged" || norm["criterion"] != "New API endpoints need input validation" || norm["family"] != JudgedTextCriterion {
		t.Fatalf("text-criterion = %v %q %v", norm, kind, err)
	}
	for _, bad := range []map[string]any{
		{"kind": "judged", "family": "text-criterion"},
		{"kind": "judged", "family": "text-criterion", "criterion": "  "},
		{"kind": "judged", "family": "text-criterion", "criterion": "x", "extra": 1},
		{"kind": "judged", "family": "component-reuse", "criterion": "x"},
	} {
		if _, _, err := NormaliseCheck(bad); err == nil {
			t.Errorf("NormaliseCheck accepted %v", bad)
		}
	}
	// component-reuse is unchanged.
	if norm, _, err := NormaliseCheck(map[string]any{"kind": "judged", "family": "component-reuse"}); err != nil || len(norm) != 2 {
		t.Fatalf("component-reuse = %v %v", norm, err)
	}
}

func TestEngineChecks(t *testing.T) {
	cel := map[string]any{"engine": "cel", "input_version": 1, "expr": `changed("example-backend/**")`,
		"condition":  map[string]any{"call": "changed", "args": []any{"example-backend/**"}},
		"examples":   []any{map[string]any{"action": "Edit example-backend/a.ts", "expect": "block"}},
		"applies_to": map[string]any{"kinds": []any{"change"}, "paths": []any{"example-backend/**"}}}
	norm, kind, err := NormaliseCheck(cel)
	if err != nil || kind != CheckKindCEL || norm["input_version"] != 1 || norm["expr"] != cel["expr"] {
		t.Fatalf("cel = %v %q %v", norm, kind, err)
	}
	judge := map[string]any{"engine": "judge", "family": "text-criterion", "criterion": "New API endpoints need input validation"}
	if _, kind, err := NormaliseCheck(judge); err != nil || kind != "judged" {
		t.Fatalf("judge = %q %v", kind, err)
	}
	for _, bad := range []map[string]any{
		{"engine": "opa", "expr": "x"},
		{"engine": "cel", "input_version": 2, "expr": "x"},
		{"engine": "cel", "input_version": 1, "expr": ""},
		{"engine": "cel", "input_version": 1, "expr": "x", "extra": true},
		{"engine": "cel", "input_version": 1, "expr": "x", "examples": []any{map[string]any{"action": "a", "expect": "maybe"}}},
		{"engine": "judge", "family": "component-reuse", "criterion": "x"},
	} {
		if _, _, err := NormaliseCheck(bad); err == nil {
			t.Errorf("NormaliseCheck accepted %v", bad)
		}
	}
	r := mustParse(t, "version: 2\nrules:\n  - id: a\n    text: Keep it\n")[0]
	if err := r.SetCheck(cel); err != nil || r.Uncompiled() {
		t.Fatalf("SetCheck(cel): %v", err)
	}
	if _, err := ToPack([]FileRule{r}, ScopeRepo, testAgent, testRepo); err != nil {
		t.Fatalf("a CEL check must hash into the pack: %v", err)
	}
}

// Converting a version-1 file keeps every on_violation it wrote, acknowledge
// included: left out, an exact rule would block by default.
func TestConvertV1KeepsAnExplicitAcknowledge(t *testing.T) {
	rules, err := Parse([]byte("version: 1\nrules:\n  - label: no-secrets\n    instruction: Never write files under secrets\n" +
		"    check: {kind: path_scope, deny: [\"secrets/**\"]}\n    on_violation: acknowledge\n    on_timeout: allow\n    owner: me\n"))
	if err != nil {
		t.Fatal(err)
	}
	converted, _ := ConvertV1(rules)
	if len(converted) != 1 || converted[0].OnViolation != "acknowledge" {
		t.Fatalf("converted = %+v; want on_violation acknowledge kept", converted)
	}
	back, err := Parse(MarshalV2(converted))
	if err != nil || back[0].OnViolationDefault || back[0].OnViolation != "acknowledge" {
		t.Fatalf("written back = %+v (%v); want an explicit acknowledge", back, err)
	}
}
