package rulefile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/decide"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

func readTestdata(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The expected content hashes come from an independent encoder (Python
// json.dumps with sort_keys, compact separators, ensure_ascii=False) over
// the backend's content document, not from this package.
func TestParseValidFiles(t *testing.T) {
	cases := []struct {
		file string
		want []FileRule
	}{
		{
			file: "valid-minimal.yaml",
			want: []FileRule{{
				Format:       1,
				Label:        "no-backend",
				Status:       "active",
				Instruction:  "Do not change example-backend",
				Trigger:      Trigger{Paths: []string{"**"}},
				Check:        map[string]any{"kind": "path_scope", "deny": []string{"example-backend/**"}, "allow": []string{}},
				CheckKind:    "path_scope",
				OnViolation:  "acknowledge",
				OnTimeout:    "acknowledge",
				ReasonPolicy: "required",
				Owner:        "platform-team",
				Reference:    "",
				Hash:         "a53fee9e8332d0a07bf788fbac76221f4751a56cec72ebad5ee99366949b12be",
			}},
		},
		{
			file: "valid-design-tokens.yaml",
			want: []FileRule{
				{
					Format:      1,
					Label:       "design-system",
					Status:      "advisory",
					Instruction: "Follow the design system",
					Trigger:     Trigger{Paths: []string{"web/src/**/*.css", "web/src/**/*.tsx"}},
					Check: map[string]any{
						"kind":                "design_tokens",
						"patterns":            []string{"hex", "inline_style", "rgb"},
						"allowlist_reference": "web/src/globals.css",
						"files":               []string{"**"},
					},
					CheckKind:    "design_tokens",
					OnViolation:  "block",
					OnTimeout:    "block",
					ReasonPolicy: "optional",
					Owner:        "design-team",
					Reference:    "https://example.com/design-system",
					Hash:         "02d39a88b3036a6d6ee7bbea19f9f09fdc275513abaae0cd6f19e641d0fba480",
				},
				{
					Format:       1,
					Label:        "ticket-first",
					Status:       "active",
					Instruction:  "Reference and read the ticket before changing code",
					Trigger:      Trigger{Paths: []string{"**"}},
					Check:        map[string]any{"kind": "sequence", "require": []string{"ticket_read", "ticket_reference"}},
					CheckKind:    "sequence",
					OnViolation:  "approve",
					OnTimeout:    "block",
					ReasonPolicy: "required",
					Owner:        "platform-team",
					Reference:    "",
					Hash:         "88dbe869cfb4f4f20303ac86d83dffa423f1b99b427397c7c8b1b27ce4a42997",
				},
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			got, err := Parse(readTestdata(t, tc.file))
			if err != nil {
				t.Fatalf("Parse: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Parse mismatch\n got: %#v\nwant: %#v", got, tc.want)
			}
		})
	}
}

// Each message is the backend repo sync's text for the same file, so a
// developer sees the same refusal locally as the dashboard shows.
func TestParseRejectsBadFiles(t *testing.T) {
	cases := []struct {
		file string
		want string
	}{
		{"bad-version.yaml", "version must be 1 or 2"},
		{"unknown-top-key.yaml", "unknown top-level key defaults"},
		{"too-many-rules.yaml", "at most 200 rules"},
		{"bad-check.yaml", "rules[0] (bad-kind): check.kind must be one of path_scope, design_tokens, sequence, judged"},
	}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			got, err := Parse(readTestdata(t, tc.file))
			if err == nil {
				t.Fatalf("Parse accepted %s: %#v", tc.file, got)
			}
			if err.Error() != tc.want {
				t.Fatalf("error = %q, want %q", err.Error(), tc.want)
			}
		})
	}
}

const ruleTail = `
    on_violation: acknowledge
    on_timeout: acknowledge
    owner: platform-team
`

func oneRule(fields string) string {
	return "version: 1\nrules:\n  - label: r1\n    instruction: Keep it\n" + fields + ruleTail
}

const pathCheck = "    check: {kind: path_scope, deny: [\"x/**\"]}\n"

