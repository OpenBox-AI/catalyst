package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/usageanalytics"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/setuptransaction"
)

// TestAnalyticsIsNotSharedUntilTheDeveloperAgrees: a fresh machine has no
// answer, and enable and disable record the developer's answer.
func TestAnalyticsIsNotSharedUntilTheDeveloperAgrees(t *testing.T) {
	t.Setenv(devconfig.EnvHome, t.TempDir())
	if got := readAnalyticsConsent(); got != analyticsNotAsked {
		t.Fatalf("a fresh machine reads %q, want %q", got, analyticsNotAsked)
	}
	for verb, want := range map[string]string{"enable": analyticsGranted, "disable": analyticsDeclined} {
		a, out, errb := testApp(nil)
		if code := a.run([]string{"analytics", verb, "--json"}); code != exitOK {
			t.Fatalf("%s: exit = %d; stderr=%s", verb, code, errb)
		}
		res := terminalEvent(t, requireMachineLines(t, out.String()))
		if got := res["analytics"].(map[string]any)["consent"]; got != want {
			t.Errorf("%s: result consent = %v, want %s", verb, got, want)
		}
		if got := readAnalyticsConsent(); got != want {
			t.Errorf("%s: recorded %q, want %q", verb, got, want)
		}
	}
}

type usageCounter struct {
	Name  string            `json:"name"`
	Props map[string]string `json:"props"`
	At    int64             `json:"at"`
}

