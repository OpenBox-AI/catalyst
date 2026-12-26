package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/sink"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// todayNow is the fixed clock the review-surface goldens are cut at.
var todayNow = time.Date(2026, 11, 9, 15, 4, 0, 0, time.UTC)

// todaySeedFinding describes one finding to seed.
type todaySeedFinding struct {
	ref, rule, category, severity, mode, outcome, tool, path, invocation string
	at                                                                   time.Time
}

// todaySeed writes findings through the local sink, as the hook does, and
// returns the records written.
func todaySeed(t *testing.T, home string, fs ...todaySeedFinding) []store.Record {
	t.Helper()
	var out []store.Record
	for _, f := range fs {
		sum := sha256.Sum256([]byte(f.ref + f.rule + f.path + f.at.String()))
		fp := hex.EncodeToString(sum[:])
		req := fp[:16]
		mode := f.mode
		if mode == "" {
			mode = "enforce"
		}
		safety := map[string]any{
			"finding_id": store.FindingID(f.ref, "hook", f.rule, fp, req), "rule_id": f.rule,
			"corpus_version": "builtin-1", "category": f.category, "severity": f.severity, "checkpoint": "tool_call",
			"mode": mode, "outcome": f.outcome, "truncated": false, "source": "hook",
			"fingerprint": fp, "key_id": "630dcd2966c43366",
		}
		if f.tool != "" {
			safety["tool"] = f.tool
		}
		if f.path != "" {
			safety["path"] = f.path
		}
		rec := store.Record{V: store.RecordVersion, TS: f.at, SessionRef: f.ref, Provider: "claude-code",
			RequestID: req, Safety: safety, DedupeKey: store.DedupeKey(f.ref, f.rule, fp), InvocationID: f.invocation}
		if err := (sink.Local{Dir: store.Dir(home)}).Record(context.Background(), f.ref, []store.Record{rec}); err != nil {
			t.Fatalf("seed finding %s: %v", f.rule, err)
		}
		out = append(out, rec)
	}
	return out
}

// todaySeedAcks writes the standalone acknowledgement store's file with
// the given acknowledgements.
func todaySeedAcks(t *testing.T, home string, acks ...localcore.Acknowledgement) {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"version": 1, "acknowledgements": acks})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "standalone", "acks.json")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

// todaySeedEnforcements appends records to the enforcement sink, as the
// hook's gate does.
func todaySeedEnforcements(t *testing.T, recs ...hookflow.EnforcementRecord) {
	t.Helper()
	for _, r := range recs {
		line, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if err := hookflow.AppendJSONL(hookflow.DefaultEnforcementPath(), line); err != nil {
			t.Fatal(err)
		}
	}
}

// todaySeedReport records the developer's report on a finding, as
// `openbox safety report` does.
func todaySeedReport(t *testing.T, home string, rec store.Record, outcome string, at time.Time) {
	t.Helper()
	rep := rec
	rep.TS = at
	rep.Safety = map[string]any{}
	for k, v := range rec.Safety {
		rep.Safety[k] = v
	}
	rep.Safety["outcome"] = outcome
	if err := (sink.Local{Dir: store.Dir(home)}).Record(context.Background(), rec.SessionRef, []store.Record{rep}); err != nil {
		t.Fatalf("seed report: %v", err)
	}
}

// todayTestdata is the package's testdata directory, resolved before any
// fixture moves the working directory.
var todayTestdata = func() string {
	wd, err := os.Getwd()
	if err != nil {
		panic(err)
	}
	return filepath.Join(wd, "testdata")
}()

// todayGolden compares got with testdata/<name>; OPENBOX_UPDATE_GOLDENS=1
// rewrites the file instead.
func todayGolden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join(todayTestdata, filepath.FromSlash(name))
	if os.Getenv("OPENBOX_UPDATE_GOLDENS") == "1" {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read golden (run with OPENBOX_UPDATE_GOLDENS=1 to create it): %v", err)
	}
	if got != string(want) {
		t.Fatalf("output differs from %s\n--- got ---\n%s\n--- want ---\n%s", path, got, want)
	}
}

