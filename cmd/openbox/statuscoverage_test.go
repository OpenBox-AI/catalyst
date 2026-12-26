package main

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/providers"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

// Capability support describes the adapter, not observed execution or a
// successful test result. Keep this distinction when extending status.
func TestStatusCoverageCharacterizesProviderOutcomes(t *testing.T) {
	for _, tc := range []struct {
		provider  string
		supported bool
	}{{"claude-code", true}, {"codex", false}, {"muse", true}} {
		engine, err := providers.Engine(tc.provider)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, capability := range engine.Capabilities() {
			if capability.Key == "tool.status" {
				found = true
				if capability.Supported != tc.supported {
					t.Fatalf("%s structural outcome = %v", tc.provider, capability.Supported)
				}
			}
		}
		if !found {
			t.Fatalf("%s has no outcome capability", tc.provider)
		}
	}
}

func TestStatusCoverageHookObservationStates(t *testing.T) {
	for _, tc := range []struct {
		name, want           string
		governed             bool
		age                  time.Duration
		changedAfter, broken bool
	}{
		{"configured never observed", "pending", true, 0, false, false},
		{"recent observed", "observed", true, time.Minute, false, false},
		{"removed after observation", "interrupted", false, time.Minute, false, false},
		{"registration changed", "pending", true, time.Minute, true, false},
		{"expired observation", "stale", true, 8 * 24 * time.Hour, false, false},
		{"unreadable history", "unknown", true, time.Minute, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			isolateHome(t)
			now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
			path := hookFile("claude-code")
			if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(`{"hooks":{}}`), 0600); err != nil {
				t.Fatal(err)
			}
			changed := now.Add(-10 * 24 * time.Hour)
			if tc.changedAfter {
				changed = now
			}
			if err := os.Chtimes(path, changed, changed); err != nil {
				t.Fatal(err)
			}
			observed := statusHookHistory{Records: map[string]statusHookRecord{}}
			if tc.age > 0 {
				observed.Records["claude-code"] = statusHookRecord{TS: now.Add(-tc.age), Provider: "claude-code", SessionID: "s", Outcome: "ok"}
			}
			observed.Unknown = map[string]bool{"claude-code": tc.broken}
			coverage := projectStatusCoverage(statusTool{Provider: "claude-code", Governed: tc.governed}, now, 7, observed, nil)
			if coverage.Hooks.State != tc.want {
				t.Fatalf("hooks = %+v, want %s", coverage.Hooks, tc.want)
			}
			if tc.age > 0 && !tc.broken && coverage.Hooks.ObservedAt == nil {
				t.Fatal("lost previous observation time")
			}
			if coverage.ProviderVersion != nil || coverage.Sandbox.State != "unknown" {
				t.Fatalf("invented evidence: %+v", coverage)
			}
		})
	}
}

