package main

import (
	"slices"
	"strings"
	"testing"
)

// isolateRegistries gives a test empty verb and init-hook registries and puts
// the process's own back afterwards, so a registration here never leaks into
// another test.
func isolateRegistries(t *testing.T) {
	t.Helper()
	registry.mu.Lock()
	savedVerbs, savedHooks := registry.verbs, registry.initHooks
	registry.verbs, registry.initHooks = map[string]verbHandler{}, nil
	registry.mu.Unlock()
	t.Cleanup(func() {
		registry.mu.Lock()
		registry.verbs, registry.initHooks = savedVerbs, savedHooks
		registry.mu.Unlock()
	})
}

// TestVerbRegistry_UnregisteredPrintsUsageExit2: every routed verb that no
// file has registered prints the usage block and exits 2, the same answer as
// a mistyped flag.
func TestVerbRegistry_UnregisteredPrintsUsageExit2(t *testing.T) {
	isolateRegistries(t)
	want := []string{"safety", "safetycheck", "atr", "scanner", "scan", "today", "review"}
	if !slices.Equal(routedVerbs, want) {
		t.Fatalf("routedVerbs = %v, want %v", routedVerbs, want)
	}
	for _, verb := range want {
		a, out, errb := testApp(nil)
		if code := a.dispatch([]string{verb, "show"}); code != exitUsage {
			t.Errorf("%s: exit %d, want %d", verb, code, exitUsage)
		}
		if !strings.Contains(errb.String(), "Usage:") {
			t.Errorf("%s: stderr has no usage block:\n%s", verb, errb.String())
		}
		if !strings.Contains(errb.String(), "openbox "+verb) {
			t.Errorf("%s: the usage block does not name the verb", verb)
		}
		if out.Len() != 0 {
			t.Errorf("%s: wrote to stdout: %q", verb, out.String())
		}
	}
}

// TestVerbRegistry_DuplicatePanics: two files registering one verb is a build
// defect, surfaced at start-up rather than resolved by load order; so is a
// verb dispatch does not route, or a nil handler.
func TestVerbRegistry_DuplicatePanics(t *testing.T) {
	isolateRegistries(t)
	RegisterVerb("atr", func([]string) int { return 0 })
	for name, register := range map[string]func(){
		"duplicate":  func() { RegisterVerb("atr", func([]string) int { return 0 }) },
		"not routed": func() { RegisterVerb("frobnicate", func([]string) int { return 0 }) },
		"nil run":    func() { RegisterVerb("scan", nil) },
		"nil hook":   func() { RegisterInitHook(nil) },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: want a panic", name)
				}
			}()
			register()
		}()
	}
}

// TestVerbRegistry_RegisteredRuns: a registered verb receives the arguments
// after its name and its exit code is the command's.
func TestVerbRegistry_RegisteredRuns(t *testing.T) {
	isolateRegistries(t)
	var got []string
	RegisterVerb("today", func(args []string) int {
		got = args
		return 7
	})
	a, _, errb := testApp(nil)
	if code := a.dispatch([]string{"today", "--json", "x"}); code != 7 {
		t.Errorf("exit %d, want 7", code)
	}
	if !slices.Equal(got, []string{"--json", "x"}) {
		t.Errorf("args = %v, want [--json x]", got)
	}
	if errb.Len() != 0 {
		t.Errorf("a registered verb printed usage: %s", errb.String())
	}
	if run, ok := lookupVerb("review"); ok || run != nil {
		t.Error("lookupVerb found a verb nobody registered")
	}
}

// TestInitHooks_RunInOrder: init hooks run once each, in registration order,
// against the app `openbox init` is running.
func TestInitHooks_RunInOrder(t *testing.T) {
	isolateRegistries(t)
	var order []string
	a, _, _ := testApp(nil)
	for _, name := range []string{"scanner", "settings", "inventory"} {
		RegisterInitHook(func(got *app) {
			if got != a {
				t.Errorf("%s: hook received a different app", name)
			}
			order = append(order, name)
		})
	}
	runInitHooks(a)
	if want := []string{"scanner", "settings", "inventory"}; !slices.Equal(order, want) {
		t.Errorf("order = %v, want %v", order, want)
	}
}
