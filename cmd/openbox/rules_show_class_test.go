package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
)

// showLocalRules runs `rules show --local --json` and decodes it as the
// desktop's LocalRulesDoc is read.
func showLocalRules(t *testing.T) (localRulesView, []byte) {
	t.Helper()
	a, out, errb := testApp(nil)
	if code := a.run([]string{"rules", "show", "--local", "--json"}); code != exitOK {
		t.Fatalf("show: exit %d %s", code, errb.String())
	}
	var v localRulesView
	if err := json.Unmarshal(out.Bytes(), &v); err != nil {
		t.Fatalf("output is not a rules document: %v\n%s", err, out.String())
	}
	return v, out.Bytes()
}

func classesByID(v localRulesView) map[string]string {
	out := map[string]string{}
	for _, r := range v.Rules {
		out[r.Label] = r.Class
	}
	return out
}

// `rules show --local` reports each rule's class read-only, as Catalyst
// applies it: the stored class of a compiled rule, "not classified yet" for a
// rule with no class or no check, and unclear for a stored workflow class on
// a rule that forbids something. Listing never writes the store.
func TestRulesShowReportsEachRuleClass(t *testing.T) {
	root, file, _ := classFixture(t)
	const forbids = "  - id: no-plan-skip\n    text: Never skip the definition of done\n"
	const later = "  - id: later\n    text: Keep handlers small\n"
	if err := os.WriteFile(file, []byte(classRules+forbids), 0o644); err != nil {
		t.Fatal(err)
	}
	compileAll(t)
	// A prohibition stored as workflow (by an older prompt, say) is still
	// checked on every action, so it is not listed as a reminder.
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	source, err := localcore.PreviewRepoRulePath(root)
	if err != nil {
		t.Fatal(err)
	}
	key := ruleclass.Key{Source: filepath.Clean(source), Rule: ruleclass.RuleID(rulefile.ScopeRepo, "no-plan-skip"),
		Text: "Never skip the definition of done", Version: lms.RuleCompilePromptVersion}
	if err := ruleclass.Put(context.Background(), home, key, ruleclass.Entry{Class: ruleclass.Workflow}); err != nil {
		t.Fatal(err)
	}
	// A rule added after the compile has no check and no class.
	raw := mustRead(t, file)
	if err := os.WriteFile(file, append(raw, later...), 0o644); err != nil {
		t.Fatal(err)
	}
	store := mustRead(t, ruleclass.Path(home))

	v, out := showLocalRules(t)
	got := classesByID(v)
	want := map[string]string{"pr": "action", "plan": "workflow", "no-plan-skip": "unclear", "later": "not classified yet"}
	for id, class := range want {
		if got[id] != class {
			t.Fatalf("class of %s = %q, want %q (all: %v)", id, got[id], class, got)
		}
	}
	if !bytes.Contains(out, []byte(`"class":"workflow"`)) {
		t.Fatalf("the JSON does not carry the class field:\n%s", out)
	}
	if after := mustRead(t, ruleclass.Path(home)); !bytes.Equal(after, store) {
		t.Fatal("listing rules wrote the class store")
	}

	// The class round-trips: decoded and encoded again, each rule keeps it.
	again, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var back localRulesView
	if err := json.Unmarshal(again, &back); err != nil {
		t.Fatal(err)
	}
	if rt := classesByID(back); len(rt) != len(got) || rt["plan"] != "workflow" || rt["later"] != "not classified yet" {
		t.Fatalf("round trip = %v, want %v", rt, got)
	}

	// An edited rule is a new text: its stored class no longer applies.
	edited := bytes.Replace(mustRead(t, file), []byte("Plan each change with a definition of done"), []byte("Plan each change with a written definition of done"), 1)
	if err := os.WriteFile(file, edited, 0o644); err != nil {
		t.Fatal(err)
	}
	v, _ = showLocalRules(t)
	if c := classesByID(v)["plan"]; c != "not classified yet" {
		t.Fatalf("an edited rule kept its old class %q", c)
	}
}

// Without a class store every rule is listed as not classified yet, never as
// a workflow reminder.
func TestRulesShowWithoutAClassStore(t *testing.T) {
	_, _, _ = classFixture(t)
	compileAll(t)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(ruleclass.Path(home)); err != nil {
		t.Fatal(err)
	}
	v, _ := showLocalRules(t)
	for id, class := range classesByID(v) {
		if class != "not classified yet" {
			t.Fatalf("class of %s = %q without a store", id, class)
		}
	}
}

func TestRulesShowProhibitionChoiceAndReconfirmation(t *testing.T) {
	_, file, _ := classFixture(t)
	if err := os.WriteFile(file, append(mustRead(t, file), []byte("  - id: generated\n    text: Never edit generated files\n")...), 0644); err != nil {
		t.Fatal(err)
	}
	compileAll(t)
	useProtectionGenerations(t)
	fakeConfirm(t, nil)
	a, _, errb := testApp(nil)
	if code := a.run([]string{"rules", "mode", "generated", "reminder", "--when", "every-prompt"}); code != 0 {
		t.Fatal(errb)
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"rules", "show", "--local"}); code != 0 || !strings.Contains(out.String(), "This rule forbids something; as a Reminder it is reminded, not checked.") {
		t.Fatalf("%s %s", out, errb)
	}
	raw := mustRead(t, file)
	if err := os.WriteFile(file, bytes.Replace(raw, []byte("generated files"), []byte("generated source files"), 1), 0644); err != nil {
		t.Fatal(err)
	}
	compileAll(t)
	_, raw = showLocalRules(t)
	var doc struct{ Rules []map[string]any }
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatal(err)
	}
	for _, r := range doc.Rules {
		if r["label"] == "generated" {
			if r["reconfirm"] != true || r["states_prohibition"] != true || r["mode"] != "enforcement" || r["text_hash"] != ruleclass.TextHash("Never edit generated source files") {
				t.Fatalf("%v", r)
			}
			return
		}
	}
	t.Fatal("missing generated")
}