func TestStatusCoverageGoalRequiresMatchingObservedSession(t *testing.T) {
	isolateHome(t)
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	scope := constraints.Scope{Provider: "codex", AgentID: "unregistered", Checkout: t.TempDir(), SessionID: "s"}
	s, err := constraints.Update(scope, func(s *constraints.State) error {
		s.AlignmentPolicy = &constraints.AlignmentPolicyObservation{Mode: "notify", Source: "config", ObservedAt: now.Add(-time.Minute)}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	r := sessionRef{tool: "codex", state: s}
	history := statusHookHistory{Records: map[string]statusHookRecord{"codex": {TS: now, Provider: "codex", SessionID: "s", SessionRef: r.token(), Outcome: "ok"}}}
	coverage := projectStatusCoverage(statusTool{Provider: "codex"}, now, 7, history, []sessionRef{r})
	if coverage.Goal.State != "observed" || coverage.Goal.Mode != "notify" || coverage.Goal.Source != "config" || coverage.Goal.SessionID != "s" {
		t.Fatalf("goal = %+v", coverage.Goal)
	}
	if coverage.Outcomes.State != "unreported" {
		t.Fatalf("Codex outcomes = %+v", coverage.Outcomes)
	}
	r.state.AlignmentPolicy.Mode = "inactive"
	if got := projectStatusCoverage(statusTool{Provider: "codex"}, now, 7, history, []sessionRef{r}); got.Goal.Mode != "inactive" {
		t.Fatalf("lost observed inactive goal policy: %+v", got.Goal)
	}
	history.Records["codex"] = statusHookRecord{TS: now, Provider: "codex", SessionID: "another"}
	if got := projectStatusCoverage(statusTool{Provider: "codex"}, now, 7, history, []sessionRef{r}); got.Goal.State != "unknown" {
		t.Fatalf("borrowed another session policy: %+v", got.Goal)
	}
}

func TestStatusCoverageCodexManagedRegistration(t *testing.T) {
	isolateHome(t)
	path := devconfig.ManagedHooksFileHere("codex").Path
	doc, err := providers.MergeManagedHooks("codex", nil, devconfig.AdminEnginePath(), "")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 16, 12, 0, 0, 0, time.UTC)
	observed := now.Add(-time.Minute)
	history := statusHookHistory{Records: map[string]statusHookRecord{"codex": {TS: observed, Provider: "codex"}}}
	tool := statusTool{Provider: "codex", Governed: true}
	for _, tc := range []struct {
		name, want string
		doc        []byte
		registered time.Time
	}{
		{"current TOML", "observed", doc, observed.Add(-time.Minute)},
		{"rewritten after hook", "pending", doc, now},
		{"malformed TOML", "unknown", []byte("[hooks"), observed.Add(-time.Minute)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeManagedForTest(t, path, tc.doc)
			if err := os.Chtimes(path, tc.registered, tc.registered); err != nil {
				t.Fatal(err)
			}
			got := projectStatusCoverage(tool, now, 7, history, nil).Hooks
			if got.State != tc.want || got.ObservedAt == nil || !got.ObservedAt.Equal(observed) {
				t.Fatalf("hook observation = %+v, want %s at %s", got, tc.want, observed)
			}
		})
	}
}

func TestStatusCoverageWireAndCaptureDisabled(t *testing.T) {
	_, _ = runStandaloneInit(t, "codex")
	statusSeams(t)
	path, _ := devconfig.DevConfigPathFor("codex")
	off := false
	if err := devconfig.WriteConfig(path, devconfig.Update{ContentCapture: &off}); err != nil {
		t.Fatal(err)
	}
	doc := statusDoc(t)
	tool := codexStatusTool(t, doc)
	if capture, ok := tool["capture"].(map[string]any); !ok || capture["state"] != "disabled" {
		t.Fatalf("capture = %v", tool["capture"])
	}
	if _, ok := tool["coverage"].(map[string]any); !ok {
		t.Fatal("missing coverage projection")
	}
	if _, ok := doc["retention"].(map[string]any); !ok {
		t.Fatal("missing retention projection")
	}
	raw, _ := json.Marshal(doc["retention"])
	if len(raw) == 0 {
		t.Fatal("missing retention wire")
	}
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := codexStatusTool(t, statusDoc(t))["capture"].(map[string]any)["state"]; got != "unknown" {
		t.Fatalf("broken capture config = %v", got)
	}
}

// statusHistoryFrom builds a store from the trace files in dir, as the
// ingest at statusTestNow leaves it, and reads the hook history from it.
func statusHistoryFrom(t *testing.T, dir string, now time.Time, since map[string]time.Time) statusHookHistory {
	t.Helper()
	db := statusHistoryStore(t, dir)
	return readStatusHookHistory(db, now, since)
}

func statusHistoryStore(t *testing.T, dir string) *readindex.DB {
	t.Helper()
	db, err := readindex.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	// A bounded ingest can yield partway through a large fixture. Complete
	// setup over successive passes, as the continuous ingester does.
	deadline := time.Now().Add(time.Minute)
	for {
		_, err := db.Ingest(readindex.Sources{TraceDir: dir}, statusTestNow)
		if err == nil {
			return db
		}
		var sources *readindex.SourceErrors
		if !errors.As(err, &sources) || !readindex.OnlyTraceIncomplete(sources.Err) || time.Now().After(deadline) {
			t.Fatal(err)
		}
	}
}

