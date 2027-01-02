package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/celcheck"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulelock"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
)

// fakeModel answers as the on-device model would for the three rules the
// design is judged by.
func fakeModel(calls *int) func(*app, string) celcheck.Proposer {
	return func(*app, string) celcheck.Proposer {
		return func(_ context.Context, text string, _ []string, _ []celcheck.Feedback) (celcheck.Proposal, error) {
			*calls++
			switch {
			case strings.Contains(text, "example-backend"):
				return celcheck.Proposal{
					Nodes:       []celcheck.Node{{Op: "call", Call: "changed", Args: []string{"example-backend/**"}}},
					Explanation: "Blocks changes to example-backend/**.",
					Examples: []celcheck.Example{{Action: "Edit example-backend/src/app.ts", Expect: celcheck.ExpectBlock},
						{Action: "Edit example-fe/src/app.tsx", Expect: celcheck.ExpectAllow}},
				}, nil
			case strings.Contains(text, "dependency"):
				return celcheck.Proposal{
					Nodes: []celcheck.Node{
						{Op: "any", Children: []int{1, 2}},
						{Op: "all", Children: []int{3, 4}},
						{Op: "all", Children: []int{5, 6}},
						{Op: "call", Call: "changed", Args: []string{"package.json"}},
						{Op: "not", Children: []int{7}},
						{Op: "call", Call: "changed", Args: []string{"go.mod"}},
						{Op: "not", Children: []int{8}},
						{Op: "call", Call: "changed", Args: []string{"package-lock.json"}},
						{Op: "call", Call: "changed", Args: []string{"go.sum"}},
					},
					Explanation: "Blocks a manifest change without its lockfile.",
					Examples: []celcheck.Example{{Action: "Edit package.json", Expect: celcheck.ExpectBlock},
						{Action: "Edit src/a.ts", Expect: celcheck.ExpectAllow}},
				}, nil
			}
			return celcheck.Proposal{CannotExpress: true, Explanation: "The on-device model judges each change against this rule."}, nil
		}
	}
}

func rulesFixture(t *testing.T) (root string, calls *int) {
	t.Helper()
	isolateHome(t)
	root = t.TempDir()
	t.Chdir(root)
	calls = new(int)
	prevC, prevM := rulesCompiler, rulesModelID
	t.Cleanup(func() { rulesCompiler, rulesModelID = prevC, prevM })
	rulesCompiler = fakeModel(calls)
	rulesModelID = func(*app) string { return "afm/test" }
	// A compile preview carries a replay over recorded history, whose window
	// is read from the clock: fixed, so a preview's document is too.
	prevNow := replayNow
	t.Cleanup(func() { replayNow = prevNow })
	replayNow = func() time.Time { return time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC) }
	return constraints.Canonical(root), calls
}

func runRulesJSON(t *testing.T, stdin string, args ...string) (map[string]any, int, string) {
	t.Helper()
	// The agent-session marker comes from the test's environment, which
	// TestMain scrubs; a test that sets it runs as the agent.
	a, out, errb := testApp(map[string]string{"CLAUDECODE": os.Getenv("CLAUDECODE")})
	a.stdin = strings.NewReader(stdin)
	code := a.run(append([]string{"rules"}, args...))
	var v map[string]any
	if code == exitOK {
		if err := json.Unmarshal(out.Bytes(), &v); err != nil {
			t.Fatalf("output is not JSON: %v\n%s", err, out.String())
		}
	}
	return v, code, errb.String()
}

func TestRulesCompileThreeRules(t *testing.T) {
	rulesFixture(t)
	cases := []struct{ text, method, expr string }{
		{"Don't change example-backend", "exact", `changed("example-backend/**")`},
		{"Never add a dependency without a lockfile change", "exact",
			`(changed("package.json") && !changed("package-lock.json")) || (changed("go.mod") && !changed("go.sum"))`},
		{"New API endpoints need input validation", "judged", ""},
	}
	for _, tc := range cases {
		in, _ := json.Marshal(map[string]any{"text": tc.text})
		v, code, errs := runRulesJSON(t, string(in), "compile", "--json")
		if code != exitOK {
			t.Fatalf("%s: exit %d %s", tc.text, code, errs)
		}
		check, _ := v["check"].(map[string]any)
		if v["method"] != tc.method || (tc.expr != "" && check["expr"] != tc.expr) || v["explanation"] == "" {
			t.Errorf("%s = %v", tc.text, v)
		}
		if strings.Contains(string(in), "kind") {
			t.Fatal("no request names a kind")
		}
	}
}

