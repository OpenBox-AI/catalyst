package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig/approvalsigtest"
	"github.com/openbox-ai/openbox-shift-left/internal/cli/corpusfixture"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// Strings a developer typed or a tool wrote, seeded into the answers the
// report reads; none may reach the report or the export.
const (
	checksPromptSentinel = "SENTINEL_PROMPT"
	checksFileSentinel   = "SENTINEL_FILE"
	checksProjectRoot    = "/work/fixture-repo"
)

// checksSeed writes a week's answers and check verdicts into an isolated
// home's trace, through the same calls the hooks make. The lasting answers
// are the ones the developer confirmed out of band.
func checksSeed(t *testing.T) {
	t.Helper()
	approvalsigtest.Confirmed(t, false)
	dir := t.TempDir()
	t.Setenv(trace.EnvDir, dir)
	at := todayNow.Add(-2 * time.Hour)
	w := &trace.Writer{Dir: dir, Proc: "hook", Now: func() time.Time {
		at = at.Add(time.Minute)
		return at
	}}
	t.Cleanup(trace.SetDefault(w))

	state := func(sid string) constraints.State {
		return constraints.State{Tool: "claude-code", SessionID: sid, ProjectRoot: checksProjectRoot}
	}
	outside := constraints.DriftResult{ActionKey: "k-auth", Signals: []constraints.DriftSignal{
		{Kind: constraints.SignalOutsideArea, Path: checksProjectRoot + "/src/api/auth.ts", Dir: "src/api"}}}
	// Five answers to outside_area, one of them wrong: exactly the flag line.
	for i, form := range []string{constraints.DriftAckWrong, constraints.DriftAckOnce, constraints.DriftAckOnce,
		constraints.DriftAckException, constraints.DriftAckDecline} {
		s := state("sess-drift-" + string(rune('a'+i)))
		constraints.ApplyDriftAck(&s, form, checksPromptSentinel+" the api client is part of the task", outside)
	}
	// An action drift could not check, answered once.
	s := state("sess-drift-f")
	constraints.ApplyDriftAck(&s, constraints.DriftAckOnce, "", constraints.DriftResult{ActionKey: "k-mv", Unavailable: true})
	// The reuse question, marked wrong.
	s = state("sess-reuse")
	s.Judged = &constraints.JudgedState{Pending: &constraints.PendingFinding{ID: "F-1", ConstraintUID: constraints.ReuseUID,
		Result: constraints.ResultViolation, Attempt: "a1",
		Matches: []constraints.PendingMatch{{Path: checksProjectRoot + "/src/components/NewButton.tsx", Fingerprint: "fp",
			Match: checksFileSentinel + " export function NewButton"}}}}
	constraints.ApplyReuseAck(&s, constraints.ReuseAckWrong, checksPromptSentinel+" it is a different button")
	// A safety block allowed once.
	constraints.EmitCheckLabel(constraints.CheckLabel{Provider: "claude-code", SessionID: "sess-safety",
		Check: constraints.LabelCheckSafety, Rule: "dangerous_commands/remote-script-pipe", Tool: "Bash",
		Answer: constraints.AnswerAllowOnce, Grade: "proven"})

	gate := func(outcome string, detail map[string]any) {
		detail["source"], detail["kind"] = "local", "drift_judged"
		trace.Emit(trace.Record{SessionID: "sess-drift-a", Stage: trace.StageGateVerdict, Outcome: outcome, Detail: detail})
	}
	for range 6 {
		gate("local_deny", map[string]any{"drift_signals": []string{constraints.SignalOutsideArea}, "drift_unavailable": false})
	}
	gate("local_pass", map[string]any{"drift_signals": []string{constraints.SignalOutsideArea}, "drift_unavailable": false})
	gate("local_deny", map[string]any{"drift_signals": []string{}, "drift_unavailable": true,
		"judged": map[string]any{"result": constraints.ResultViolation}})
	finding := func(rule, grade, action string) {
		trace.Emit(trace.Record{SessionID: "sess-safety", Stage: "safety.finding", Outcome: "blocked",
			Detail: map[string]any{"source": "safety", "check": "dangerous_commands", "rule_id": rule, "grade": grade, "action": action}})
	}
	finding("dangerous_commands/remote-script-pipe", "proven", "block")
	finding("dangerous_commands/remote-script-pipe", "proven", "block")
	finding("dangerous_commands/remote-script-pipe", "proven", "note") // watched: not fired
	finding("ATR-2026-00042", "inferred", "note")                      // a note never fires
	// A Catalyst hold called wrong in the agent's chat: its own column only.
	constraints.EmitCatalystWrongLabels("claude-code", "sess-chat", constraints.CatalystWrongResolution{Tool: "Bash",
		Held:  []constraints.CatalystHeldCheck{{Check: "repo", Rule: "R-chat"}},
		Wrong: constraints.CatalystWrong{IDs: []string{"0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e"}}})
	// Catalyst calls with known quiet, noted, held and undecided counts.
	activitySeed(t, todayNow.Add(-90*time.Minute))
	// Older than the window: not counted.
	w.Now = func() time.Time { return todayNow.AddDate(0, 0, -9) }
	constraints.EmitCheckLabel(constraints.CheckLabel{Check: constraints.LabelCheckDrift, Rule: constraints.SignalOutsideArea,
		Answer: constraints.DriftAckWrong, Grade: "proven"})
}