func TestStatusCoverageReadsHookHistoryFromTheStore(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "trace-2026-11-16.jsonl")
	row := `{"ts":"2026-11-16T11:00:00Z","provider":"codex","session_id":"s","stage":"hook.in","outcome":"ok"}`
	if err := os.WriteFile(path, []byte(row+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := statusHistoryFrom(t, dir, statusTestNow, codexOnly); got.Unknown["codex"] || got.Records["codex"].SessionID != "s" {
		t.Fatalf("history = %+v", got)
	}
	// A line that does not decode never reaches the store: it is no
	// observation and hides none.
	if err := os.WriteFile(path, []byte(row+"\n"+`{"stage":"hook.in",broken`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := statusHistoryFrom(t, dir, statusTestNow, codexOnly); got.Unknown["codex"] || got.Records["codex"].SessionID != "s" {
		t.Fatalf("history beside a corrupt line = %+v", got)
	}
	if got := statusHistoryFrom(t, t.TempDir(), statusTestNow, codexOnly); got.Unknown["codex"] || len(got.Records) != 0 {
		t.Fatalf("empty history = %+v", got)
	}
	// A store that cannot be read claims nothing.
	db := statusHistoryStore(t, dir)
	db.Close()
	if got := readStatusHookHistory(db, statusTestNow, codexOnly); !got.Unknown["codex"] || len(got.Records) != 0 {
		t.Fatalf("unreadable store = %+v", got)
	}
}

// The walk's read budget (while the observation index is backfilled) bounds
// the observation headers decoded; running out leaves the providers not yet
// settled unknown.
func TestStatusHookHistoryReadBudget(t *testing.T) {
	forceStatusHookScan(t)
	dir := t.TempDir()
	var b strings.Builder
	for i := range 20 {
		b.WriteString(statusTraceLine(fmt.Sprintf("2026-11-16T10:%02d:00Z", i), "codex", "hook.in", "parse_error"))
	}
	if err := os.WriteFile(filepath.Join(dir, "trace-2026-11-16.jsonl"), []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
	prev := statusHistoryBytes
	statusHistoryBytes = 1 << 10
	t.Cleanup(func() { statusHistoryBytes = prev })
	if got := statusHistoryFrom(t, dir, statusTestNow, codexOnly); !got.Unknown["codex"] || len(got.Records) != 0 {
		t.Fatalf("history past the budget = %+v", got)
	}
	statusHistoryBytes = prev
	if got := statusHistoryFrom(t, dir, statusTestNow, codexOnly); got.Unknown["codex"] || len(got.Records) != 0 {
		t.Fatalf("history within the budget = %+v", got)
	}
}

func TestStatusCoverageReadsScopedHookObservation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "trace-2026-11-16.jsonl")
	rows := `{"ts":"2026-11-16T11:00:00Z","provider":"codex","session_id":"s","stage":"hook.in","outcome":"ok"}` + "\n" +
		`{"ts":"2026-11-16T11:00:01Z","provider":"codex","session_id":"s","session_ref":"sref1_abc","stage":"activity.observed","outcome":"received"}` + "\n"
	if err := os.WriteFile(path, []byte(rows), 0600); err != nil {
		t.Fatal(err)
	}
	if got := statusHistoryFrom(t, dir, statusTestNow, codexOnly); got.Unknown["codex"] || got.Records["codex"].SessionRef != "sref1_abc" {
		t.Fatalf("scoped hook = %+v", got)
	}
}

func TestStatusCoverageHistoryBoundsAndLegacyRows(t *testing.T) {
	for _, tc := range []struct {
		name, content string
		unknown       bool
	}{
		{"old hook without outcome", `{"ts":"2026-11-16T11:00:00Z","provider":"codex","stage":"hook.in"}`, false},
		{"failed parse", `{"ts":"2026-11-16T11:00:00Z","provider":"codex","stage":"hook.in","outcome":"parse_error"}`, false},
		// Neither is a record the store holds, so neither can be an
		// observation; the budget counts observation headers, not bodies.
		{"blank line", strings.Repeat(" ", 2<<20+1), false},
		{"bodies only", strings.Repeat(`{"detail":"`+strings.Repeat("x", 1024)+`"}`+"\n", (32<<20)/1024+1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "trace-2026-11-16.jsonl"), []byte(tc.content+"\n"), 0600); err != nil {
				t.Fatal(err)
			}
			got := statusHistoryFrom(t, dir, statusTestNow, codexOnly)
			if got.Unknown["codex"] != tc.unknown || len(got.Records) != 0 {
				t.Fatalf("history = %+v", got)
			}
		})
	}
}