func TestParseRejectsInline(t *testing.T) {
	cases := []struct {
		name string
		text string
		want string
	}{
		{"empty document", "", ".openbox/constraints.yaml must be a mapping"},
		{"scalar document", "hello", ".openbox/constraints.yaml must be a mapping"},
		{"list document", "- 1", ".openbox/constraints.yaml must be a mapping"},
		{"unknown keys in object order", "version: 1\nrules: []\nzeta: 1\nalpha: 2\n7: x\n", "unknown top-level key 7, zeta, alpha"},
		{"version string", "version: \"1\"\nrules: []\n", "version must be 1 or 2"},
		{"rules not a list", "version: 1\nrules: {}\n", "rules must be a list"},
		{"rule not a mapping", "version: 1\nrules: [x]\n", "rules[0] must be a mapping"},
		{"unknown rule key", oneRule(pathCheck + "    severity: high\n"), "rules[0]: unknown key severity"},
		{"bad label", "version: 1\nrules:\n  - label: Bad_Label\n", "rules[0]: label is lowercase letters, digits and dashes"},
		{"label repeats", "version: 1\nrules:\n" +
			"  - {label: r1, instruction: a, check: {kind: path_scope, deny: [x]}, on_violation: acknowledge, on_timeout: acknowledge, owner: o}\n" +
			"  - {label: r1, instruction: b, check: {kind: path_scope, deny: [x]}, on_violation: acknowledge, on_timeout: acknowledge, owner: o}\n",
			"rules[1]: label r1 repeats"},
		{"bad status", oneRule(pathCheck + "    status: retired\n"), "rules[0]: status must be one of draft, active, advisory, probation, disabled"},
		{"blank instruction", "version: 1\nrules:\n  - label: r1\n    instruction: \"   \"\n" + pathCheck + ruleTail,
			"rules[0] (r1): instruction is a 1..4000 character string"},
		{"missing owner", "version: 1\nrules:\n  - {label: r1, instruction: a, check: {kind: path_scope, deny: [x]}, on_violation: acknowledge, on_timeout: acknowledge}\n",
			"rules[0] (r1): owner is a 1..255 character string"},
		{"null reference", oneRule(pathCheck + "    reference: null\n"), "rules[0] (r1): reference is a string of at most 1024 characters"},
		{"bad reason policy", oneRule(pathCheck + "    reason_policy: sometimes\n"), "rules[0] (r1): reason_policy is optional or required"},
		{"blocking rule that acknowledges on timeout",
			"version: 1\nrules:\n  - {label: r1, instruction: a, check: {kind: path_scope, deny: [x]}, on_violation: block, on_timeout: acknowledge, owner: o}\n",
			"rules[0] (r1): a rule that blocks must also block on timeout"},
		{"approve rule that allows on timeout",
			"version: 1\nrules:\n  - {label: r1, instruction: a, check: {kind: path_scope, deny: [x]}, on_violation: approve, on_timeout: allow, owner: o}\n",
			"rules[0] (r1): a rule that needs an admin must also block on timeout"},
		{"missing on_timeout",
			"version: 1\nrules:\n  - {label: r1, instruction: a, check: {kind: path_scope, deny: [x]}, on_violation: acknowledge, owner: o}\n",
			"rules[0] (r1): on_timeout must be one of allow, acknowledge, block"},
		{"path_scope with no globs", oneRule("    check: {kind: path_scope}\n"), "rules[0] (r1): path_scope needs a deny or an allow glob"},
		{"escaping glob", oneRule("    check: {kind: path_scope, deny: [\"a/../b\"]}\n"), "rules[0] (r1): path_scope.deny: \"a/../b\" escapes the repository"},
		{"absolute glob", oneRule("    check: {kind: path_scope, allow: [\"/etc/**\"]}\n"), "rules[0] (r1): path_scope.allow: \"/etc/**\" must be repo-relative with forward slashes"},
		{"repeated glob", oneRule("    check: {kind: path_scope, deny: [a, a]}\n"), "rules[0] (r1): path_scope.deny repeats a glob"},
		{"check field unknown", oneRule("    check: {kind: path_scope, deny: [a], extra: 1}\n"), "rules[0] (r1): path_scope: unknown field extra"},
		{"check not object", oneRule("    check: path_scope\n"), "rules[0] (r1): check must be an object"},
		{"unknown pattern", oneRule("    check: {kind: design_tokens, patterns: [hex, 12], allowlist_reference: a.css}\n"), "rules[0] (r1): design_tokens: unknown pattern 12"},
		{"unknown requirement", oneRule("    check: {kind: sequence, require: [ticket_closed]}\n"), "rules[0] (r1): sequence: unknown requirement ticket_closed"},
		{"unknown family", oneRule("    check: {kind: judged, family: style}\n"), "rules[0] (r1): judged: unknown family style"},
		{"trigger not object", oneRule(pathCheck + "    trigger: [a]\n"), "rules[0] (r1): trigger must be an object"},
		{"trigger with no paths", oneRule(pathCheck + "    trigger: {paths: []}\n"), "rules[0] (r1): trigger.paths needs at least one glob"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Parse([]byte(tc.text))
			if err == nil {
				t.Fatalf("Parse accepted: %#v", got)
			}
			if err.Error() != tc.want {
				t.Fatalf("error = %q, want %q", err.Error(), tc.want)
			}
		})
	}
}

