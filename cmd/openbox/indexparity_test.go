package main

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/intervention"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
	"github.com/openbox-ai/openbox-shift-left/internal/sessionstate"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The read index must not change what a read verb prints: every verb's JSON
// is compared with the index off, cold (no index file) and warm, at clocks
// that put local midnight on either side of the UTC day.

type parityClock struct {
	name string
	now  time.Time
	loc  *time.Location
}

func parityClocks(t *testing.T) []parityClock {
	t.Helper()
	saigon, err := time.LoadLocation("Asia/Saigon")
	if err != nil {
		t.Fatal(err)
	}
	return []parityClock{
		{"utc-1800", time.Date(2026, 11, 9, 18, 0, 0, 0, time.UTC), time.UTC},
		{"saigon-0030", time.Date(2026, 11, 9, 0, 30, 0, 0, saigon), saigon},
		{"saigon-2330", time.Date(2026, 11, 9, 23, 30, 0, 0, saigon), saigon},
	}
}

// pinClocks fixes every read verb's clock and the local zone at c.
func pinClocks(t *testing.T, c parityClock) {
	t.Helper()
	prevLocal, prevSession, prevTrace, prevActivity := time.Local, sessionNow, traceNow, activityNow
	time.Local = c.loc
	statusSeams(t)
	statusNow = func() time.Time { return c.now }
	sessionNow = func() time.Time { return c.now }
	traceNow = func() time.Time { return c.now }
	activityNow = func() time.Time { return c.now }
	t.Cleanup(func() {
		time.Local, sessionNow, traceNow, activityNow = prevLocal, prevSession, prevTrace, prevActivity
	})
}