func checksRun(t *testing.T, home string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := checksMain(append([]string{"report"}, args...), &out, &errb, todayNow)
	return code, strings.ReplaceAll(out.String(), home, "~/.openbox"), errb.String()
}

func TestChecksReportJSONGolden(t *testing.T) {
	home := todayHome(t)
	checksSeed(t)
	code, out, errOut := checksRun(t, home, "--json")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	todayGolden(t, "checks/report.json.golden", out)
}

func TestChecksReportTextGolden(t *testing.T) {
	home := todayHome(t)
	checksSeed(t)
	code, out, errOut := checksRun(t, home)
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	todayGolden(t, "checks/report.golden", out)
}

func TestChecksReportEmptyWindow(t *testing.T) {
	home := todayHome(t)
	t.Setenv(trace.EnvDir, t.TempDir())
	code, out, errOut := checksRun(t, home)
	if code != exitOK || !strings.Contains(out, "No check fired and nothing was answered") {
		t.Fatalf("exit %d; stdout=%s stderr=%s", code, out, errOut)
	}
}

func TestChecksReportJoinsOccurrencesOnce(t *testing.T) {
	home := todayHome(t)
	dir := t.TempDir()
	t.Setenv(trace.EnvDir, dir)
	at := todayNow.Add(-time.Hour)
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir, Proc: "hook", Now: func() time.Time { return at }}))
	o := constraints.CheckOccurrence{ID: constraints.NewCheckOccurrenceID(), Provider: "codex", SessionID: "s-1",
		Check: constraints.LabelCheckSafety, Rule: "fixture/rule", Action: "block", Grade: "proven",
		Stage: "pre_tool", Coverage: "complete", BuildVersion: "fixture-build", RuleVersion: "fixture-rules"}
	constraints.EmitCheckOccurrence(o)
	constraints.EmitCheckOccurrence(o)
	sibling := o
	sibling.Rule = "fixture/other"
	constraints.EmitCheckOccurrence(sibling)
	n := o
	n.ID, n.Action, n.Coverage = constraints.NewCheckOccurrenceID(), "", "pending"
	constraints.EmitCheckOccurrence(n)
	label := constraints.CheckLabel{OccurrenceID: o.ID, Provider: o.Provider, SessionID: o.SessionID, Check: o.Check,
		Rule: o.Rule, Answer: constraints.AnswerAllowOnce}
	constraints.EmitCheckLabel(label)
	constraints.EmitCheckLabel(label)
	label.OccurrenceID = ""
	constraints.EmitCheckLabel(label)
	label.OccurrenceID = constraints.NewCheckOccurrenceID()
	constraints.EmitCheckLabel(label)
	code, out, errOut := checksRun(t, home, "--json")
	if code != exitOK {
		t.Fatalf("report exit %d: %s", code, errOut)
	}
	var rep checksReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	e := rep.Evidence
	if e == nil || e.Version != 2 || e.EmittedEvents != 1 || e.EmittedOutcomes != 2 || e.InternalObservations != 1 ||
		e.JoinedFeedback != 1 || e.LegacyFeedback != 1 || e.UnmatchedFeedback != 1 || len(e.Breakdown) != 3 {
		t.Fatalf("correlated evidence = %+v", e)
	}
	for _, row := range e.Breakdown {
		if row.Count != 1 || row.BuildVersion != o.BuildVersion || row.RuleVersion != o.RuleVersion ||
			(row.Action == "block" && row.Rule == o.Rule && row.Unclear != 1) ||
			((row.Action == "" || row.Rule != o.Rule) && row.Unclear != 0) {
			t.Errorf("unexpected evidence row %+v", row)
		}
	}
	if strings.Contains(out, o.ID) || strings.Contains(out, o.SessionID) {
		t.Fatal("report exposed an occurrence or session identifier")
	}
}

func TestChecksReportNoLabelStillCountsEmitted(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir, Proc: "hook", Now: func() time.Time { return now }}))
	constraints.EmitCheckOccurrence(constraints.CheckOccurrence{ID: constraints.NewCheckOccurrenceID(),
		Check: constraints.LabelCheckSafety, Rule: "fixture/rule", Action: "note", Grade: "inferred",
		Coverage: "complete", Stage: "post_tool"})
	recs, _, err := trace.Read(dir, nil)
	if err != nil {
		t.Fatal(err)
	}
	rep := buildChecksReport(recs, now, "fixture")
	if e := rep.Evidence; e == nil || e.EmittedOutcomes != 1 || e.JoinedFeedback != 0 || e.InternalObservations != 0 {
		t.Fatalf("unanswered evidence = %+v", e)
	}
}