// YAML-level refusals: the backend appends js-yaml's own first error line,
// which no Go parser reproduces, so only the stable prefix is compared.
func TestParseRejectsInvalidYAML(t *testing.T) {
	const prefix = ".openbox/constraints.yaml is not valid YAML: "
	cases := map[string]string{
		"syntax":          "version: [1\n",
		"custom tag":      "version: 1\nrules: !rules []\n",
		"timestamp tag":   "version: 1\nrules:\n  - label: !!timestamp 2001-12-14\n",
		"two documents":   "version: 1\nrules: []\n---\nversion: 1\nrules: []\n",
		"duplicate key":   "version: 1\nversion: 1\nrules: []\n",
		"non-scalar key":  "version: 1\nrules: []\n? [a]\n: b\n",
		"binary tag":      "version: 1\nrules: !!binary aGVsbG8=\n",
		"undefined alias": "version: 1\nrules: *nothing\n",
		"recursive alias": "version: 1\nrules: &r [*r]\n",
	}
	for name, text := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Parse([]byte(text))
			if err == nil || !strings.HasPrefix(err.Error(), prefix) {
				t.Fatalf("error = %v, want prefix %q", err, prefix)
			}
		})
	}
}

func TestParseRejectsOversizedFile(t *testing.T) {
	text := "version: 1\nrules: []\n#" + strings.Repeat("x", 256*1024)
	_, err := Parse([]byte(text))
	if err == nil || err.Error() != ".openbox/constraints.yaml is larger than 262144 bytes" {
		t.Fatalf("error = %v", err)
	}
}

// The file is read under YAML's JSON schema, as the backend reads it: an
// unquoted date stays a string, 1.0 is the number 1, aliases resolve, and
// null means "absent" wherever the backend uses ??.
func TestParseJSONSchemaSemantics(t *testing.T) {
	text := "version: 1.0\nrules:\n" +
		"  - label: dated\n    status: null\n    instruction: 2001-12-14\n" +
		"    check: &scope {kind: path_scope, deny: [\"b/**\", \"a/**\"], allow: null}\n" +
		"    trigger: null\n    reason_policy: null\n" + ruleTail +
		"  - label: aliased\n    instruction: Same scope\n    check: *scope\n" + ruleTail
	got, err := Parse([]byte(text))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d rules", len(got))
	}
	r := got[0]
	if r.Instruction != "2001-12-14" || r.Status != "active" || r.ReasonPolicy != "required" {
		t.Fatalf("rule 0 = %#v", r)
	}
	if !reflect.DeepEqual(r.Trigger.Paths, []string{"**"}) {
		t.Fatalf("trigger = %#v", r.Trigger)
	}
	wantCheck := map[string]any{"kind": "path_scope", "deny": []string{"a/**", "b/**"}, "allow": []string{}}
	if !reflect.DeepEqual(r.Check, wantCheck) || !reflect.DeepEqual(got[1].Check, wantCheck) {
		t.Fatalf("checks = %#v / %#v", r.Check, got[1].Check)
	}
}

func TestParseEmptyRules(t *testing.T) {
	got, err := Parse([]byte("version: 1\nrules: []\n"))
	if err != nil || len(got) != 0 || got == nil {
		t.Fatalf("Parse = %#v, %v; want an empty, non-nil list", got, err)
	}
}