func TestStatusCoverageMalformedRegistrationIsUnknown(t *testing.T) {
	isolateHome(t)
	now := time.Now()
	path := hookFile("claude-code")
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(`{"hooks": broken`), 0600); err != nil {
		t.Fatal(err)
	}
	history := statusHookHistory{Records: map[string]statusHookRecord{"claude-code": {TS: now.Add(-time.Minute)}}}
	for _, governed := range []bool{true, false} {
		got := projectStatusCoverage(statusTool{Provider: "claude-code", Governed: governed}, now, 7, history, nil)
		if got.Hooks.State != "unknown" {
			t.Fatalf("unreadable registration = %+v", got.Hooks)
		}
	}
}

func TestStatusCaptureBrokenManagedConfigIsUnknown(t *testing.T) {
	_, _ = runStandaloneInit(t, "codex")
	path := filepath.Join(t.TempDir(), "managed.json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv(devconfig.EnvManagedConfig, path)
	if got := projectStatusCapture(statusTool{Provider: "codex", Selected: true}); got.State != "unknown" {
		t.Fatalf("capture = %+v", got)
	}
}

// These documents come from the real status command and are shared with
// desktop validators. Only executable paths vary across test machines.
func TestStatusCoverageJSONGoldens(t *testing.T) {
	previousPAC := systemPACSupportedFn
	systemPACSupportedFn = func() bool { return true }
	t.Cleanup(func() { systemPACSupportedFn = previousPAC })
	cleanStatusRelayFixture(t, healthyStandalone(t))
	dir := evidenceTrace(t)
	path := hookFile("claude-code")
	changed := statusNow().Add(-time.Hour)
	if err := os.Chtimes(path, changed, changed); err != nil {
		t.Fatal(err)
	}
	golden := func(name string) {
		t.Helper()
		doc := statusDoc(t)
		doc["cli_path"] = "<cli>"
		if doc["hook_cli_path"] != "" {
			doc["hook_cli_path"] = "<hook-cli>"
		}
		// The store's size on disk depends on SQLite's page use, not on
		// what status says about it. It stays a number: the desktop's
		// validators read these documents.
		if r, ok := doc["retention"].(map[string]any); ok && r["store_bytes"] != nil {
			r["store_bytes"] = 1 << 20
		}
		raw, err := json.MarshalIndent(doc, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		// The administrator-owned files live under the test's own root, at a
		// place that differs by system.
		for _, tool := range []string{"claude-code", "codex"} {
			raw = []byte(strings.ReplaceAll(string(raw), devconfig.ManagedHooksFileHere(tool).Path, "<"+tool+"-managed-file>"))
		}
		todayGolden(t, "status/"+name+".json.golden", string(raw)+"\n")
	}
	golden("pending")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	tracePath := filepath.Join(dir, "trace-2026-11-09.jsonl")
	row := `{"ts":"2026-11-09T17:30:00Z","provider":"claude-code","session_id":"coverage-session","stage":"hook.in","outcome":"ok"}`
	if err := os.WriteFile(tracePath, []byte(row+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	golden("observed")
	if err := os.WriteFile(path, []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	golden("interrupted")
	// A read that runs out of its budget before settling a provider claims
	// nothing about it: the trace walk status reads through while the
	// observation index is backfilled. (A corrupt trace line never reaches the
	// store, so it cannot make coverage unknown.)
	forceStatusHookScan(t)
	prev := statusHistoryBytes
	statusHistoryBytes = 1
	t.Cleanup(func() { statusHistoryBytes = prev })
	golden("unknown")
}

var codexOnly = map[string]time.Time{"codex": {}}

var statusTestNow = time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)

func statusTraceLine(ts, provider, stage, outcome string) string {
	return `{"ts":"` + ts + `","pid":1,"proc":"hook","provider":"` + provider + `","session_id":"s","stage":"` + stage + `","outcome":"` + outcome + `"}` + "\n"
}

// writeBusyTrace writes a day's trace larger than the read budget: a Codex
// observation first, then model-call records, then a Claude Code observation.
func writeBusyTrace(t *testing.T, dir string, fillerTS string) {
	t.Helper()
	var b strings.Builder
	b.WriteString(statusTraceLine("2026-11-16T10:00:00Z", "codex", "hook.in", "ok"))
	filler := `{"ts":"` + fillerTS + `","pid":1,"proc":"relay","provider":"claude-code","stage":"model.call","detail":{"body":"` + strings.Repeat("x", 64<<10) + `"}}` + "\n"
	for b.Len() < statusHistoryBytes+(4<<20) {
		b.WriteString(filler)
	}
	b.WriteString(statusTraceLine("2026-11-16T11:59:00Z", "claude-code", "hook.in", "ok"))
	if err := os.WriteFile(filepath.Join(dir, "trace-2026-11-16.jsonl"), []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
}

// A busy day's trace holds far more model-call bodies than the read budget.
// The store reads only hook rows' headers, so the bodies cost nothing: the
// newest observation of each provider is found, however much lies between.
func TestStatusHookHistoryReadsPastTheBodies(t *testing.T) {
	dir := t.TempDir()
	writeBusyTrace(t, dir, "2026-11-16T11:00:00Z")
	got := statusHistoryFrom(t, dir, statusTestNow, map[string]time.Time{"claude-code": {}, "codex": {}})
	if got.Unknown["claude-code"] || got.Records["claude-code"].TS.Format(time.RFC3339) != "2026-11-16T11:59:00Z" {
		t.Fatalf("claude-code: unknown=%v record=%+v, want the newest observation", got.Unknown["claude-code"], got.Records["claude-code"])
	}
	if got.Unknown["codex"] || got.Records["codex"].TS.Format(time.RFC3339) != "2026-11-16T10:00:00Z" {
		t.Fatalf("codex: unknown=%v record=%+v, want its observation behind the bodies", got.Unknown["codex"], got.Records["codex"])
	}
}

// Once the read is past a provider's hook registration, an older observation
// cannot show that registration running, so the provider is settled with no
// observation (pending) instead of read back through the whole budget.
func TestStatusHookHistorySettlesAProviderPastItsRegistration(t *testing.T) {
	dir := t.TempDir()
	writeBusyTrace(t, dir, "2026-11-16T10:30:00Z")
	registered := time.Date(2026, 11, 16, 11, 0, 0, 0, time.UTC)
	got := statusHistoryFrom(t, dir, statusTestNow, map[string]time.Time{"claude-code": {}, "codex": registered})
	if len(got.Unknown) != 0 {
		t.Fatalf("unknown = %v, want every provider settled", got.Unknown)
	}
	if _, found := got.Records["codex"]; found {
		t.Fatalf("codex = %+v, want no observation after its registration", got.Records["codex"])
	}

	// An older day's file is skipped entirely once the registration is newer.
	older := t.TempDir()
	if err := os.WriteFile(filepath.Join(older, "trace-2026-11-15.jsonl"), []byte(`{"stage":"hook.in",broken`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := statusHistoryFrom(t, older, statusTestNow, map[string]time.Time{"codex": registered}); len(got.Unknown) != 0 || len(got.Records) != 0 {
		t.Fatalf("history = %+v, want the older day left unread", got)
	}
}

// A hook appending while status reads leaves an unterminated last line. That
// is a write in progress, not corruption.
func TestStatusHookHistoryIgnoresALineStillBeingWritten(t *testing.T) {
	dir := t.TempDir()
	content := statusTraceLine("2026-11-16T11:00:00Z", "codex", "hook.in", "ok") + `{"ts":"2026-11-16T11:00:01Z","pid":1,"provider":"codex","stage":"hook.in","detail":{"stdin":"par`
	if err := os.WriteFile(filepath.Join(dir, "trace-2026-11-16.jsonl"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	if got := statusHistoryFrom(t, dir, statusTestNow, codexOnly); got.Unknown["codex"] || got.Records["codex"].TS.Format(time.RFC3339) != "2026-11-16T11:00:00Z" {
		t.Fatalf("history = %+v", got)
	}
}

// A corrupt line never reaches the store, so it hides no provider's
// observation, older or newer.
func TestStatusHookHistoryCorruptLineHidesNothing(t *testing.T) {
	dir := t.TempDir()
	content := statusTraceLine("2026-11-16T10:00:00Z", "codex", "hook.in", "ok") +
		`{"stage":"hook.in",broken` + "\n" +
		statusTraceLine("2026-11-16T11:00:00Z", "claude-code", "activity.observed", "received")
	if err := os.WriteFile(filepath.Join(dir, "trace-2026-11-16.jsonl"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	got := statusHistoryFrom(t, dir, statusTestNow, map[string]time.Time{"claude-code": {}, "codex": {}})
	if got.Unknown["claude-code"] || got.Records["claude-code"].Stage != "activity.observed" ||
		got.Unknown["codex"] || got.Records["codex"].TS.Format(time.RFC3339) != "2026-11-16T10:00:00Z" {
		t.Fatalf("history = %+v", got)
	}
}

// A hook's stdin can make its line megabytes long. The fields before detail
// decide it, and the store reads the header without the body: an oversized
// observation counts, an oversized model call is skipped, and a line with no
// header is no record at all.
func TestStatusHookHistoryOversizedLines(t *testing.T) {
	big := `,"detail":{"stdin":"` + strings.Repeat("x", 2<<20) + `"}}`
	for _, tc := range []struct {
		name, line, want string
		unknown          bool
	}{
		{"observation", `{"ts":"2026-11-16T11:00:00Z","pid":1,"provider":"codex","stage":"hook.in","outcome":"ok"` + big, "2026-11-16T11:00:00Z", false},
		{"model call", `{"ts":"2026-11-16T11:00:00Z","pid":1,"provider":"codex","stage":"model.call","outcome":"ok"` + big, "2026-11-16T10:00:00Z", false},
		{"no header", strings.Repeat("x", 2<<20+1), "2026-11-16T10:00:00Z", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			content := statusTraceLine("2026-11-16T10:00:00Z", "codex", "hook.in", "ok") + tc.line + "\n"
			if err := os.WriteFile(filepath.Join(dir, "trace-2026-11-16.jsonl"), []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			got := statusHistoryFrom(t, dir, statusTestNow, codexOnly)
			if got.Unknown["codex"] != tc.unknown {
				t.Fatalf("unknown = %v, want %v", got.Unknown["codex"], tc.unknown)
			}
			if !tc.unknown && got.Records["codex"].TS.Format(time.RFC3339) != tc.want {
				t.Fatalf("codex = %+v, want the observation at %s", got.Records["codex"], tc.want)
			}
		})
	}
}

// Archived days are gzip and read from their start; the newest observation in
// the file wins, and a newer plain file still takes precedence.
func TestStatusHookHistoryReadsArchivedDays(t *testing.T) {
	dir := t.TempDir()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	_, _ = gz.Write([]byte(statusTraceLine("2026-11-14T09:00:00Z", "codex", "hook.in", "ok") + statusTraceLine("2026-11-14T10:00:00Z", "codex", "hook.in", "ok")))
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "trace-2026-11-14.jsonl.gz"), buf.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "trace-2026-11-16.jsonl"), []byte(statusTraceLine("2026-11-16T10:00:00Z", "claude-code", "hook.in", "ok")), 0600); err != nil {
		t.Fatal(err)
	}
	got := statusHistoryFrom(t, dir, statusTestNow, map[string]time.Time{"claude-code": {}, "codex": {}})
	if len(got.Unknown) != 0 || got.Records["codex"].TS.Format(time.RFC3339) != "2026-11-14T10:00:00Z" || got.Records["claude-code"].TS.IsZero() {
		t.Fatalf("history = %+v", got)
	}
}

// A busy agent writes hook records while status runs. A record after the
// snapshot's now is not counted, so the agent shows its last observation
// instead of a "future" record that would make it unknown.
func TestStatusHookHistoryIgnoresRecordsWrittenDuringTheRead(t *testing.T) {
	dir := t.TempDir()
	content := statusTraceLine("2026-11-16T23:59:00Z", "claude-code", "hook.in", "ok") +
		statusTraceLine("2026-11-17T00:00:01Z", "claude-code", "hook.in", "ok")
	if err := os.WriteFile(filepath.Join(dir, "trace-2026-11-16.jsonl"), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	got := statusHistoryFrom(t, dir, statusTestNow, map[string]time.Time{"claude-code": {}})
	if got.Unknown["claude-code"] || got.Records["claude-code"].TS.Format(time.RFC3339) != "2026-11-16T23:59:00Z" {
		t.Fatalf("history = %+v, want the observation before now", got)
	}
}