// seedParitySessions writes two session state files with distinct times.
func seedParitySessions(t *testing.T, at time.Time) {
	t.Helper()
	dir, err := constraints.SessionsDir("claude-code")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for i, sid := range []string{"sess-1", "sess-2"} {
		scope := sessionstate.Scope{Provider: "claude-code", AgentID: "agent-1", Checkout: "/work/repo", SessionID: sid}
		state := json.RawMessage(`{"session_id":"` + sid + `","goal":{"text":"ship the read index"}}`)
		b, err := json.Marshal(map[string]any{"schema_version": sessionstate.SchemaVersion, "scope": scope,
			"updated_at": at.Add(-time.Duration(i+1) * time.Hour), "state": state})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, scope.Key()+".json"), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// seedParityTrace writes today's trace plain and yesterday's gzipped, plus a
// line with no time, which sorts first.
func seedParityTrace(t *testing.T, dir string) {
	t.Helper()
	day := time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)
	rec := func(stage, lane string) trace.Record {
		return trace.Record{Proc: "openbox", SessionID: "sess-1", Stage: stage, Lane: lane}
	}
	old := writeTraceDay(t, dir, day.Add(-14*time.Hour), []trace.Record{rec("hook.pre", ""), rec("model.call", "transport")})
	gzipReplace(t, old)
	cur := writeTraceDay(t, dir, day.Add(10*time.Hour), []trace.Record{rec("decision.verdict", ""), rec("lms.generate", "")})
	f, err := os.OpenFile(cur, os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString(`{"pid":1,"proc":"openbox","session_id":"sess-1","stage":"hook.untimed"}` + "\n")
	f.Close()
}

// seedParityAlignment writes alignment history on both sides of the UTC day:
// a block and its answer, and an older warning.
func seedParityAlignment(t *testing.T, home string) {
	t.Helper()
	at := time.Date(2026, 11, 9, 9, 0, 0, 0, time.UTC)
	for _, e := range []intervention.Entry{
		{ID: "al-old", At: at.Add(-30 * time.Hour), SessionID: "sess-2", Provider: "claude-code", Cause: constraints.CauseDrift,
			Outcome: intervention.Notify, Policy: "notify", GoalRevision: 1},
		{ID: "al-block", At: at, SessionID: "sess-1", Provider: "claude-code", Cause: constraints.CauseDrift,
			Outcome: intervention.Blocked, QuestionID: "q-1", Policy: "block", GoalRevision: 2},
		{ID: "al-answer", At: at.Add(90 * time.Second), SessionID: "sess-1", Provider: "claude-code", Cause: constraints.CauseDrift,
			Outcome: intervention.Resolved, QuestionID: "q-1", Policy: "block", Form: "continue", GoalRevision: 2},
	} {
		if err := intervention.Append(home, e); err != nil {
			t.Fatal(err)
		}
	}
}

type parityFixture struct {
	name string
	seed func(t *testing.T, home string)
}

func parityFixtures() []parityFixture {
	rich := func(seed func(*testing.T, string)) func(*testing.T, string) {
		return func(t *testing.T, home string) {
			seed(t, home)
			seedParitySessions(t, todayNow)
			seedParityTrace(t, os.Getenv(trace.EnvDir))
			seedParityAlignment(t, home)
		}
	}
	return []parityFixture{
		{"empty", func(*testing.T, string) {}},
		{"busy", rich(todayBusyDay)},
		{"week", rich(reviewWeek)},
		{"crowd", rich(crowdedDay)},
	}
}

// crowdedDay puts more blocks than status lists at one instant, so the
// newest-50 cut falls among rows with the same time, and adds a rule block
// with no findings, one with several, and an answered approval request.
func crowdedDay(t *testing.T, home string) {
	t.Helper()
	todayBusyDay(t, home)
	at := time.Date(2026, 11, 9, 16, 0, 0, 0, time.UTC)
	var fs []todaySeedFinding
	for i := range 40 {
		fs = append(fs, todaySeedFinding{ref: fmt.Sprintf("crowd-%02d", i%7), rule: fmt.Sprintf("dangerous_commands/crowd-%c", 'a'+i%15),
			category: "excessive-autonomy", severity: "high", outcome: "blocked", tool: "Bash",
			path: fmt.Sprintf("p%02d", i), at: at})
	}
	todaySeed(t, home, fs...)
	var recs []hookflow.EnforcementRecord
	for i := range 30 {
		r := hookflow.EnforcementRecord{SessionID: "crowd-r", ToolKind: "Write", Verdict: "BLOCK", Timestamp: at.Format(time.RFC3339Nano)}
		switch i % 3 {
		case 1:
			r.Findings = []hookflow.EnforcementFinding{{FindingID: fmt.Sprintf("cf-%d", i), Label: "no-backend", Result: "violation"}}
		case 2:
			r.Verdict = "HALT"
			r.Findings = []hookflow.EnforcementFinding{
				{FindingID: fmt.Sprintf("cf-%d-a", i), Label: "no-backend", Result: "violation"},
				{FindingID: fmt.Sprintf("cf-%d-b", i), Label: "keep-env", Result: "violation"}}
		}
		recs = append(recs, r)
	}
	recs = append(recs, hookflow.EnforcementRecord{SessionID: "crowd-r", ToolKind: "Edit", Verdict: "REQUIRE_APPROVAL",
		Timestamp: at.Format(time.RFC3339Nano), Findings: []hookflow.EnforcementFinding{{FindingID: "f-answered", Label: "no-backend", Result: "violation"}}})
	todaySeedEnforcements(t, recs...)
	// Enough sessions and trace records that every list has a page 2.
	var ids []string
	for i := range 15 {
		ids = append(ids, fmt.Sprintf("crowd-s%02d", i))
	}
	writeSessions(t, ids, at)
	var trs []trace.Record
	for i := range 25 {
		stage := "hook.pre"
		if i%2 == 1 {
			stage = "gate.verdict"
		}
		trs = append(trs, trace.Record{Proc: "openbox", SessionID: "sess-1", Stage: stage, Summary: fmt.Sprintf("crowd %d", i)})
	}
	writeTraceDay(t, os.Getenv(trace.EnvDir), at, trs)
}

// parityRun runs one read verb at c and returns its stdout.
func parityRun(t *testing.T, c parityClock, args []string) string {
	t.Helper()
	var out, errb bytes.Buffer
	code := 0
	switch args[0] {
	case "today":
		code = todayMain(args[1:], &out, &errb, c.now)
	case "review":
		code = reviewMain(args[1:], &out, &errb, c.now)
	default:
		a, o, e := testApp(map[string]string{trace.EnvDir: os.Getenv(trace.EnvDir)})
		code = a.run(args)
		out, errb = *o, *e
	}
	if code != exitOK {
		t.Fatalf("%v: exit %d; stderr=%s", args, code, errb.String())
	}
	return out.String()
}

func parityCommands() [][]string {
	return [][]string{
		{"status", "--json"},
		{"today", "--json"},
		{"review", "--json", "--since", "1d"},
		{"review", "--json", "--since", "7d"},
		{"session", "list", "--json"},
		{"session", "show", "--json", "--session", "sess-1"},
		{"trace", "--json", "sess-1"},
		{"session", "list", "--json", "--page", "2", "--as-of", parityAsOf},
		{"trace", "--json", "sess-1", "--page", "2", "--as-of", parityAsOf},
		{"trace", "--json", "sess-1", "--source", "hook", "--as-of", parityAsOf},
		{"review", "--json", "--since", "7d", "--page", "2", "--as-of", parityAsOf},
		{"today", "--json", "--section", "blocked", "--page", "2", "--as-of", parityAsOf},
		{"trace", "--list", "--json"},
		{"trace", "--list", "--json", "--since", "12h"},
		{"activity", "--json"},
		{"activity", "--json", "--since", "7d"},
		{"attention", "--json"},
	}
}

// parityAsOf is the UTC test clock, the as_of later pages pass back.
const parityAsOf = "2026-11-09T18:00:00Z"

// updateStoreParity rewrites the goldens from the verbs' current output. The
// goldens were first written by the file readers the store replaced, so a
// verb answering from the store must print exactly what reading the files
// printed on the same seeded data.
var updateStoreParity = flag.Bool("update-store-parity", false, "rewrite testdata/storeparity from the current output")

// storeParityDir is resolved before any test runs: a test's home helpers
// may change the working directory.
var storeParityDir = func() string {
	wd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	return filepath.Join(wd, "testdata", "storeparity")
}()

var storeBytesRE = regexp.MustCompile(`"store_bytes":\d+`)

// normalizeParity replaces this run's temporary paths with names, so a
// golden written in one run compares in the next.
func normalizeParity(t *testing.T, out string) string {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home, err := devconfig.Home()
	if err != nil {
		t.Fatal(err)
	}
	roots := []struct{ path, name string }{
		{exe, "<exe>"},
		{os.Getenv(trace.EnvDir), "<trace>"},
		{home, "<openbox-home>"},
		{os.Getenv("HOME"), "<home>"},
		// The administrator-owned hook files live under the test's own root,
		// at a place that differs by system.
		{devconfig.ManagedHooksFileHere("claude-code").Path, "<claude-code-managed-file>"},
		{devconfig.ManagedHooksFileHere("codex").Path, "<codex-managed-file>"},
	}
	// The trace writer stamps this test process's pid on every seeded record.
	out = strings.ReplaceAll(out, fmt.Sprintf(`"pid":%d,`, os.Getpid()), `"pid":0,`)
	// The store's size on disk depends on SQLite's page use.
	out = storeBytesRE.ReplaceAllString(out, `"store_bytes":0`)
	slices.SortFunc(roots, func(a, b struct{ path, name string }) int { return len(b.path) - len(a.path) })
	for _, r := range roots {
		if r.path != "" {
			out = strings.ReplaceAll(out, r.path, r.name)
		}
	}
	return out
}

// storeParityGolden is one clock and fixture's outputs, keyed by command line.
func storeParityGolden(c parityClock, fx parityFixture) string {
	return filepath.Join(storeParityDir, c.name+"-"+fx.name+".json")
}

func TestIndexParity(t *testing.T) {
	for _, c := range parityClocks(t) {
		for _, fx := range parityFixtures() {
			t.Run(c.name+"/"+fx.name, func(t *testing.T) {
				// A fresh home per clock: sealing a day is permanent, so one store
				// must never see the clock go backwards.
				home := todayHome(t)
				cleanStatusRelayFixture(t, home)
				t.Setenv(trace.EnvDir, t.TempDir())
				pinClocks(t, c)
				// The golden models three installed providers and an extra CLI
				// on PATH. Supply that state instead of borrowing the host tools.
				bin := t.TempDir()
				for _, name := range []string{"claude", "codex", "muse", "openbox"} {
					if err := os.WriteFile(filepath.Join(bin, name), []byte("#!/bin/sh\nexit 1\n"), 0o755); err != nil {
						t.Fatal(err)
					}
				}
				t.Setenv("CLAUDE_BIN", filepath.Join(bin, "claude"))
				t.Setenv("CODEX_BIN", filepath.Join(bin, "codex"))
				t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
				previousPAC, previousVPN := systemPACSupportedFn, relayVPNState
				systemPACSupportedFn = func() bool { return true }
				relayVPNState = func() *bool { return nil }
				t.Cleanup(func() {
					systemPACSupportedFn, relayVPNState = previousPAC, previousVPN
				})
				fx.seed(t, home)
				golden := map[string]string{}
				if !*updateStoreParity {
					raw, err := os.ReadFile(storeParityGolden(c, fx))
					if err != nil {
						t.Fatalf("read golden (run with -update-store-parity to write it): %v", err)
					}
					if err := json.Unmarshal(raw, &golden); err != nil {
						t.Fatal(err)
					}
				}
				for _, args := range parityCommands() {
					if fx.name == "empty" && args[0] == "session" && args[1] == "show" {
						continue // no session to show
					}
					key := strings.Join(args, " ")
					if *updateStoreParity {
						removeIndex(t, home)
						golden[key] = normalizeParity(t, parityRun(t, c, args))
					}
					want, ok := golden[key]
					if !ok {
						t.Fatalf("%v: no golden output", args)
					}
					// At the UTC clock every seed is in the past, so a seeded
					// fixture must print its data; at the Saigon clocks some
					// seeds are later than as_of and are rightly left out.
					if fx.name != "empty" && c.name == "utc-1800" && !slices.Contains(args, "--page") {
						requireParityContent(t, args, want)
					}
					removeIndex(t, home)
					cold := normalizeParity(t, parityRun(t, c, args))
					warm := normalizeParity(t, parityRun(t, c, args))
					requireReadyIndex(t, home, args)
					if cold != want {
						t.Errorf("%v cold store differs:\n--- golden\n%s\n--- store\n%s", args, want, cold)
					}
					if warm != want {
						t.Errorf("%v warm store differs:\n--- golden\n%s\n--- store\n%s", args, want, warm)
					}
				}
				if *updateStoreParity {
					raw, err := json.MarshalIndent(golden, "", "  ")
					if err != nil {
						t.Fatal(err)
					}
					if err := os.MkdirAll(filepath.Dir(storeParityGolden(c, fx)), 0o755); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(storeParityGolden(c, fx), append(raw, '\n'), 0o644); err != nil {
						t.Fatal(err)
					}
				}
			})
		}
	}
}

// requireParityContent keeps the parity check honest: on a seeded fixture,
// each verb must print the seeded data, so two empty outputs never pass.
func requireParityContent(t *testing.T, args []string, out string) {
	t.Helper()
	marker := map[string]string{
		"status":   `"recent_findings":[{`,
		"today":    `"blocked":[{`,
		"review":   `"rules":[{`,
		"session":  `"session_id":"`,
		"trace":    `"stage":"`,
		"activity": `"groups":[{`,
	}[args[0]]
	if args[0] == "trace" && slices.Contains(args, "--list") {
		marker = `"count":`
	}
	if args[0] == "attention" {
		return // the fixtures hold no open question
	}
	if !strings.Contains(out, marker) {
		t.Fatalf("%v printed none of the seeded data (want %s):\n%s", args, marker, out)
	}
}

// requireReadyIndex fails unless the index completed a full ingest, so a
// verb that silently fell back to the files cannot pass for parity.
func requireReadyIndex(t *testing.T, home string, args []string) {
	t.Helper()
	db, err := readindex.Open(home)
	if err != nil {
		t.Fatalf("%v: open index: %v", args, err)
	}
	defer db.Close()
	if !db.IngestedOnce() {
		t.Fatalf("%v: the index never completed an ingest; the verb read the files", args)
	}
}

func removeIndex(t *testing.T, home string) {
	t.Helper()
	files, _ := filepath.Glob(readindex.Path(home) + "*")
	for _, f := range files {
		if err := os.Remove(f); err != nil {
			t.Fatal(err)
		}
	}
}

func TestIndexRecreatedAfterDelete(t *testing.T) {
	home := todayHome(t)
	t.Setenv(trace.EnvDir, t.TempDir())
	c := parityClocks(t)[0]
	pinClocks(t, c)
	todayBusyDay(t, home)
	first := parityRun(t, c, []string{"status", "--json"})
	if _, err := os.Stat(readindex.Path(home)); err != nil {
		t.Fatalf("no index after status: %v", err)
	}
	removeIndex(t, home)
	if again := parityRun(t, c, []string{"status", "--json"}); again != first {
		t.Fatalf("status differs after the index was deleted:\n%s\n---\n%s", first, again)
	}
}