// The policy hash of rules as the pack carries them matches the shared
// vectors core and the backend both reproduce.
func TestPolicyHashMatchesSharedVectors(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "decide", "testdata", "hash-vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Policy []struct {
			Name       string            `json:"name"`
			Members    []json.RawMessage `json:"members"`
			Settings   decide.Settings   `json:"settings"`
			PolicyHash string            `json:"policy_hash"`
		} `json:"policy"`
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	if len(v.Policy) < 8 {
		t.Fatalf("only %d policy vectors; the file was truncated", len(v.Policy))
	}
	for _, pv := range v.Policy {
		t.Run(pv.Name, func(t *testing.T) {
			rules := make([]orgconstraints.Rule, 0, len(pv.Members))
			for _, m := range pv.Members {
				var r orgconstraints.Rule
				if err := json.Unmarshal(m, &r); err != nil {
					t.Fatal(err)
				}
				rules = append(rules, r)
			}
			got, err := PolicyHash(rules, pv.Settings)
			if err != nil {
				t.Fatalf("PolicyHash: %v", err)
			}
			if got != pv.PolicyHash {
				t.Fatalf("PolicyHash = %s, want %s", got, pv.PolicyHash)
			}
		})
	}
}

const (
	testAgent = "7d0c8f8e-3c1b-4c3a-9a43-2f6b0b9d1e55"
	testRepo  = "github.com/acme/web"
)