func usageCounters(t *testing.T, home string) []usageCounter {
	t.Helper()
	grant := usageanalytics.Read(home)
	files, err := os.ReadDir(usageanalytics.GrantDir(home, grant.DecidedAt))
	if err != nil {
		t.Fatal(err)
	}
	var counters []usageCounter
	for _, f := range files {
		raw, err := os.ReadFile(filepath.Join(usageanalytics.GrantDir(home, grant.DecidedAt), f.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var counter usageCounter
		if err := json.Unmarshal(raw, &counter); err != nil {
			t.Fatal(err)
		}
		counters = append(counters, counter)
	}
	return counters
}

func TestAnalyticsRenewedDisclosureAndWithdrawal(t *testing.T) {
	home := t.TempDir()
	t.Setenv(devconfig.EnvHome, home)
	path := filepath.Join(home, analyticsConsentFile)
	for _, trial := range []struct{ consent, want string }{{"granted", "not_asked"}, {"declined", "declined"}} {
		raw, _ := json.Marshal(consentRecord{Consent: trial.consent, DecidedAt: time.Now()})
		if err := os.WriteFile(path, raw, 0600); err != nil {
			t.Fatal(err)
		}
		usageanalytics.DecisionResolved()
		if got := readAnalyticsConsent(); got != trial.want {
			t.Fatalf("old %s = %s", trial.consent, got)
		}
		if _, err := os.Stat(filepath.Join(home, usageanalytics.QueueDir)); !os.IsNotExist(err) {
			t.Fatal("legacy choice queued analytics")
		}
	}
	if err := writeConsent(analyticsConsentFile, analyticsGranted); err != nil {
		t.Fatal(err)
	}
	grant := usageanalytics.Read(home)
	usageanalytics.SessionStarted("codex", grant.DecidedAt.Add(-time.Second))
	usageanalytics.SessionStarted("unlisted-provider", time.Now())
	usageanalytics.RuleChanged("a private rule")
	usageanalytics.DecisionResolved()
	if got := usageCounters(t, home); len(got) != 1 || got[0].Name != "decision_resolved" || len(got[0].Props) != 0 {
		t.Fatalf("records: %+v", got)
	}
	if err := writeConsent(analyticsConsentFile, analyticsDeclined); err != nil {
		t.Fatal(err)
	}
	usageanalytics.DecisionResolved()
	if _, err := os.Stat(usageanalytics.GrantDir(home, grant.DecidedAt)); !os.IsNotExist(err) {
		t.Fatal("withdrawal retained the queue")
	}
	if err := writeConsent(analyticsConsentFile, analyticsGranted); err != nil {
		t.Fatal(err)
	}
	if len(usageCounters(t, home)) != 0 || usageanalytics.Read(home).DecidedAt.Equal(grant.DecidedAt) {
		t.Fatal("new grant reused data")
	}
}

func TestAnalyticsRuleChangesOnlyAfterAppliedMutations(t *testing.T) {
	rulesFixture(t)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	if err := writeConsent(analyticsConsentFile, analyticsGranted); err != nil {
		t.Fatal(err)
	}
	save := func(body string, args ...string) {
		t.Helper()
		_, code, errs := runRulesJSON(t, body, append([]string{"set", "--json"}, args...)...)
		if code != exitOK {
			t.Fatal(errs)
		}
	}
	const create = `{"text":"Keep the fixture private"}`
	const existing = `{"id":"keep-the-fixture-private","text":"Keep the fixture private"}`
	save(create, "--dry-run")
	save(create)
	save(existing)
	save(`{"id":"keep-the-fixture-private","text":"Keep all fixtures private"}`)
	save(`{"id":"keep-the-fixture-private","text":"Keep all fixtures private","status":"disabled"}`)
	save(`{"id":"keep-the-fixture-private","text":"Keep all fixtures private","status":"active"}`)
	counts := map[string]int{}
	for _, event := range usageCounters(t, home) {
		if event.Name != "rule_changed" || len(event.Props) != 1 {
			t.Fatalf("unexpected event: %+v", event)
		}
		counts[event.Props["action"]]++
	}
	for _, action := range []string{"created", "edited", "disabled", "enabled"} {
		if counts[action] != 1 {
			t.Fatalf("rule counts: %v", counts)
		}
	}
}

func TestAnalyticsRepeatedDecision(t *testing.T) {
	isolateHome(t)
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	if err = writeConsent(analyticsConsentFile, analyticsGranted); err != nil {
		t.Fatal(err)
	}
	ask := openDemoAsk(t, "analytics-decision")
	for _, answer := range []string{"keep-asking", "stop", "stop"} {
		a, _, _ := testApp(nil)
		a.run([]string{"session", "answer", ask.ID, answer, "--session", "analytics-decision"})
	}
	got := usageCounters(t, home)
	if len(got) != 1 || got[0].Name != "decision_resolved" || len(got[0].Props) != 0 {
		t.Fatalf("expected one resolved question: %+v", got)
	}
}

func TestAnalyticsRollbackRestoresPriorGrant(t *testing.T) {
	home := isolateHomeUnbound(t)
	if err := writeConsent(analyticsConsentFile, analyticsGranted); err != nil {
		t.Fatal(err)
	}
	before := usageanalytics.Read(home)
	usageanalytics.DecisionResolved()
	id, err := setuptransaction.Begin(home, os.Getpid(), nil)
	if err != nil {
		t.Fatal(err)
	}
	dir, err := setuptransaction.Path(home, id)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv(setuptransaction.Env, dir)
	if err := writeConsent(analyticsConsentFile, analyticsDeclined); err != nil {
		t.Fatal(err)
	}
	s, err := setuptransaction.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := rollbackSetupFiles(dir, s.Entries); err != nil {
		t.Fatal(err)
	}
	if got := usageanalytics.Read(home); !got.Granted() || !before.DecidedAt.Equal(got.DecidedAt) {
		t.Fatalf("original consent was not restored: %+v", got)
	}
	usageanalytics.RuleChanged("edited")
	if got := usageCounters(t, home); len(got) != 1 || got[0].Name != "rule_changed" {
		t.Fatalf("restored grant queue: %+v", got)
	}
}

// TestAnAgentCannotAgreeToShareAnalytics: inside a governed agent session the
// answer is refused and nothing is recorded.
func TestAnAgentCannotAgreeToShareAnalytics(t *testing.T) {
	t.Setenv(devconfig.EnvHome, t.TempDir())
	for _, m := range governedSessionMarkers {
		a, out, _ := testApp(map[string]string{m: "1"})
		if code := a.run([]string{"analytics", "enable", "--json"}); code == exitOK {
			t.Fatalf("%s: analytics enable succeeded inside a governed session", m)
		}
		if res := terminalEvent(t, requireMachineLines(t, out.String())); res["code"] != "governed_session" {
			t.Fatalf("%s: terminal = %v", m, res)
		}
		if got := readAnalyticsConsent(); got != analyticsNotAsked {
			t.Fatalf("%s: a refused enable recorded %q", m, got)
		}
	}
}

// TestStatusReportsTheAnalyticsAnswer: the app reads the answer from status.
func TestStatusReportsTheAnalyticsAnswer(t *testing.T) {
	todayHome(t)
	statusSeams(t)
	for _, want := range []string{analyticsNotAsked, analyticsGranted} {
		if want != analyticsNotAsked {
			if err := writeConsent(analyticsConsentFile, want); err != nil {
				t.Fatal(err)
			}
		}
		a, out, errb := testApp(nil)
		if code := a.run([]string{"status", "--json"}); code != exitOK {
			t.Fatalf("exit = %d; stderr=%s", code, errb)
		}
		doc := requireMachineLines(t, out.String())[0]
		if got := doc["analytics"].(map[string]any)["consent"]; got != want {
			t.Errorf("status analytics consent = %v, want %s", got, want)
		}
	}
}
