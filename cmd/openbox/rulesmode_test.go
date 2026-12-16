package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulechoice"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/ruleclass"
)

func TestRulesMode(t *testing.T) {
	root, _, _ := classFixture(t)
	compileAll(t)
	useProtectionGenerations(t)
	asked := fakeConfirm(t, nil)
	run := func(code int, env map[string]string, args ...string) {
		t.Helper()
		a, out, errs := testApp(env)
		if got := a.run(append([]string{"rules", "mode"}, args...)); got != code {
			t.Fatalf("%v exit %d, want %d: %s %s", args, got, code, out, errs)
		}
	}
	check := func(from, mode, scope, moment string, commands ...string) {
		t.Helper()
		v, _ := showLocalRules(t)
		for _, r := range v.Rules {
			if r.Label != "plan" {
				continue
			}
			if r.LocalModeView == nil || r.ChosenBy != from || r.Mode != mode || r.Moment != moment || r.Scope != scope || !slices.Equal(r.Commands, commands) {
				t.Fatalf("setting = %+v", r.LocalModeView)
			}
			return
		}
		t.Fatal("missing rule")
	}
	run(0, nil, "--json", "--when", "first-change", "--repo", root, "plan", "reminder")
	check("developer", "reminder", "", "first_change")
	run(0, nil, "plan", "enforcement", "--changes-only", "--command", "git push", "--command", "git add")
	check("developer", "enforcement", "changes", "", "git push", "git add")
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	choicePath := filepath.Join(home, rulechoice.FileName)
	before := string(mustRead(t, choicePath))
	t.Run("cancel weaker reset", func(t *testing.T) {
		cancel := fakeConfirm(t, errNotConfirmed)
		run(1, nil, "--json", "--suggested", "--repo", root, "plan")
		if len(*cancel) != 1 || !strings.Contains((*cancel)[0], "every_prompt") {
			t.Fatalf("reason %v", *cancel)
		}
	})
	run(2, nil, "plan", "reminder", "--changes-only")
	run(1, map[string]string{"CLAUDECODE": "1"}, "plan", "--suggested")
	run(1, nil, "plan", "--expected-text-hash", ruleclass.TextHash("old text"), "--suggested")
	if string(mustRead(t, choicePath)) != before {
		t.Fatal("refusal changed choice")
	}
	run(0, nil, "plan", "--suggested")
	check("suggested", "reminder", "", "every_prompt")
	if len(*asked) != 3 {
		t.Fatalf("confirmations %v", *asked)
	}
}

func TestRulesModePersonalChoice(t *testing.T) {
	root, _, _ := classFixture(t)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	rulesLocalWrite(t, filepath.Join(home, localcore.UserRuleFile), strings.ReplaceAll(classRules, "id: plan", "id: personal-plan"))
	compileAll(t)
	useProtectionGenerations(t)
	fakeConfirm(t, nil)
	a, _, errb := testApp(nil)
	if code := a.run([]string{"rules", "mode", "--json", "--repo", root, "--personal", "--when", "first-change", "personal-plan", "reminder"}); code != 0 {
		t.Fatal(errb)
	}
	v, _ := showLocalRules(t)
	for _, r := range v.Rules {
		if r.Label == "personal-plan" && r.Authority == "personal" && r.Moment == "first_change" && r.ChosenBy == "developer" {
			return
		}
	}
	t.Fatal("missing resolved personal choice")
}