func TestToPackIdentifiersAndValidity(t *testing.T) {
	rules, err := Parse(readTestdata(t, "valid-design-tokens.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := ToPack(rules, ScopeRepo, testAgent, testRepo)
	if err != nil {
		t.Fatalf("ToPack: %v", err)
	}
	if p.PackVersion != 1 || p.Generation != 1 || p.AgentID != testAgent || p.Repo != testRepo || p.Readiness != "ready" {
		t.Fatalf("pack header = %+v", p)
	}
	if len(p.PolicyHash) != 64 || ETag(p) != `"`+p.PolicyHash+`"` {
		t.Fatalf("policy hash %q, etag %q", p.PolicyHash, ETag(p))
	}
	if p.Settings["judged_interruption_cap"] != decide.DefaultJudgedCap {
		t.Fatalf("settings = %v", p.Settings)
	}
	if !p.Active() {
		t.Fatal("a ready pack with rules is not active")
	}
	seen := map[string]bool{}
	for _, r := range p.Rules {
		for _, id := range []string{r.RuleUID, r.RuleRevisionUID, r.StatusRevisionUID} {
			u, err := uuid.Parse(id)
			if err != nil || u.String() != id {
				t.Fatalf("rule %s: %q is not a lowercase UUID", r.Label, id)
			}
			if seen[id] {
				t.Fatalf("identifier %s repeats", id)
			}
			seen[id] = true
		}
		if r.ScopeType != ScopeRepo || r.ScopeRef != testRepo {
			t.Fatalf("rule %s scope = %s/%s", r.Label, r.ScopeType, r.ScopeRef)
		}
	}
	hash, err := PolicyHash(p.Rules, decide.Settings{JudgedInterruptionCap: decide.DefaultJudgedCap})
	if err != nil || hash != p.PolicyHash {
		t.Fatalf("pack policy hash %s, recomputed %s (%v)", p.PolicyHash, hash, err)
	}

	again, err := ToPack(rules, ScopeRepo, testAgent, testRepo)
	if err != nil || !reflect.DeepEqual(again, p) {
		t.Fatalf("ToPack is not deterministic: %v", err)
	}
}

func TestToPackRuleIdentity(t *testing.T) {
	base, err := Parse([]byte(oneRule(pathCheck)))
	if err != nil {
		t.Fatal(err)
	}
	edited, err := Parse([]byte(strings.Replace(oneRule(pathCheck), "Keep it", "Keep it tidy", 1)))
	if err != nil {
		t.Fatal(err)
	}
	restatused, err := Parse([]byte(oneRule(pathCheck + "    status: advisory\n")))
	if err != nil {
		t.Fatal(err)
	}
	pack := func(rules []FileRule, scope string) orgconstraints.Rule {
		t.Helper()
		p, err := ToPack(rules, scope, testAgent, testRepo)
		if err != nil {
			t.Fatal(err)
		}
		return p.Rules[0]
	}
	a, b, c, u := pack(base, ScopeRepo), pack(edited, ScopeRepo), pack(restatused, ScopeRepo), pack(base, ScopeUser)
	if a.RuleUID != b.RuleUID || a.RuleRevisionUID == b.RuleRevisionUID {
		t.Fatalf("an edit must keep the rule and change its revision: %+v / %+v", a, b)
	}
	if a.RuleRevisionUID != c.RuleRevisionUID || a.StatusRevisionUID == c.StatusRevisionUID {
		t.Fatalf("a status change must keep the revision and change the status revision: %+v / %+v", a, c)
	}
	if a.RuleUID == u.RuleUID || u.ScopeType != ScopeUser || u.ScopeRef != "" {
		t.Fatalf("a user rule must not share a repo rule's identity: %+v / %+v", a, u)
	}
}

// Draft and disabled rules never reach an agent, as the backend's snapshot
// serves only active, advisory and probation rules.
func TestToPackServesOnlyServedStatuses(t *testing.T) {
	text := "version: 1\nrules:\n" +
		"  - {label: d, status: draft, instruction: a, check: {kind: path_scope, deny: [x]}, on_violation: acknowledge, on_timeout: acknowledge, owner: o}\n" +
		"  - {label: x, status: disabled, instruction: a, check: {kind: path_scope, deny: [x]}, on_violation: acknowledge, on_timeout: acknowledge, owner: o}\n" +
		"  - {label: p, status: probation, instruction: a, check: {kind: path_scope, deny: [x]}, on_violation: acknowledge, on_timeout: acknowledge, owner: o}\n"
	rules, err := Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	p, err := ToPack(rules, ScopeRepo, testAgent, testRepo)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Rules) != 1 || p.Rules[0].Label != "p" || p.Readiness != "ready" {
		t.Fatalf("rules = %+v readiness %s", p.Rules, p.Readiness)
	}

	empty, err := ToPack(rules[:2], ScopeRepo, testAgent, testRepo)
	if err != nil {
		t.Fatal(err)
	}
	if empty.Readiness != "ready-empty" || len(empty.Rules) != 0 || empty.Generation != 1 || len(empty.PolicyHash) != 64 {
		t.Fatalf("empty pack = %+v", empty)
	}
}

func TestToPackRejectsBadArguments(t *testing.T) {
	rules, err := Parse(readTestdata(t, "valid-minimal.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ToPack(rules, "org", testAgent, testRepo); err == nil {
		t.Fatal("ToPack accepted an unknown scope")
	}
	for _, repo := range []string{"", "acme/web", "GitHub.com/Acme/Web", "github.com/acme/web/extra"} {
		if _, err := ToPack(rules, ScopeRepo, testAgent, repo); err == nil {
			t.Fatalf("ToPack accepted repo %q", repo)
		}
	}
	if _, err := ToPack(append(rules, rules[0]), ScopeRepo, testAgent, testRepo); err == nil {
		t.Fatal("ToPack accepted a label twice")
	}
}

// Facts built from a local pack pass the strict facts parser core uses, so
// the copied decider can consume them unchanged.
func TestToPackFactsPassCoreFactsParser(t *testing.T) {
	root := t.TempDir()
	for _, file := range []string{"valid-minimal.yaml", "valid-design-tokens.yaml"} {
		t.Run(file, func(t *testing.T) {
			rules, err := Parse(readTestdata(t, file))
			if err != nil {
				t.Fatal(err)
			}
			p, err := ToPack(rules, ScopeRepo, testAgent, testRepo)
			if err != nil {
				t.Fatal(err)
			}
			cached := &orgconstraints.Cached{ETag: ETag(p), Pack: p}
			facts := orgconstraints.Evaluate(orgconstraints.Input{
				Pack:      cached,
				RepoRoot:  root,
				ActionID:  uuid.NewString(),
				AttemptID: uuid.NewString(),
				Changes: []constraints.FileChange{{
					Path:     filepath.Join(root, "example-backend", "main.go"),
					Op:       constraints.OpEdit,
					Added:    []string{"color: #ff0000"},
					Coverage: constraints.CoverageFull,
				}, {
					Path:     filepath.Join(root, "web", "src", "app.tsx"),
					Op:       constraints.OpEdit,
					Added:    []string{"<div style={{color: '#ff0000'}} />"},
					Coverage: constraints.CoverageFull,
				}},
			})
			if len(facts.Results) != len(p.Rules) {
				t.Fatalf("facts carry %d results for %d rules", len(facts.Results), len(p.Rules))
			}
			if _, code := decide.ParseFacts(facts.Marshal()); code != "" {
				t.Fatalf("core facts parser refused local facts: %s\n%s", code, facts.Marshal())
			}
		})
	}
}
