package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/scanner"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// statusSeams pins the clock to the busy-day fixture and fails the test on
// any process or socket the poll must not reach.
func statusSeams(t *testing.T) *int {
	t.Helper()
	prevNow, prevPort, prevLMS, prevScanner := statusNow, portOccupied, modelProviders, doctorScannerStatus
	statusNow = func() time.Time { return time.Date(2026, 11, 9, 18, 0, 0, 0, time.UTC) }
	probes := new(int)
	portOccupied = func(string) (bool, string) { *probes++; return true, "" }
	modelProviders = func() []lms.ProviderStatus {
		return []lms.ProviderStatus{modelState(lms.Claude, lms.StateAvailable, ""), modelState(lms.Codex, lms.StateAvailable, "")}
	}
	// The scanner answers by default; a test about a stopped scanner says so.
	doctorScannerStatus = func(context.Context, string) (scanner.Status, error) { return scanner.Status{}, nil }
	t.Cleanup(func() {
		statusNow, portOccupied, modelProviders, doctorScannerStatus = prevNow, prevPort, prevLMS, prevScanner
	})
	return probes
}

func TestStatusSummarizesTheDay(t *testing.T) {
	home := todayHome(t)
	todayBusyDay(t, home)
	statusSeams(t)
	sinks := t.TempDir()
	enf := filepath.Join(sinks, "enforcements.jsonl")
	t.Setenv(devconfig.EnvEnforcementFile, enf)
	if err := os.WriteFile(enf, []byte(
		`{"session_id":"s","tool_kind":"Bash","verdict":"HALT","ts":"2026-11-09T17:00:00Z"}`+"\n"+
			`{"session_id":"s","tool_kind":"Read","verdict":"ALLOW","ts":"2026-11-09T17:01:00Z"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	traceDir := t.TempDir()
	prevTrace := trace.Dir()
	trace.SetDir(traceDir)
	t.Cleanup(func() { trace.SetDir(prevTrace) })

	a, out, errb := testApp(nil)
	if code := a.run([]string{"status", "--json"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	doc := requireMachineLines(t, out.String())[0]
	counts := doc["counts"].(map[string]any)
	if counts["blocked_today"] != float64(2) || counts["findings_today"] != float64(5) {
		t.Fatalf("counts = %v", counts)
	}
	recent := doc["recent_findings"].([]any)
	if len(recent) != 3 {
		t.Fatalf("recent = %v", recent)
	}
	if first := recent[0].(map[string]any); first["verdict"] != "HALT" || first["source"] != "constraint" {
		t.Fatalf("newest = %v", first)
	}
	if doc["mode"] == nil || doc["health"] == nil || doc["cli_version"] == nil {
		t.Fatalf("doc = %v", doc)
	}
	entries, _ := os.ReadDir(traceDir)
	if len(entries) != 0 {
		t.Fatalf("status wrote %d trace file(s)", len(entries))
	}
}

func TestStatusReportsAnUngovernedTool(t *testing.T) {
	_, _ = runStandaloneInit(t, "claude-code")
	statusSeams(t)
	if err := os.WriteFile(devconfig.ManagedHooksFileHere("claude-code").Path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	a, out, _ := testApp(nil)
	if code := a.run([]string{"status", "--json"}); code != exitOK {
		t.Fatal("status failed")
	}
	doc := requireMachineLines(t, out.String())[0]
	if doc["health"] != "error" {
		t.Fatalf("health = %v, want error with the hooks removed", doc["health"])
	}
}

func TestStatusDistinguishesStandaloneHooksFromARegisteredAgent(t *testing.T) {
	home, _ := runStandaloneInit(t, "codex")
	statusSeams(t)
	before := codexStatusTool(t, statusDoc(t))
	if before["governed"] != true || before["mode"] != "standalone" || before["needs_registration"] != true {
		t.Fatalf("standalone status = %v", before)
	}
	registerOverStandalone(t, home, "codex")
	after := codexStatusTool(t, statusDoc(t))
	if after["governed"] != true || after["mode"] != "standalone" || after["needs_registration"] != nil {
		t.Fatalf("registered status before linking = %v", after)
	}
}

func BenchmarkStatus(b *testing.B) {
	dir := b.TempDir()
	b.Setenv(devconfig.EnvHome, dir)
	b.Setenv("HOME", b.TempDir())
	b.Setenv(devconfig.EnvEnforcementFile, filepath.Join(b.TempDir(), "enf.jsonl"))
	findings := filepath.Join(dir, "safety", "findings")
	if err := os.MkdirAll(findings, 0o700); err != nil {
		b.Fatal(err)
	}
	now := time.Date(2026, 11, 9, 18, 0, 0, 0, time.UTC)
	for d := 0; d < 30; d++ {
		day := now.AddDate(0, 0, -d)
		f, err := os.Create(filepath.Join(findings, day.Format("2006-01-02")+".jsonl"))
		if err != nil {
			b.Fatal(err)
		}
		for i := 0; i < 200; i++ {
			fmt.Fprintf(f, `{"v":1,"ts":%q,"session_ref":"s%d","provider":"claude-code","request_id":"r%d","safety":{"finding_id":"S-%d-%d","rule_id":"r","category":"c","outcome":"blocked"},"dedupe_key":"k%d-%d"}`+"\n",
				day.Add(-time.Duration(i)*time.Minute).Format(time.RFC3339Nano), i, i, d, i, d, i)
		}
		f.Close()
	}
	prevNow, prevPort := statusNow, portOccupied
	statusNow = func() time.Time { return now }
	portOccupied = func(string) (bool, string) { return true, "" }
	defer func() { statusNow, portOccupied = prevNow, prevPort }()
	a, _, _ := testApp(nil)
	db, _, err := openIndex(dir, now, readindex.ForceIngest)
	if err != nil {
		b.Fatal(err)
	}
	defer db.Close()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := a.buildStatus(now, db); err != nil {
			b.Fatal(err)
		}
	}
}

// An open question from an ask is in status until it is answered, so the app
// can notify once and offer Continue or Stop.
func TestStatusListsOpenQuestions(t *testing.T) {
	isolateHome(t)
	statusSeams(t)
	rec := openDemoAsk(t, "sess-q")
	questions := func() []any {
		a, out, errb := testApp(nil)
		if code := a.run([]string{"status", "--json"}); code != exitOK {
			t.Fatalf("exit = %d; stderr=%s", code, errb)
		}
		qs, ok := requireMachineLines(t, out.String())[0]["questions"].([]any)
		if !ok {
			t.Fatalf("status has no questions list: %s", out.String())
		}
		return qs
	}
	qs := questions()
	if len(qs) != 1 {
		t.Fatalf("questions = %v", qs)
	}
	q := qs[0].(map[string]any)
	if q["id"] != rec.ID || q["session_id"] != "sess-q" || q["tool"] == "" || q["target"] != "src/api/a.ts" ||
		q["rule_text"] != "validate-inputs" || q["reason"] != "why" || q["at"] == nil {
		t.Fatalf("question = %v", q)
	}
	a, _, errb := testApp(nil)
	if code := a.run([]string{"session", "answer", "--session", "sess-q", rec.ID, "stop"}); code != exitOK {
		t.Fatalf("answer: exit %d: %s", code, errb.String())
	}
	if qs := questions(); len(qs) != 0 {
		t.Fatalf("an answered question is still open: %v", qs)
	}
}

// A tool counts as installed when it is on this machine, before OpenBox has
// set anything up for it: the app offers to govern only installed tools, so a
// fresh machine must still list the ones the developer uses.
func TestStatusDetectsToolsNotYetSetUp(t *testing.T) {
	isolateHomeUnbound(t)
	statusSeams(t)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	t.Setenv("CODEX_HOME", "")
	if err := os.MkdirAll(filepath.Join(os.Getenv("HOME"), ".codex"), 0o700); err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "muse"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)

	a, out, errb := testApp(nil)
	if code := a.run([]string{"status", "--json"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	installed := map[string]bool{}
	for _, raw := range requireMachineLines(t, out.String())[0]["tools"].([]any) {
		tool := raw.(map[string]any)
		installed[tool["provider"].(string)] = tool["installed"].(bool)
	}
	want := map[string]bool{"claude-code": false, "codex": true, "muse": true}
	for tool, w := range want {
		if installed[tool] != w {
			t.Errorf("%s installed = %v, want %v (tools: %v)", tool, installed[tool], w, installed)
		}
	}
}

func TestDesktopReadRefreshDoesNotCreateMissingOpenBoxHome(t *testing.T) {
	isolateHomeUnbound(t)
	missingHome := filepath.Join(t.TempDir(), "missing-openbox-home")
	t.Setenv(devconfig.EnvHome, missingHome)
	statusSeams(t)

	for _, args := range [][]string{
		{"status", "--json"},
		{"session", "list", "--all", "--json"},
	} {
		a, _, errb := testApp(nil)
		if code := a.run(args); code != exitOK {
			t.Fatalf("%v: exit = %d; stderr=%s", args, code, errb.String())
		}
		if _, err := os.Lstat(missingHome); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%v recreated the absent OpenBox home: %v", args, err)
		}
	}
}

// An app opened from Finder runs with PATH=/usr/bin:/bin:/usr/sbin:/sbin, so a
// tool installed the usual way into ~/.local/bin must still be found.
func TestStatusFindsToolsInUserBinOffPath(t *testing.T) {
	isolateHomeUnbound(t)
	statusSeams(t)
	t.Setenv("PATH", "/usr/bin:/bin")
	userBin := filepath.Join(os.Getenv("HOME"), ".local", "bin")
	if err := os.MkdirAll(userBin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(userBin, "muse"), []byte("#!/bin/sh\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"status", "--json"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	for _, raw := range requireMachineLines(t, out.String())[0]["tools"].([]any) {
		tool := raw.(map[string]any)
		if tool["provider"] == "muse" && tool["installed"] != true {
			t.Fatalf("muse in ~/.local/bin not detected: %v", tool)
		}
	}
}

// Status counts exactly the blocks `openbox today` lists: safety blocks, rule
// blocks and rule blocks still waiting for an answer, not answered ones.
func TestStatusCountsTheBlocksTodayLists(t *testing.T) {
	home := todayHome(t)
	todayBusyDay(t, home)
	statusSeams(t)
	v, err := buildToday(home, statusNow(), testStore(t, home, statusNow()), pageReq{Number: 1, AsOf: statusNow()}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"status", "--json"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	doc := requireMachineLines(t, out.String())[0]
	counts := doc["counts"].(map[string]any)
	if got := counts["blocked_today"]; got != float64(len(v.Blocked)) || len(v.Blocked) != 3 {
		t.Fatalf("status blocked_today = %v, today lists %d", got, len(v.Blocked))
	}
	ids := map[string]bool{}
	for _, f := range doc["recent_findings"].([]any) {
		ids[f.(map[string]any)["id"].(string)] = true
	}
	for _, f := range v.Blocked {
		if !ids[f.FindingID] {
			t.Errorf("today's block %s (%s) is not in status", f.FindingID, f.RuleID)
		}
	}
	if ids["f-answered"] {
		t.Error("status lists an answered rule block")
	}
}

// The retention status reports the configured window, the one the store
// prunes to, not the product default.
func TestStatusRetentionReportsConfiguredWindow(t *testing.T) {
	home := isolateHome(t)
	statusSeams(t)
	now := statusNow()
	a, _, _ := testApp(nil)
	db := testStore(t, home, now)
	for _, days := range []int{7, 30} {
		if err := devconfig.SetRetentionDays(days); err != nil {
			t.Fatal(err)
		}
		v, err := a.buildStatus(now, db)
		if err != nil {
			t.Fatal(err)
		}
		if v.Retention.RetainDays != days || !v.Retention.EstimatedCutoff.Equal(trace.RetentionWindowStart(now, days)) {
			t.Errorf("%d-day window: status retention = %+v", days, v.Retention)
		}
		if !v.Retention.EstimatedCutoff.Equal(devconfig.RetentionStartDay(now, days)) {
			t.Errorf("%d-day window: cutoff %v is not the store's first kept day", days, v.Retention.EstimatedCutoff)
		}
	}
}

// fakeStoreBytes pins the store size status and doctor read.
func fakeStoreBytes(t *testing.T, n int64) {
	t.Helper()
	prev := storeBytes
	storeBytes = func(string) (int64, error) { return n, nil }
	t.Cleanup(func() { storeBytes = prev })
}

// Past the soft limit, status warns and suggests a shorter window; under it,
// it says nothing. Nothing is deleted for size either way.
func TestStatusWarnsPastTheStoreSoftLimit(t *testing.T) {
	isolateHome(t)
	statusSeams(t)
	for _, tc := range []struct {
		name  string
		bytes int64
		warn  bool
	}{
		{"under", devconfig.StoreSoftLimitBytes - 1, false},
		{"at", devconfig.StoreSoftLimitBytes, false},
		{"over", devconfig.StoreSoftLimitBytes + 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fakeStoreBytes(t, tc.bytes)
			doc := statusDoc(t)
			retention := doc["retention"].(map[string]any)
			if retention["store_bytes"] != float64(tc.bytes) || retention["soft_limit_bytes"] != float64(devconfig.StoreSoftLimitBytes) {
				t.Fatalf("retention = %v", retention)
			}
			if got := retention["size_pressure"] == "over_budget"; got != tc.warn {
				t.Fatalf("size_pressure = %v, want over_budget=%v", retention["size_pressure"], tc.warn)
			}
			var reason map[string]any
			for _, r := range doc["health_reasons"].([]any) {
				if r.(map[string]any)["code"] == "store.over_soft_limit" {
					reason = r.(map[string]any)
				}
			}
			if (reason != nil) != tc.warn {
				t.Fatalf("soft-limit health reason = %v, want present=%v", reason, tc.warn)
			}
			if tc.warn {
				summary, _ := reason["summary"].(string)
				if reason["severity"] != "attention" || !strings.Contains(summary, "fewer days in Settings") || !strings.Contains(summary, "deletes nothing early") {
					t.Fatalf("soft-limit reason = %v", reason)
				}
			}
		})
	}
}

func TestRestoredWorkspaceReadsDoNotProbeProviders(t *testing.T) {
	home := todayHome(t)
	now := statusNow()
	_ = testStore(t, home, now)
	prior := modelProviders
	t.Cleanup(func() { modelProviders = prior })
	modelProviders = func() []lms.ProviderStatus {
		t.Fatal("a restored data read probed providers")
		return nil
	}
	for _, args := range [][]string{
		{"status", "--summary", "--json", "--restored-read"},
		{"today", "--json", "--restored-read"},
	} {
		parityRun(t, parityClock{now: now}, args)
	}
}

// Warnings a call went on with (a warn rule broken, goal drift in notify
// mode) are listed as WARN recent findings with a stable id, their source and
// a one-line summary, and no count includes them: status and today report
// the same blocks with or without them.
func TestStatusListsWarningsWithoutCountingThem(t *testing.T) {
	home := todayHome(t)
	todayBusyDay(t, home)
	at := time.Date(2026, 11, 9, 14, 50, 0, 0, time.UTC).Format(time.RFC3339Nano)
	todaySeedEnforcements(t,
		hookflow.EnforcementRecord{SessionID: "sess-3", Verdict: hookflow.EnforcementVerdictWarn, Source: "local", Timestamp: at,
			Findings: []hookflow.EnforcementFinding{
				{FindingID: "W-rule", Label: "no-secrets", Result: "violation", Source: hookflow.WarnSourceRule, Reason: "secrets/key.txt"},
			}},
		hookflow.EnforcementRecord{SessionID: "sess-3", ModelOnly: true, Verdict: hookflow.EnforcementVerdictWarn, Source: "local", Timestamp: at,
			Findings: []hookflow.EnforcementFinding{
				{FindingID: "W-goal", Label: "goal", Result: hookflow.FindingResultDrift, Source: hookflow.WarnSourceGoal,
					Reason: "docs/a.md may not serve the session goal"},
			}},
	)
	statusSeams(t)
	v, err := buildToday(home, statusNow(), testStore(t, home, statusNow()), pageReq{Number: 1, AsOf: statusNow()}, "", true)
	if err != nil {
		t.Fatal(err)
	}
	a, out, errb := testApp(nil)
	if code := a.run([]string{"status", "--json"}); code != exitOK {
		t.Fatalf("exit = %d; stderr=%s", code, errb)
	}
	doc := requireMachineLines(t, out.String())[0]
	if got := doc["counts"].(map[string]any)["blocked_today"]; got != float64(3) || len(v.Blocked) != 3 {
		t.Fatalf("blocked_today = %v and today lists %d blocks; want 3 each, warnings not counted", got, len(v.Blocked))
	}
	want := map[string][2]string{
		"W-rule": {hookflow.WarnSourceRule, `Rule "no-secrets" was broken: secrets/key.txt`},
		"W-goal": {hookflow.WarnSourceGoal, "Off-goal change: docs/a.md may not serve the session goal"},
	}
	for _, raw := range doc["recent_findings"].([]any) {
		f := raw.(map[string]any)
		id, _ := f["id"].(string)
		w, ok := want[id]
		if !ok {
			if f["verdict"] == "WARN" {
				t.Errorf("unexpected WARN finding %v", f)
			}
			continue
		}
		delete(want, id)
		if (f["model_only"] == true) != (id == "W-goal") {
			t.Errorf("WARN finding %s has unexpected model_only value %v", id, f["model_only"])
		}
		if f["verdict"] != "WARN" || f["source"] != w[0] || f["summary"] != w[1] || f["session_id"] != "sess-3" || f["at"] != at {
			t.Errorf("WARN finding = %v; want source %q summary %q in sess-3 at %s", f, w[0], w[1], at)
		}
	}
	if len(want) != 0 {
		t.Fatalf("status did not list the warnings %v", want)
	}
}
