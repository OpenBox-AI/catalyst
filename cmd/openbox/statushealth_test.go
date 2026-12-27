package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
)

// healthyStandalone is a standalone Claude Code install whose package index
// is present, scanner answers and local model is available: a clean Health.
func healthyStandalone(t *testing.T) string {
	t.Helper()
	// No openbox (or any tool) of the developer's own on PATH.
	t.Setenv("PATH", t.TempDir())
	_, _ = runStandaloneInit(t, "claude-code")
	missing := filepath.Join(t.TempDir(), "absent")
	t.Setenv("CODEX_HOME", missing)
	t.Setenv("CODEX_BIN", missing)
	t.Setenv("MUSE_BIN", missing)
	return healthyStatusProtections(t)
}

// healthyStatusProtections makes provider-independent protection checks clean
// after a test has initialized the provider it needs.
func healthyStatusProtections(t *testing.T) string {
	t.Helper()
	statusSeams(t)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	return home
}

func statusDoc(t *testing.T) map[string]any {
	t.Helper()
	a, out, errb := testApp(nil)
	if code := a.run([]string{"status", "--json"}); code != exitOK {
		t.Fatalf("status exit = %d; stderr=%s", code, errb)
	}
	return requireMachineLines(t, out.String())[0]
}

func statusSummaryDoc(t *testing.T) map[string]any {
	t.Helper()
	a, out, errb := testApp(nil)
	if code := a.run([]string{"status", "--summary", "--json"}); code != exitOK {
		t.Fatalf("status summary exit = %d; stderr=%s", code, errb)
	}
	return requireMachineLines(t, out.String())[0]
}

func problemsOf(doc map[string]any) []string {
	var out []string
	for _, p := range doc["problems"].([]any) {
		out = append(out, p.(string))
	}
	return out
}

func codexStatusTool(t *testing.T, doc map[string]any) map[string]any {
	t.Helper()
	for _, raw := range doc["tools"].([]any) {
		if tool := raw.(map[string]any); tool["provider"] == "codex" {
			return tool
		}
	}
	t.Fatalf("no codex in %v", doc["tools"])
	return nil
}

func TestStatusIsOKOnlyWhenEveryProtectionWorks(t *testing.T) {
	healthyStandalone(t)
	if doc := statusDoc(t); doc["health"] != "ok" || len(problemsOf(doc)) != 0 {
		t.Logf("status = %v", doc)
		t.Fatalf("health = %v, problems = %v; want ok with none", doc["health"], doc["problems"])
	}
}

func TestStatusSummarySkipsWholeSetQuestions(t *testing.T) {
	healthyStandalone(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeCloud)
	openDemoAsk(t, "summary-question")
	if questions := statusDoc(t)["questions"].([]any); len(questions) != 1 {
		t.Fatalf("default questions = %v", questions)
	}
	if questions := statusSummaryDoc(t)["questions"].([]any); len(questions) != 0 {
		t.Fatalf("summary constructed questions = %v", questions)
	}
}