// todayHome isolates the home in standalone mode.
func todayHome(t *testing.T) string {
	t.Helper()
	home := isolateHome(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeStandalone)
	return home
}

func todayRun(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := todayMain(args, &out, &errb, todayNow)
	return code, out.String(), errb.String()
}

func todayBusyDay(t *testing.T, home string) {
	t.Helper()
	at := func(h, m int) time.Time { return time.Date(2026, 11, 9, h, m, 0, 0, time.UTC) }
	rfc := func(t time.Time) string { return t.Format(time.RFC3339Nano) }
	todaySeedEnforcements(t,
		// Yesterday's rule block is not today's.
		hookflow.EnforcementRecord{SessionID: "sess-old", ToolKind: "Write", Verdict: "BLOCK", Timestamp: rfc(time.Date(2026, 11, 8, 22, 0, 0, 0, time.UTC)),
			Findings: []hookflow.EnforcementFinding{{FindingID: "f-old", Label: "no-backend", Result: "violation", Path: "example-backend/old.ts"}}},
		hookflow.EnforcementRecord{SessionID: "sess-1", ToolKind: "Read", Verdict: "ALLOW", Timestamp: rfc(at(9, 0))},
		// Answered: listed under Acknowledged, not as a block.
		hookflow.EnforcementRecord{SessionID: "sess-1", ToolKind: "Write", Verdict: "REQUIRE_APPROVAL", Timestamp: rfc(at(13, 59)),
			Findings: []hookflow.EnforcementFinding{{FindingID: "f-answered", Label: "no-backend", Result: "violation", Path: "example-backend/src/client.ts"}}},
		hookflow.EnforcementRecord{SessionID: "sess-2", ToolKind: "Write", Verdict: "BLOCK", Timestamp: rfc(at(14, 30)),
			Findings: []hookflow.EnforcementFinding{{FindingID: "f-block", Label: "no-deploy-dir", Result: "violation", Path: "deploy/prod.yaml"}}},
		hookflow.EnforcementRecord{SessionID: "sess-1", ToolKind: "Edit", Verdict: "REQUIRE_APPROVAL", Timestamp: rfc(at(14, 40)),
			Findings: []hookflow.EnforcementFinding{{FindingID: "f-open", Label: "no-backend", Result: "violation", Path: "example-backend/src/auth.ts"}}},
	)
	recs := todaySeed(t, home,
		// Yesterday's block is not today's.
		todaySeedFinding{ref: "sess-old", rule: "dangerous_commands/curl-pipe-shell", category: "excessive-autonomy",
			severity: "high", outcome: "blocked", tool: "Bash", at: time.Date(2026, 11, 8, 23, 59, 0, 0, time.UTC)},
		todaySeedFinding{ref: "sess-1", rule: "secret_in_tool_call/aws-access-key", category: "context-exfiltration",
			severity: "critical", outcome: "blocked", tool: "Write", path: "config/settings.py", at: at(9, 12)},
		todaySeedFinding{ref: "sess-1", rule: "dangerous_commands/curl-pipe-shell", category: "excessive-autonomy",
			severity: "high", outcome: "allowed_once", tool: "Bash", at: at(10, 30)},
		todaySeedFinding{ref: "sess-1", rule: "sensitive_files/dotenv", category: "context-exfiltration",
			severity: "medium", mode: "monitor", outcome: "watched", tool: "Read", path: ".env", at: at(11, 2)},
		todaySeedFinding{ref: "sess-2", rule: "personal_data/email", category: "context-exfiltration",
			severity: "low", mode: "monitor", outcome: "watched", tool: "Write", path: "docs/team.md", at: at(12, 40)},
		todaySeedFinding{ref: "sess-2", rule: "privilege_escalation/sudo", category: "privilege-escalation",
			severity: "high", mode: "monitor", outcome: "watched", tool: "Bash", at: at(13, 5)},
	)
	// The developer reported today's AWS key block as a real attack.
	todaySeedReport(t, home, recs[1], outcomeReportedRealAttack, at(9, 30))
	todaySeedAcks(t, home,
		localcore.Acknowledgement{AcknowledgementID: "a-0", Label: "no-backend", Type: "exception",
			Reason: "yesterday", At: time.Date(2026, 11, 8, 18, 0, 0, 0, time.UTC)},
		localcore.Acknowledgement{AcknowledgementID: "a-1", FindingID: "f-answered", Label: "no-backend", Type: "exception",
			Reason: "the generated client is rebuilt by make gen", At: at(14, 1)},
	)
}

