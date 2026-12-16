package rulelock

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

const (
	testAgent = "7d0c8f8e-3c1b-4c3a-9a43-2f6b0b9d1e55"
	testRepo  = "github.com/acme/web"
	model     = "apple-afm/27.0"
	prompt    = "compile-1"
)

func pathCheck(glob string) map[string]any {
	return map[string]any{"kind": "path_scope", "deny": []any{glob}}
}

func parseRules(t *testing.T, text string) []rulefile.FileRule {
	t.Helper()
	rules, err := rulefile.Parse([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return rules
}

func served(t *testing.T, rules []rulefile.FileRule, f File) []orgconstraints.Rule {
	t.Helper()
	applied, err := f.Apply(rules)
	if err != nil {
		t.Fatal(err)
	}
	p, err := rulefile.ToPack(applied, rulefile.ScopeRepo, testAgent, testRepo)
	if err != nil {
		t.Fatal(err)
	}
	return p.Rules
}

const ruleText = "version: 2\nrules:\n  - id: no-backend\n    text: Do not change example-backend\n"

func compiled(t *testing.T, rules []rulefile.FileRule, check map[string]any) File {
	t.Helper()
	var f File
	if err := f.Put(rules[0], Entry{Method: MethodExact, Check: check, Explanation: "Blocks changes."}, model, prompt); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestRoundTripAndAtomicWrite(t *testing.T) {
	rules := parseRules(t, ruleText)
	f := compiled(t, rules, pathCheck("example-backend/**"))
	path := filepath.Join(t.TempDir(), ".openbox", "constraints.lock.yaml")
	if err := Write(path, f); err != nil {
		t.Fatal(err)
	}
	got, err := Read(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Entries) != 1 || got.Entries[0].ID != "no-backend" || got.Entries[0].Method != MethodExact ||
		got.Entries[0].CheckRevisionUID != f.Entries[0].CheckRevisionUID || got.Entries[0].Key != f.Entries[0].Key ||
		got.Entries[0].CorrectedBy != nil {
		t.Fatalf("round trip: %+v", got)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "\nversion: 1\n") || !strings.Contains(string(raw), "corrected_by: null") {
		t.Fatalf("file:\n%s", raw)
	}
	lockPath, err := LockPathFor(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(lockPath); err != nil {
		t.Fatalf("the write holds a lock file: %v", err)
	}
	if strings.HasPrefix(lockPath, filepath.Dir(path)) {
		t.Fatalf("the file lock %s is left beside the lockfile", lockPath)
	}
	entries, _ := os.ReadDir(filepath.Dir(path))
	if len(entries) != 1 || entries[0].Name() != "constraints.lock.yaml" {
		t.Fatalf("the repo's .openbox holds %v, want only the lockfile", entries)
	}
	other, _ := LockPathFor(filepath.Join(t.TempDir(), ".openbox", "constraints.lock.yaml"))
	if other == lockPath {
		t.Fatal("two repositories share one file lock")
	}
}

func TestReadMissingIsEmpty(t *testing.T) {
	f, err := Read(filepath.Join(t.TempDir(), "absent.yaml"))
	if err != nil || len(f.Entries) != 0 {
		t.Fatalf("missing lock: %+v %v", f, err)
	}
}

func TestReadRefusesBadFiles(t *testing.T) {
	for _, body := range []string{
		"version: 2\nentries: []\n",
		"version: 1\nentries:\n  - id: a\n    method: maybe\n",
		"version: 1\nentries: []\nextra: 1\n",
		"version: 1\nentries:\n  - {id: a, method: exact, key: k}\n  - {id: a, method: exact, key: k}\n",
	} {
		path := filepath.Join(t.TempDir(), "lock.yaml")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := Read(path); err == nil {
			t.Errorf("Read accepted %q", body)
		}
	}
}

func TestRecompileWithIdenticalCheckKeepsCheckRevision(t *testing.T) {
	rules := parseRules(t, ruleText)
	a := compiled(t, rules, pathCheck("example-backend/**"))
	b := compiled(t, rules, pathCheck("example-backend/**"))
	if a.Entries[0].CheckRevisionUID == "" || a.Entries[0].CheckRevisionUID != b.Entries[0].CheckRevisionUID {
		t.Fatalf("check_revision_uid moved: %s / %s", a.Entries[0].CheckRevisionUID, b.Entries[0].CheckRevisionUID)
	}
}

func TestCorrectionChangesOnlyCheckRevision(t *testing.T) {
	rules := parseRules(t, ruleText)
	f := compiled(t, rules, pathCheck("example-backend/**"))
	before := served(t, rules, f)[0]
	rev := f.Entries[0].CheckRevisionUID
	who := "dev@example.com"
	if err := f.Put(rules[0], Entry{Method: MethodExact, Check: pathCheck("example-backend/src/**"), CorrectedBy: &who}, model, prompt); err != nil {
		t.Fatal(err)
	}
	after := served(t, rules, f)[0]
	if f.Entries[0].CheckRevisionUID == rev {
		t.Fatal("a correction must change check_revision_uid")
	}
	if before.RuleUID != after.RuleUID || before.RuleRevisionUID != after.RuleRevisionUID {
		t.Fatalf("a correction moved a rule id: %+v / %+v", before, after)
	}
	if f.Entries[0].CorrectedBy == nil || *f.Entries[0].CorrectedBy != who {
		t.Fatalf("corrected_by = %v", f.Entries[0].CorrectedBy)
	}
	if len(f.Entries) != 1 {
		t.Fatalf("Put must replace the rule's entry: %+v", f.Entries)
	}
}

func TestStaleKeyMarksUncompiled(t *testing.T) {
	rules := parseRules(t, ruleText)
	f := compiled(t, rules, pathCheck("example-backend/**"))
	edited := parseRules(t, strings.Replace(ruleText, "Do not change", "Never change", 1))
	applied, err := f.Apply(edited)
	if err != nil {
		t.Fatal(err)
	}
	if !applied[0].Uncompiled() {
		t.Fatal("an entry whose key no longer matches the text must leave the rule uncompiled")
	}
	if got := f.Uncompiled(edited); len(got) != 1 || got[0] != "no-backend" {
		t.Fatalf("Uncompiled = %v", got)
	}
	rescoped := parseRules(t, ruleText+"    scope: { paths: [\"src/**\"] }\n")
	if applied, _ := f.Apply(rescoped); !applied[0].Uncompiled() {
		t.Fatal("a scope change must leave the rule uncompiled")
	}
	if fresh, _ := f.Apply(rules); fresh[0].Uncompiled() {
		t.Fatal("a matching entry compiles the rule")
	}
}

func TestDeletedLockKeepsRuleIDs(t *testing.T) {
	rules := parseRules(t, ruleText)
	f := compiled(t, rules, pathCheck("example-backend/**"))
	withLock, err := f.Apply(rules)
	if err != nil {
		t.Fatal(err)
	}
	none, err := File{}.Apply(rules)
	if err != nil {
		t.Fatal(err)
	}
	if !none[0].Uncompiled() {
		t.Fatal("without a lock the rule is uncompiled")
	}
	// The ids a decision binds to come from the human file alone.
	if withLock[0].Label != none[0].Label || withLock[0].Hash != none[0].Hash {
		t.Fatalf("ids moved without the lock: %+v / %+v", withLock[0], none[0])
	}
	pack := served(t, rules, f)[0]
	if err := none[0].SetCheck(pathCheck("example-backend/**")); err != nil {
		t.Fatal(err)
	}
	p, err := rulefile.ToPack(none, rulefile.ScopeRepo, testAgent, testRepo)
	if err != nil {
		t.Fatal(err)
	}
	if p.Rules[0].RuleUID != pack.RuleUID || p.Rules[0].RuleRevisionUID != pack.RuleRevisionUID {
		t.Fatalf("recompiling after a deleted lock moved ids: %+v / %+v", p.Rules[0], pack)
	}
}

func TestApplyRefusesAnInvalidCheck(t *testing.T) {
	rules := parseRules(t, ruleText)
	f := compiled(t, rules, pathCheck("example-backend/**"))
	f.Entries[0].Check = map[string]any{"kind": "bogus"}
	if _, err := f.Apply(rules); err == nil {
		t.Fatal("Apply accepted an invalid check")
	}
}

func TestKeyCoversTextScopeModelAndPrompt(t *testing.T) {
	base := Key("t", []string{"**"}, model, prompt)
	for _, other := range []string{
		Key("u", []string{"**"}, model, prompt),
		Key("t", []string{"src/**"}, model, prompt),
		Key("t", []string{"**"}, "other-model", prompt),
		Key("t", []string{"**"}, model, "compile-2"),
	} {
		if other == base {
			t.Fatal("the key must cover text, scope, model and prompt version")
		}
	}
	if len(base) != 64 {
		t.Fatalf("key = %q", base)
	}
}

func TestPathFor(t *testing.T) {
	if got := PathFor("/r/.openbox/constraints.yaml"); got != "/r/.openbox/constraints.lock.yaml" {
		t.Fatal(got)
	}
	if got := PathFor("/h/.openbox/rules.yaml"); got != "/h/.openbox/rules.lock.yaml" {
		t.Fatal(got)
	}
}
