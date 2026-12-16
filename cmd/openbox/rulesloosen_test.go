package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
)

// Adding or tightening a rule asks nothing; anything that takes protection
// away is refused in an agent's shell and confirmed out of band elsewhere.
func TestRulesSetLooseningNeedsTheDeveloper(t *testing.T) {
	root, _ := rulesFixture(t)
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	reasons := fakeConfirm(t, nil)

	// An agent may add a rule and tighten one.
	t.Setenv("CLAUDECODE", "1")
	if _, code, errs := runRulesJSON(t, `{"text": "Don't change example-backend"}`, "set", "--json"); code != exitOK {
		t.Fatalf("add: exit %d %s", code, errs)
	}
	const id = "don-t-change-example-backend"
	if _, code, errs := runRulesJSON(t, `{"id": "`+id+`", "text": "Don't change example-backend", "on_violation": "block"}`, "set", "--json"); code != exitOK {
		t.Fatalf("tighten: exit %d %s", code, errs)
	}
	if len(*reasons) != 0 {
		t.Fatalf("adding or tightening asked: %q", *reasons)
	}
	// The new blocking rule starts in probation, and only the developer
	// arms it.
	if _, code, errs := runRulesJSON(t, "", "arm", id); code == exitOK || !strings.Contains(errs, "governed agent session") {
		t.Fatalf("arm in an agent session: exit %d %s", code, errs)
	}
	t.Setenv("CLAUDECODE", "")
	if _, code, errs := runRulesJSON(t, "", "arm", id, "--json"); code != exitOK {
		t.Fatalf("arm: exit %d %s", code, errs)
	}
	t.Setenv("CLAUDECODE", "1")

	loosen := map[string]string{
		"remove":       `{"id": "` + id + `", "remove": true}`,
		"rewrite":      `{"id": "` + id + `", "text": "Mind example-backend"}`,
		"on_violation": `{"id": "` + id + `", "text": "Don't change example-backend", "on_violation": "acknowledge"}`,
		"status":       `{"id": "` + id + `", "text": "Don't change example-backend", "on_violation": "block", "status": "advisory"}`,
		"scope":        `{"id": "` + id + `", "text": "Don't change example-backend", "on_violation": "block", "scope": {"paths": ["docs/**"]}}`,
		"compiled":     `{"text": "x", "compiled": {"method": "exact", "check": {"engine": "cel", "input_version": 1, "expr": "false"}}}`,
	}
	before, _ := os.ReadFile(file)
	for name, in := range loosen {
		v, code, errs := runRulesJSON(t, in, "set", "--json")
		if code == exitOK || !strings.Contains(errs, "governed agent session") {
			t.Fatalf("%s in an agent session: exit %d %v %s", name, code, v, errs)
		}
	}
	if after, _ := os.ReadFile(file); string(after) != string(before) || len(*reasons) != 0 {
		t.Fatalf("a refused change wrote the rule file or asked:\n%s\n%q", after, *reasons)
	}

	// From the developer's terminal each one asks, and a decline writes nothing.
	t.Setenv("CLAUDECODE", "")
	declined := fakeConfirm(t, errNotConfirmed)
	for name, in := range loosen {
		if _, code, _ := runRulesJSON(t, in, "set", "--json"); code == exitOK {
			t.Fatalf("%s went through a declined prompt", name)
		}
	}
	if after, _ := os.ReadFile(file); string(after) != string(before) || len(*declined) != len(loosen) {
		t.Fatalf("declined: %d prompts for %d changes, file:\n%s", len(*declined), len(loosen), after)
	}
	for _, r := range *declined {
		if !strings.HasPrefix(r, "loosen your OpenBox rules (") {
			t.Fatalf("reason = %q", r)
		}
	}

	// A dry run writes nothing and so asks nothing.
	if _, code, errs := runRulesJSON(t, loosen["remove"], "set", "--json", "--dry-run"); code != exitOK || len(*declined) != len(loosen) {
		t.Fatalf("dry run: exit %d %s, prompts %d", code, errs, len(*declined))
	}

	confirmed := fakeConfirm(t, nil)
	if _, code, errs := runRulesJSON(t, loosen["remove"], "set", "--json"); code != exitOK || len(*confirmed) != 1 {
		t.Fatalf("confirmed removal: exit %d %s, prompts %q", code, errs, *confirmed)
	}
	if after, _ := os.ReadFile(file); strings.Contains(string(after), id) {
		t.Fatalf("confirmed removal left the rule:\n%s", after)
	}
}

// The personal rule file is held to the same: an agent removing a personal
// rule through the CLI is refused.
func TestRulesSetPersonalRemovalIsRefusedInAnAgentSession(t *testing.T) {
	rulesFixture(t)
	fakeConfirm(t, errors.New("must not ask"))
	if _, code, errs := runRulesJSON(t, `{"text": "Never push to main"}`, "set", "--json", "--personal"); code != exitOK {
		t.Fatalf("add: exit %d %s", code, errs)
	}
	t.Setenv("CLAUDECODE", "1")
	if _, code, errs := runRulesJSON(t, `{"id": "never-push-to-main", "remove": true}`, "set", "--json", "--personal"); code == exitOK ||
		!strings.Contains(errs, "governed agent session") {
		t.Fatalf("personal removal: exit %d %s", code, errs)
	}
}

