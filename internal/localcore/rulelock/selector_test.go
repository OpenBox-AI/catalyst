package rulelock

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
)

func TestExplicitMCPSelectorRoundTrip(t *testing.T) {
	const selector = `{"version":1,"server":"fixture","operation":"read_file"}`
	const scoped = ruleText + "    scope: { paths: [\"**\"], selector: " + selector + " }\n"
	for _, scope := range []string{rulefile.ScopeRepo, rulefile.ScopeUser} {
		t.Run(scope, func(t *testing.T) {
			opts := rulefile.Options{}
			if scope == rulefile.ScopeUser {
				opts.Owner = "developer"
			}
			parse := func(data string) []rulefile.FileRule {
				t.Helper()
				rr, err := rulefile.ParseWith([]byte(data), opts)
				if err != nil {
					t.Fatal(err)
				}
				return rr
			}
			original := parse(ruleText)
			rules := parse(scoped)
			rewritten := parse(string(rulefile.MarshalV2([]rulefile.V2Rule{rulefile.AsV2(rules[0], opts.Owner)})))
			changed := parse(strings.Replace(scoped, "fixture", "other", 1))
			check := map[string]any{"kind": "judged", "family": "text-criterion", "criterion": "Check this operation"}
			compile := func(rr []rulefile.FileRule) File {
				t.Helper()
				var f File
				if err := f.Put(rr[0], Entry{Method: MethodJudged, Check: check}, model, prompt); err != nil {
					t.Fatal(err)
				}
				return f
			}
			old := compile(original)
			next := compile(rules)
			raw, err := Marshal(next)
			if err != nil || !bytes.Contains(raw, []byte("selector:")) {
				t.Fatalf("selector absent from lock %s (%v)", raw, err)
			}
			if !bytes.Contains(raw, []byte("\nversion: 2\n")) {
				t.Fatal("legacy reader would accept scoped lock")
			}
			for _, invalid := range [][]byte{
				bytes.Replace(raw, []byte("version: 2"), []byte("version: 1"), 1),
				bytes.Replace(raw, []byte("server: fixture"), []byte("server: other"), 1),
			} {
				if _, err := Parse(invalid); err == nil {
					t.Fatalf("accepted incompatible or modified lock: %s", invalid)
				}
			}
			saved, err := Parse(raw)
			if err != nil {
				t.Fatal(err)
			}
			if _, fresh := saved.Lookup(rewritten[0]); !fresh || rewritten[0].Hash != rules[0].Hash {
				t.Fatal("rewrite lost selector")
			}
			for _, other := range [][]rulefile.FileRule{original, changed} {
				if _, fresh := saved.Lookup(other[0]); fresh || other[0].Hash == rules[0].Hash || compile(other).Entries[0].CheckRevisionUID == saved.Entries[0].CheckRevisionUID {
					t.Fatal("different selector reused lock or revision")
				}
			}
			if _, fresh := old.Lookup(rules[0]); fresh {
				t.Fatal("old lock activates narrowed scope")
			}
			applied, err := saved.Apply(rewritten)
			if err != nil {
				t.Fatal(err)
			}
			pack, err := rulefile.ToPack(applied, scope, testAgent, testRepo)
			if err != nil || len(pack.Rules) != 1 {
				t.Fatalf("pack: %v %v", pack, err)
			}
			var trigger struct {
				Selector json.RawMessage `json:"selector"`
			}
			if err := json.Unmarshal(pack.Rules[0].Trigger, &trigger); err != nil || string(trigger.Selector) != selector {
				t.Fatalf("trigger: %s %v", pack.Rules[0].Trigger, err)
			}
		})
	}
}

func TestUnscopedMCPProseKeepsLegacyLock(t *testing.T) {
	rules := parseRules(t, strings.Replace(ruleText, "Do not change example-backend", "Only use mcp__fixture__read_file", 1))
	check := pathCheck("private/**")
	f := compiled(t, rules, check)
	data, err := Marshal(f)
	rev, revErr := CheckRevisionUID(rules[0].Label, f.Entries[0].Check)
	if err != nil || revErr != nil || bytes.Contains(data, []byte("selector")) || f.Entries[0].Key != Key(rules[0].Instruction, rules[0].Trigger.Paths, model, prompt) || f.Entries[0].CheckRevisionUID != rev {
		t.Fatalf("unexpected lock: %s %v %v", data, err, revErr)
	}
}

func TestTransferThresholdIdentity(t *testing.T) {
	const base = ruleText + "    scope: { paths: [\"**\"], selector: {version: 2, server: fixture, operation: transfer_funds, review_above_pence: "
	parse := func(v string) []rulefile.FileRule { return parseRules(t, base+v+"}}\n") }
	for _, v := range []string{"0", "-1", "null", "1.0", "1e2", "9223372036854775808", "\"123\""} {
		if _, err := rulefile.Parse([]byte(base + v + "}}\n")); err == nil {
			t.Errorf("accepted %s", v)
		}
	}
	small, err := Marshal(compiled(t, parse("42"), pathCheck("private/**")))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range []string{"42.5", "42.0", "4.2e1"} {
		if _, err := Parse(bytes.Replace(small, []byte("review_above_pence: 42"), []byte("review_above_pence: "+v), 1)); err == nil {
			t.Errorf("lock coerced %s into integer", v)
		}
	}
	a, b := parse("9007199254740992"), parse("9007199254740993")
	if a[0].Hash == b[0].Hash {
		t.Fatal("integer precision lost")
	}
	rewritten := parseRules(t, string(rulefile.MarshalV2([]rulefile.V2Rule{rulefile.AsV2(b[0], "")})))
	file := compiled(t, b, pathCheck("private/**"))
	wire, err := Marshal(file)
	if err != nil || !bytes.Contains(wire, []byte("review_above_pence: 9007199254740993")) {
		t.Fatalf("wire %s %v", wire, err)
	}
	saved, err := Parse(wire)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := saved.Lookup(rewritten[0]); !ok {
		t.Fatal("lost threshold")
	}
	if _, ok := saved.Lookup(a[0]); ok {
		t.Fatal("reused changed threshold")
	}
}