func writeReviewRule(t *testing.T, root string) string {
	t.Helper()
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("version: 2\nrules:\n  - id: review\n    text: Review changed code before committing\n"), 0600); err != nil {
		t.Fatal(err)
	}
	return file
}

// Every compile runs on the product-wide default model, whichever agent
// launched it.
func TestRulesCompileUsesTheDefaultModel(t *testing.T) {
	for _, provider := range []string{lms.Claude, lms.Codex} {
		t.Run(provider, func(t *testing.T) {
			root, _ := rulesFixture(t)
			if err := lms.SaveInference(lms.InferenceConfig{Default: lms.BuiltinPair(provider)}); err != nil {
				t.Fatal(err)
			}
			t.Setenv("CLAUDECODE", "1")
			t.Setenv("CODEX_THREAD_ID", "current-thread")
			rulesModelID = func(a *app) string { return a.ruleClient.Selection.Identity() }
			file := writeReviewRule(t, root)
			a, _, errs := testApp(nil)
			if code := a.run([]string{"rules", "compile", "--all", "--repo", root}); code != exitOK {
				t.Fatalf("compile: exit %d: %s", code, errs.String())
			}
			lock, err := rulelock.Read(rulelock.PathFor(file))
			want := lms.BuiltinPair(provider).Identity()
			if err != nil || len(lock.Entries) != 1 || lock.Entries[0].Model != want || lock.Entries[0].Check["engine"] != "judge" {
				t.Fatalf("saved lock: %+v, err: %v; want model %s", lock, err, want)
			}
		})
	}
}