func TestStatusKeepsSelectedProviderBrokenAfterHookRemoval(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, _ = runStandaloneInit(t, "codex")
	healthyStatusProtections(t)
	if err := os.WriteFile(devconfig.ManagedHooksFileHere("codex").Path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	doc := statusDoc(t)
	tool := codexStatusTool(t, doc)
	if tool["selected"] != true || tool["governed"] != false || doc["health"] != "error" {
		t.Fatalf("codex after hook removal = %v, health=%v", tool, doc["health"])
	}
	reasons := doc["health_reasons"].([]any)
	if !slices.ContainsFunc(reasons, func(raw any) bool {
		return raw.(map[string]any)["code"] == "provider.codex.hooks_missing"
	}) {
		t.Fatalf("health reasons = %v", reasons)
	}
}

func TestStatusDetectedButUnselectedMuseIsNeutral(t *testing.T) {
	healthyStandalone(t)
	dir := os.Getenv("PATH")
	if err := os.WriteFile(filepath.Join(dir, "muse"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	doc := statusDoc(t)
	for _, raw := range doc["tools"].([]any) {
		tool := raw.(map[string]any)
		if tool["provider"] == "muse" {
			if tool["installed"] != true || tool["selected"] != false {
				t.Fatalf("muse = %v", tool)
			}
			if doc["health"] != "ok" {
				t.Fatalf("unselected Muse degraded health: %v", doc)
			}
			return
		}
	}
	t.Fatal("Muse tool missing")
}

func TestStatusReportsCorruptSelectedProviderConfiguration(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	_, _ = runStandaloneInit(t, "codex")
	healthyStatusProtections(t)
	path, err := devconfig.DevConfigPathFor("codex")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	doc := statusDoc(t)
	if codexStatusTool(t, doc)["selected"] != true || doc["health"] != "error" {
		t.Fatalf("corrupt selected config = %v", doc)
	}
	if !slices.ContainsFunc(doc["health_reasons"].([]any), func(raw any) bool {
		return raw.(map[string]any)["code"] == "provider.codex.config_invalid" && raw.(map[string]any)["severity"] == "danger"
	}) {
		t.Fatalf("health reasons = %v", doc["health_reasons"])
	}
}

// The health pill and the setup summary read status.health: a model that is
// not available is a degraded protection, named in problems.
func TestStatusWarnsWhenTheLocalModelIsUnavailable(t *testing.T) {
	healthyStandalone(t)
	providerFixture(t, modelState(lms.Claude, lms.CodeModelNotReady, "run claude auth login"))
	doc := statusDoc(t)
	if doc["health"] != "warn" {
		t.Fatalf("health = %v, want warn", doc["health"])
	}
	if p := problemsOf(doc); len(p) != 1 || p[0] != "claude-code claude-sonnet-5-5 (low): not ready (run claude auth login)" {
		t.Fatalf("problems = %v", p)
	}
}

func TestStatusSaysWhyASignInCheckGaveNoAnswer(t *testing.T) {
	healthyStandalone(t)
	reason := "could not check whether codex is signed in: the check did not answer in time"
	providerFixture(t, modelState(lms.Codex, lms.CodeModelNotReady, reason))
	if p := problemsOf(statusDoc(t)); len(p) != 1 || p[0] != "codex gpt-6-luna (low): "+reason {
		t.Fatalf("problems = %v", p)
	}
}

func TestStatusReportsAScannerThatIsNotRunning(t *testing.T) {
	healthyStandalone(t)
	doctorScannerStatus = func(context.Context, string) (scanner.Status, error) {
		return scanner.Status{}, scanner.ErrUnreachable
	}
	doc := statusDoc(t)
	if doc["health"] != "error" {
		t.Fatalf("health = %v, want error with the scanner down", doc["health"])
	}
	if p := problemsOf(doc); !slices.ContainsFunc(p, func(s string) bool { return strings.Contains(s, "safety checks aren’t running") }) {
		t.Fatalf("problems = %v", p)
	}
}

// Each unavailable state carries the fix for its own cause: Apple
// Intelligence only when it is the cause, a background item that could not
// be registered with a re-setup the app can run.
func TestDoctorNamesTheLocalModelsActualCause(t *testing.T) {
	healthyStandalone(t)
	providerFixture(t, modelState(lms.Codex, lms.CodeModelNotReady, "run codex login"))
	f := findingByID(doctorJSON(t), "inference.codex.unavailable")
	if f == nil || f["fix"].(map[string]any)["needs_user"] != "run codex login" {
		t.Fatalf("finding = %#v", f)
	}
}

// A tool that is not set up is information, not a passing check.
func TestDoctorReportsAToolNotSetUpAsInformation(t *testing.T) {
	healthyStandalone(t)
	f := findingByID(doctorJSON(t), "report.muse")
	if f == nil || f["severity"] != "info" {
		t.Fatalf("report.muse = %v, want severity info", f)
	}
}

// The Claude Code installer's own copy of this build in its plugin bundle is
// not another openbox; a copy from a different build is.
func TestThePluginCopyOfThisBuildIsNotAnotherOpenbox(t *testing.T) {
	healthyStandalone(t)
	home := os.Getenv("HOME")
	stable := stableCLIPath(home)
	plugin := claudePluginEngine(home)
	for _, p := range []string{stable, plugin} {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("build-1"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if !ownHookEngine(plugin, home) || !ownHookEngine(stable, home) {
		t.Fatal("an identical plugin copy or the stable copy was not recognised as OpenBox's own")
	}
	if err := os.WriteFile(plugin, []byte("build-0"), 0o755); err != nil {
		t.Fatal(err)
	}
	if ownHookEngine(plugin, home) {
		t.Error("a plugin copy from another build was taken for the current one")
	}
	if ownHookEngine(filepath.Join(home, "elsewhere", "openbox"), home) {
		t.Error("an unrelated openbox was taken for OpenBox's own")
	}
}