// TestChecksReportCountsTheAnswerUnderItsSignal reads the one row the drift
// answers made and checks the flag rule's boundary: 1 wrong in 5 is 20%.
func TestChecksReportCountsTheAnswerUnderItsSignal(t *testing.T) {
	home := todayHome(t)
	checksSeed(t)
	code, out, errOut := checksRun(t, home, "--json")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	var rep checksReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	var got *checksRow
	for i, r := range rep.Rows {
		if r.Check == constraints.LabelCheckDrift && r.Rule == constraints.SignalOutsideArea && r.Grade == "proven" {
			got = &rep.Rows[i]
		}
	}
	want := checksRow{Check: "drift", Rule: "outside_area", Grade: "proven", Fired: 6, Answers: 5, Wrong: 1, Allowed: 3, Real: 1,
		Flagged: true, Meaning: checksFlagMeaning["proven"]}
	if got == nil || *got != want {
		t.Fatalf("outside_area row = %+v, want %+v", got, want)
	}
}

func TestChecksReportExportWritesSanitisedRows(t *testing.T) {
	home := todayHome(t)
	checksSeed(t)
	path := filepath.Join(t.TempDir(), "labels.jsonl")
	code, out, errOut := checksRun(t, home, "--export-corpus", path)
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "Wrote 8 rows to "+path) {
		t.Fatalf("report did not name the export: %s", out)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("export mode = %v, want 0600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	n := 0
	for sc.Scan() {
		n++
		line := sc.Bytes()
		if v := corpusfixture.Scan(line); len(v) > 0 {
			t.Fatalf("exported row %d fails the fixture scan (%v): %s", n, v, line)
		}
		var row labelCorpusRow
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&row); err != nil {
			t.Fatalf("exported row %d: %v", n, err)
		}
		if row.Source != "answer" || row.Replay != labelReplayNeedsInput || !row.Fired || constraints.LabelFor(strings.TrimPrefix(row.LabelNote, "developer answered ")) != row.Label {
			t.Fatalf("exported row %d = %+v", n, row)
		}
	}
	if n != 8 {
		t.Fatalf("exported %d rows, want 8", n)
	}
	todayGolden(t, "checks/export.jsonl.golden", string(raw))

	// The export never overwrites: the named file may be the corpus itself.
	if code, _, errOut := checksRun(t, home, "--export-corpus", path); code != exitError || !strings.Contains(errOut, "already exists") {
		t.Fatalf("second export: exit %d, stderr=%s", code, errOut)
	}
}

// TestChecksReportCarriesNoContent is the privacy sentinel: the reply words
// and the matched file text the seeded answers were given, and the project
// root they ran in, appear in neither the report nor the export.
func TestChecksReportCarriesNoContent(t *testing.T) {
	home := todayHome(t)
	checksSeed(t)
	path := filepath.Join(t.TempDir(), "labels.jsonl")
	var outputs []string
	for _, args := range [][]string{nil, {"--json"}, {"--export-corpus", path}} {
		code, out, errOut := checksRun(t, home, args...)
		if code != exitOK {
			t.Fatalf("%v: exit %d; stderr=%s", args, code, errOut)
		}
		outputs = append(outputs, out, errOut)
	}
	exported, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	outputs = append(outputs, string(exported))
	for _, o := range outputs {
		for _, s := range []string{checksPromptSentinel, checksFileSentinel, "the api client", "different button", checksProjectRoot} {
			if strings.Contains(o, s) {
				t.Fatalf("%q reached the report or export:\n%s", s, o)
			}
		}
	}
}

func TestChecksReportRejectsBadArguments(t *testing.T) {
	home := todayHome(t)
	for _, args := range [][]string{{"--since", "soon"}, {"--since", "2027-01-01"}, {"--since", "2024-01-01"}, {"extra"}} {
		if code, _, errOut := checksRun(t, home, args...); code != exitUsage {
			t.Errorf("%v: exit %d, want %d; stderr=%s", args, code, exitUsage, errOut)
		}
	}
	var out, errb bytes.Buffer
	if code := checksMain(nil, &out, &errb, todayNow); code != exitUsage || !strings.Contains(errb.String(), checksUsage) {
		t.Fatalf("bare checks: exit %d, stderr=%s", code, errb.String())
	}
}

func TestChecksReportSinceDate(t *testing.T) {
	home := todayHome(t)
	checksSeed(t)
	code, out, errOut := checksRun(t, home, "--since", todayNow.Format(time.DateOnly), "--json")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	var rep checksReport
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatal(err)
	}
	if !rep.Since.Equal(time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC)) || len(rep.Rows) == 0 {
		t.Fatalf("since = %v, rows = %d", rep.Since, len(rep.Rows))
	}
}

func TestChecksVerbIsDispatched(t *testing.T) {
	home := todayHome(t)
	t.Setenv(trace.EnvDir, t.TempDir())
	var out, errb bytes.Buffer
	a := &app{stdout: &out, stderr: &errb}
	if code := a.dispatch([]string{"checks", "report"}); code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errb.String())
	}
	if !strings.Contains(strings.ReplaceAll(out.String(), home, ""), "Check answers") {
		t.Fatalf("stdout = %s", out.String())
	}
}