func TestRulesCompileAsksForADefaultModel(t *testing.T) {
	real := rulesCompiler
	root, _ := rulesFixture(t)
	rulesCompiler = real
	if err := lms.SaveInference(lms.InferenceConfig{}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("CLAUDECODE", "1")
	writeReviewRule(t, root)
	a, out, errs := testApp(nil)
	code := a.run([]string{"rules", "compile", "--all", "--repo", root})
	if code == exitOK || !strings.Contains(out.String()+errs.String(), "choose a default model") {
		t.Fatalf("compile without a default model: exit %d\nstdout: %s\nstderr: %s", code, out, errs)
	}
}

func TestRulesSetWritesTheRuleAndItsLockTogether(t *testing.T) {
	root, _ := rulesFixture(t)
	v, code, errs := runRulesJSON(t, `{"text": "Don't change example-backend"}`, "set", "--json")
	if code != exitOK {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if v["id"] != "don-t-change-example-backend" || v["method"] != "exact" {
		t.Fatalf("set = %v", v)
	}
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	raw, _ := os.ReadFile(file)
	if !strings.Contains(string(raw), `id: "don-t-change-example-backend"`) || strings.Contains(string(raw), "check") {
		t.Fatalf("rule file:\n%s", raw)
	}
	lock, err := rulelock.Read(rulelock.PathFor(file))
	if err != nil || len(lock.Entries) != 1 || lock.Entries[0].Model != "afm/test" || lock.Entries[0].Check["engine"] != "cel" {
		t.Fatalf("lock = %+v %v", lock, err)
	}
	// The rule is enforced: an edit under example-backend is a violation.
	p, err := localcore.FileSource{RepoRoot: root, AgentID: "a"}.Pack("local/dev/r")
	if err != nil || len(p.Rules) != 1 {
		t.Fatalf("pack = %+v %v", p, err)
	}
	edit := filepath.Join(root, "example-backend", "src", "app.ts")
	f := orgconstraints.Evaluate(orgconstraints.Input{Pack: &orgconstraints.Cached{ETag: `"e"`, Pack: p}, RepoRoot: root, Tool: "Edit",
		Changes: []constraints.FileChange{{Path: edit, CanonicalPath: edit, Op: constraints.OpEdit, Coverage: constraints.CoverageFull}}})
	if !strings.Contains(string(f.Marshal()), `"result":"violation"`) {
		t.Fatalf("facts = %s", f.Marshal())
	}

	// A text edit keeps the id; the lock entry follows the new text.
	v, code, errs = runRulesJSON(t, `{"id": "don-t-change-example-backend", "text": "Never touch example-backend"}`, "set", "--json")
	if code != exitOK || v["id"] != "don-t-change-example-backend" {
		t.Fatalf("edit = %v %d %s", v, code, errs)
	}
	lock, _ = rulelock.Read(rulelock.PathFor(file))
	rules, _ := rulefile.Parse(mustRead(t, file))
	if len(lock.Uncompiled(rules)) != 0 {
		t.Fatal("the edited rule must be compiled again")
	}

	// Remove drops the rule and its lock entry.
	if _, code, errs = runRulesJSON(t, `{"id": "don-t-change-example-backend", "remove": true, "text": ""}`, "set", "--json"); code != exitOK {
		t.Fatalf("remove: %d %s", code, errs)
	}
	lock, _ = rulelock.Read(rulelock.PathFor(file))
	if len(lock.Entries) != 0 {
		t.Fatalf("lock after remove = %+v", lock)
	}
}

func TestRulesSetDryRunWritesNothing(t *testing.T) {
	root, _ := rulesFixture(t)
	v, code, errs := runRulesJSON(t, `{"text": "Don't change example-backend"}`, "set", "--json", "--dry-run")
	if code != exitOK || v["dry_run"] != true || !strings.Contains(v["rule_file"].(string), "example-backend") {
		t.Fatalf("dry run = %v %d %s", v, code, errs)
	}
	if _, err := os.Stat(filepath.Join(root, ".openbox", "constraints.yaml")); !os.IsNotExist(err) {
		t.Fatal("a dry run wrote the rule file")
	}
	if _, err := os.Stat(filepath.Join(root, ".openbox", "constraints.lock.yaml")); !os.IsNotExist(err) {
		t.Fatal("a dry run wrote the lockfile")
	}
}

// Setting a rule in a version-1 file converts the file: every old rule keeps
// its rule_uid and its check, now as CEL in the lock.
func TestRulesSetConvertsAVersion1File(t *testing.T) {
	root, _ := rulesFixture(t)
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	v1 := "version: 1\nrules:\n  - label: no-vendor\n    instruction: Do not change vendor\n    check: {kind: path_scope, deny: [\"vendor/**\"]}\n    on_violation: block\n    on_timeout: block\n    owner: platform\n"
	if err := os.WriteFile(file, []byte(v1), 0o644); err != nil {
		t.Fatal(err)
	}
	before, err := localcore.FileSource{RepoRoot: root, AgentID: "a"}.Pack("local/dev/r")
	if err != nil {
		t.Fatal(err)
	}
	v, code, errs := runRulesJSON(t, `{"text": "Don't change example-backend"}`, "set", "--json")
	if code != exitOK || v["converted"] != true {
		t.Fatalf("set = %v %d %s", v, code, errs)
	}
	after, err := localcore.FileSource{RepoRoot: root, AgentID: "a"}.Pack("local/dev/r")
	if err != nil || len(after.Rules) != 2 {
		t.Fatalf("pack = %+v %v", after, err)
	}
	var migrated orgconstraints.Rule
	for _, r := range after.Rules {
		if r.Label == "no-vendor" {
			migrated = r
		}
	}
	if migrated.RuleUID != before.Rules[0].RuleUID || !strings.Contains(string(migrated.Check), `changed(\"vendor/**\")`) {
		t.Fatalf("migrated = %+v (before %+v)", migrated, before.Rules[0])
	}
	lock, _ := rulelock.Read(rulelock.PathFor(file))
	for _, e := range lock.Entries {
		if e.ID == "no-vendor" && (e.CorrectedBy == nil || *e.CorrectedBy != rulelock.CorrectedByMigration) {
			t.Fatalf("migrated entry = %+v", e)
		}
	}
}

func TestRulesCompileAllFillsUncompiledRules(t *testing.T) {
	root, calls := rulesFixture(t)
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("version: 2\nrules:\n  - id: a\n    text: Don't change example-backend\n  - id: b\n    text: New API endpoints need input validation\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"rules", "compile", "--all"}); code != exitOK {
		t.Fatalf("exit %d: %s", code, errb.String())
	}
	// Every new natural-language rule is classified by the default model.
	if !strings.Contains(out.String(), `"a"`) || !strings.Contains(out.String(), `"b"`) || *calls != 2 {
		t.Fatalf("out = %s (calls %d)", out.String(), *calls)
	}
	lock, _ := rulelock.Read(rulelock.PathFor(file))
	if len(lock.Entries) != 2 {
		t.Fatalf("lock = %+v", lock)
	}
	*calls = 0
	if code := a.run([]string{"rules", "compile", "--all"}); code != exitOK || *calls != 0 {
		t.Fatalf("a second run must compile nothing (calls %d)", *calls)
	}
}

func TestRulesCompileRefusesBadInput(t *testing.T) {
	rulesFixture(t)
	for _, in := range []string{``, `{"text": "x", "kind": "path_scope"}`, `{"text": ""}`} {
		if _, code, _ := runRulesJSON(t, in, "compile", "--json"); code == exitOK {
			t.Errorf("compile accepted %q", in)
		}
	}
}

// Half a brace matches no file the developer means, so neither verb takes it.
func TestRulesRefuseHalfABrace(t *testing.T) {
	root, _ := rulesFixture(t)
	for _, path := range []string{"src/**/*.{ts", "tsx}"} {
		in := `{"text": "Don't change example-backend", "scope": {"paths": ["docs/**", "` + path + `"]}}`
		for _, args := range [][]string{{"set", "--json"}, {"set", "--json", "--dry-run"}, {"compile", "--json"}} {
			if _, code, errs := runRulesJSON(t, in, args...); code == exitOK || !strings.Contains(errs, path) {
				t.Errorf("%v %q = %d %s", args, path, code, errs)
			}
		}
	}
	if _, err := os.Stat(filepath.Join(root, ".openbox", "constraints.yaml")); !os.IsNotExist(err) {
		t.Error("a refused rule was written")
	}
	v, code, errs := runRulesJSON(t, `{"text": "Don't change example-backend", "scope": {"paths": ["src/**/*.{ts,tsx}"]}}`, "set", "--json", "--dry-run")
	if code != exitOK || !strings.Contains(v["rule_file"].(string), "src/**/*.{ts,tsx}") {
		t.Errorf("a whole group = %v %d %s", v, code, errs)
	}
	// A rule that an earlier version split at the comma can still be switched off.
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("version: 2\nrules:\n  - id: a\n    text: Don't change example-backend\n    scope:\n      paths: [\"src/*.{ts\", \"tsx}\"]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for paths, want := range map[string]int{`"src/*.{ts", "tsx}"`: exitOK, `"src/*.{js", "tsx}"`: exitError} {
		if _, code, errs := runRulesJSON(t, `{"id": "a", "text": "Don't change example-backend", "status": "disabled", "scope": {"paths": [`+paths+`]}}`, "set", "--json", "--dry-run"); code != want {
			t.Errorf("switching off a rule on %s = %d %s", paths, code, errs)
		}
	}
	if got := constraints.ExpandBraces("*.{ts, tsx}"); !slices.Equal(got, []string{"*.ts", "*.tsx"}) {
		t.Errorf("a space in a group = %q", got)
	}
}

func mustRead(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The desktop app reads each rule verb's --json output as one line carrying
// schema_version, and names the checkout with --repo because it has no
// working directory of its own.
func TestRulesSetAndCompileJSONIsOneVersionedLine(t *testing.T) {
	root, _ := rulesFixture(t)
	t.Chdir(t.TempDir())
	for _, args := range [][]string{
		{"compile", "--json", "--repo", root},
		{"set", "--json", "--dry-run", "--repo", root},
	} {
		a, out, errb := testApp(nil)
		a.stdin = strings.NewReader(`{"text": "Don't change example-backend"}`)
		if code := a.run(append([]string{"rules"}, args...)); code != exitOK {
			t.Fatalf("%v: exit %d: %s", args, code, errb.String())
		}
		requireMachineLines(t, out.String())
		if n := strings.Count(out.String(), "\n"); n != 1 {
			t.Fatalf("%v: %d lines, want 1:\n%s", args, n, out.String())
		}
	}
	v, code, errs := runRulesJSON(t, `{"text": "Don't change example-backend"}`, "set", "--json", "--repo", root)
	if code != exitOK || v["file"] != filepath.Join(root, ".openbox", "constraints.yaml") {
		t.Fatalf("set --repo = %v %d %s", v, code, errs)
	}
}

func TestRulesSetRefusesARelativeRepo(t *testing.T) {
	rulesFixture(t)
	if _, code, _ := runRulesJSON(t, `{"text": "x"}`, "set", "--json", "--repo", "relative"); code == exitOK {
		t.Fatal("a relative --repo was accepted")
	}
}

// `rules show --local --json` tells the app how each rule is checked: exact,
// judged, or not checked yet, with the explanation from the lockfile.
func TestRulesShowLocalReportsHowEachRuleIsChecked(t *testing.T) {
	root, _ := rulesFixture(t)
	for _, text := range []string{"Don't change example-backend", "New API endpoints need input validation"} {
		if _, code, errs := runRulesJSON(t, `{"text": "`+text+`"}`, "set", "--json"); code != exitOK {
			t.Fatalf("set %q: exit %d: %s", text, code, errs)
		}
	}
	rulesCompiler = func(*app, string) celcheck.Proposer {
		return func(context.Context, string, []string, []celcheck.Feedback) (celcheck.Proposal, error) {
			return celcheck.Proposal{}, errors.New("the on-device model is not available")
		}
	}
	if _, code, errs := runRulesJSON(t, `{"text": "Keep handlers small"}`, "set", "--json"); code != exitOK {
		t.Fatalf("set while the model is off: exit %d: %s", code, errs)
	}
	t.Chdir(t.TempDir())
	v, code, errs := runRulesJSON(t, "", "show", "--local", "--repo", root, "--json")
	if code != exitOK {
		t.Fatalf("show: exit %d: %s", code, errs)
	}
	got := map[string]map[string]any{}
	for _, r := range v["rules"].([]any) {
		m := r.(map[string]any)
		got[m["label"].(string)] = m
	}
	for id, want := range map[string]string{"don-t-change-example-backend": "exact",
		"new-api-endpoints-need-input-validation": "judged", "keep-handlers-small": "uncompiled"} {
		r, ok := got[id]
		if !ok {
			t.Fatalf("rule %s missing from %v", id, v["rules"])
		}
		if r["method"] != want {
			t.Errorf("%s: method = %v, want %s", id, r["method"], want)
		}
		if want != "uncompiled" && r["explanation"] == "" {
			t.Errorf("%s: no explanation", id)
		}
		if _, ok := r["corrected_by"]; !ok {
			t.Errorf("%s: no corrected_by field", id)
		}
	}
}

func TestRulesSetScopesAFolderRuleToItsFolder(t *testing.T) {
	root, _ := rulesFixture(t)
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	if _, code, errs := runRulesJSON(t, `{"text": "Use design tokens for every colour in example-fe"}`, "set", "--json", "--dry-run"); code != exitOK {
		t.Fatalf("dry run: %d %s", code, errs)
	}
	v, code, errs := runRulesJSON(t, `{"text": "Use design tokens for every colour in example-fe"}`, "set", "--json")
	if code != exitOK || v["method"] != "judged" {
		t.Fatalf("set = %v %d %s", v, code, errs)
	}
	if raw := string(mustRead(t, file)); !strings.Contains(raw, `scope: { paths: ["example-fe/**"] }`) {
		t.Fatalf("the folder the rule names is its scope:\n%s", raw)
	}
	// An explicit scope wins over the text.
	if _, code, errs := runRulesJSON(t, `{"text": "Use design tokens for every colour in example-fe", "scope": {"paths": ["web/**"]}}`, "set", "--json"); code != exitOK {
		t.Fatalf("explicit scope: %d %s", code, errs)
	}
	if raw := string(mustRead(t, file)); !strings.Contains(raw, `scope: { paths: ["web/**"] }`) {
		t.Fatalf("explicit scope:\n%s", raw)
	}
}

func TestRulesCompileAPlainPathRuleWithExamples(t *testing.T) {
	_, calls := rulesFixture(t)
	for _, text := range []string{"Do not change files under example-backend", "Never edit anything in the example-backend folder"} {
		in, _ := json.Marshal(map[string]any{"text": text})
		v, code, errs := runRulesJSON(t, string(in), "compile", "--json")
		if code != exitOK {
			t.Fatalf("%s: exit %d %s", text, code, errs)
		}
		check, _ := v["check"].(map[string]any)
		examples, _ := v["examples"].([]any)
		if v["method"] != "exact" || check["expr"] != `changed("example-backend/**")` || len(examples) < 2 {
			t.Fatalf("%s = %v", text, v)
		}
	}
	if *calls != 2 {
		t.Fatalf("expected one model call per rule, got %d", *calls)
	}
}