// The personal rule file lives with OpenBox's other state and is private to
// the developer; a repository's rule file stays shareable.
func TestRuleFileModes(t *testing.T) {
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	if d, m := ruleFileModes(filepath.Join(home, "rules.yaml")); d != 0o700 || m != 0o600 {
		t.Errorf("personal rule file modes = %o/%o, want 700/600", d, m)
	}
	repo := filepath.Join(t.TempDir(), "repo", ".openbox", "constraints.yaml")
	if d, m := ruleFileModes(repo); d != 0o755 || m != 0o644 {
		t.Errorf("repository rule file modes = %o/%o, want 755/644", d, m)
	}
	if d, m := ruleFileModes(home + "-other/rules.yaml"); m != 0o644 || d != 0o755 {
		t.Errorf("a sibling of the OpenBox home was treated as inside it: %o/%o", d, m)
	}
}

func TestNarrowsScope(t *testing.T) {
	for _, c := range []struct {
		old, next []string
		want      bool
	}{
		{nil, nil, false},
		{nil, []string{"**"}, false},
		{nil, []string{"src/**"}, true},
		{[]string{"src/**"}, nil, false},
		{[]string{"src/**"}, []string{"src/**", "lib/**"}, false},
		{[]string{"src/**", "lib/**"}, []string{"src/**"}, true},
	} {
		if got := narrowsScope(c.old, c.next); got != c.want {
			t.Errorf("narrowsScope(%q, %q) = %v", c.old, c.next, got)
		}
	}
}

// The desktop app deletes a personal rule with `rules set --personal --repo`:
// from the developer's terminal it asks once, then the rule is gone.
func TestRulesSetPersonalRemovalConfirmedOutOfBand(t *testing.T) {
	root, _ := rulesFixture(t)
	fakeConfirm(t, errors.New("must not ask"))
	if _, code, errs := runRulesJSON(t, `{"text": "Never push to main"}`, "set", "--json", "--personal", "--repo", root); code != exitOK {
		t.Fatalf("add: exit %d %s", code, errs)
	}
	confirmed := fakeConfirm(t, nil)
	v, code, errs := runRulesJSON(t, `{"id": "never-push-to-main", "remove": true}`, "set", "--json", "--personal", "--repo", root)
	if code != exitOK || len(*confirmed) != 1 || v["removed"] != true {
		t.Fatalf("personal removal: exit %d %v %s, prompts %q", code, v, errs, *confirmed)
	}
	file, _ := v["file"].(string)
	if after, err := os.ReadFile(file); err != nil || strings.Contains(string(after), "never-push-to-main") {
		t.Fatalf("personal rule file after removal (%v):\n%s", err, after)
	}
}

// Warn is the weakest on_violation: adding a warn rule (the desktop app's
// default) and moving one to acknowledge ask nothing, while moving a rule
// toward warn loosens it and needs the developer.
func TestRulesSetWarnIsTheWeakestAction(t *testing.T) {
	root, _ := rulesFixture(t)
	file := filepath.Join(root, ".openbox", "constraints.yaml")
	reasons := fakeConfirm(t, nil)
	t.Setenv("CLAUDECODE", "1")
	const id = "leave-the-secrets-folder-alone"
	for _, step := range []struct{ name, in string }{
		{"add warn", `{"text": "Leave the secrets folder alone", "on_violation": "warn"}`},
		{"tighten to ask", `{"id": "` + id + `", "text": "Leave the secrets folder alone", "on_violation": "acknowledge"}`},
	} {
		if _, code, errs := runRulesJSON(t, step.in, "set", "--json"); code != exitOK {
			t.Fatalf("%s: exit %d %s", step.name, code, errs)
		}
	}
	if len(*reasons) != 0 {
		t.Fatalf("adding a warn rule or tightening it asked: %q", *reasons)
	}
	before, _ := os.ReadFile(file)
	if !strings.Contains(string(before), `on_violation: "acknowledge"`) {
		t.Fatalf("rule file after tightening:\n%s", before)
	}
	in := `{"id": "` + id + `", "text": "Leave the secrets folder alone", "on_violation": "warn"}`
	if _, code, errs := runRulesJSON(t, in, "set", "--json"); code == exitOK || !strings.Contains(errs, "governed agent session") {
		t.Fatalf("moving to warn in an agent session: exit %d %s", code, errs)
	}
	if after, _ := os.ReadFile(file); string(after) != string(before) {
		t.Fatalf("a refused loosening wrote the rule file:\n%s", after)
	}
	t.Setenv("CLAUDECODE", "")
	confirmed := fakeConfirm(t, nil)
	if _, code, errs := runRulesJSON(t, in, "set", "--json"); code != exitOK || len(*confirmed) != 1 ||
		!strings.Contains((*confirmed)[0], "rule "+id+" on violation warn") {
		t.Fatalf("confirmed loosening to warn: exit %d %s, prompts %q", code, errs, *confirmed)
	}
	if after, _ := os.ReadFile(file); !strings.Contains(string(after), `on_violation: "warn"`) {
		t.Fatalf("the confirmed change was not written:\n%s", after)
	}
}