func TestTodayEmptyDayGolden(t *testing.T) {
	todayHome(t)
	code, out, errOut := todayRun(t)
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	todayGolden(t, "today/empty.golden", out)
}

func TestTodayBusyDayGolden(t *testing.T) {
	home := todayHome(t)
	todayBusyDay(t, home)
	code, out, errOut := todayRun(t)
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	todayGolden(t, "today/busy.golden", out)
}

func TestTodayBusyDayJSONGolden(t *testing.T) {
	home := todayHome(t)
	todayBusyDay(t, home)
	code, out, errOut := todayRun(t, "--json")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatalf("--json is not JSON: %v\n%s", err, out)
	}
	todayGolden(t, "today/busy.json.golden", out)
}

func TestTodayShowsAFailedRuleFile(t *testing.T) {
	home := todayHome(t)
	path := filepath.Join(home, localcore.UserRuleFile)
	if err := os.WriteFile(path, []byte("version: 3\nrules: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, _ := todayRun(t)
	if code != exitOK {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(out, "rules: FAILED ("+path+")") {
		t.Fatalf("today does not show the failed rule file:\n%s", out)
	}
}

func TestTodayInCloudModeHasNoRulesLine(t *testing.T) {
	home := isolateHome(t)
	t.Setenv(devconfig.EnvMode, "")
	todayBusyDay(t, home)
	code, out, _ := todayRun(t)
	if code != exitOK {
		t.Fatalf("exit %d", code)
	}
	if strings.Contains(out, "rules:") || !strings.Contains(out, "Blocked (3)") {
		t.Fatalf("cloud today:\n%s", out)
	}
}

func TestTodayLeavesOutReportedOutcomes(t *testing.T) {
	home := todayHome(t)
	todaySeed(t, home, todaySeedFinding{ref: "sess-1", rule: "sensitive_files/dotenv", category: "context-exfiltration",
		severity: "medium", outcome: "reported_false_alarm", tool: "Read", path: ".env", at: todayNow.Add(-time.Hour)})
	_, out, _ := todayRun(t)
	if !strings.Contains(out, "Watched: none") || !strings.Contains(out, "Blocked: none") {
		t.Fatalf("a report counted as a finding:\n%s", out)
	}
}

func TestTodayRejectsArguments(t *testing.T) {
	todayHome(t)
	if code, _, _ := todayRun(t, "yesterday"); code != exitUsage {
		t.Fatalf("exit %d, want %d", code, exitUsage)
	}
}

func TestTodayVerbIsRegistered(t *testing.T) {
	if _, ok := lookupVerb("today"); !ok {
		t.Fatal("the today verb is not registered")
	}
}

// Pins the document a fresh cloud-mode machine prints, which carries no rules
// state; the desktop app's fixtures copy it so the app is tested against it.
func TestTodayCloudEmptyJSONGolden(t *testing.T) {
	isolateHome(t)
	t.Setenv(devconfig.EnvMode, "")
	code, out, errOut := todayRun(t, "--json")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	if strings.Contains(out, `"rules"`) {
		t.Fatalf("cloud today should carry no rules state: %s", out)
	}
	todayGolden(t, "today/cloud-empty.json.golden", out)
}
