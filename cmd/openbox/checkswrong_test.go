package main

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/earned"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

const checksWrongReason = "SENTINEL_REASON it is my own test file"

// wrongSeed traces issued outcomes through the same call the hooks make: a
// safety block, a drift question, a note, and an internal observation that
// issued nothing. It returns the ids by kind and a catalogue rule of a check
// that enforces by default.
func wrongSeed(t *testing.T, blocks int) (ids map[string]string, rule, checkID string, blockIDs []string) {
	t.Helper()
	dir := t.TempDir()
	t.Setenv(trace.EnvDir, dir)
	at := todayNow.Add(-2 * time.Hour)
	t.Cleanup(trace.SetDefault(&trace.Writer{Dir: dir, Proc: "hook", Now: func() time.Time {
		at = at.Add(time.Minute)
		return at
	}}))
	rule, checkID = "secret_in_tool_call/github_token", "secret_in_tool_call"
	emit := func(id, chk, r, action string) {
		constraints.EmitCheckOccurrence(constraints.CheckOccurrence{Provider: "claude-code", SessionID: "sess-1", SessionRef: "sref-1", ID: id,
			Check: chk, Rule: r, Action: action, Tool: "Bash", Grade: "proven", Stage: "pre_tool", Coverage: "complete", BuildVersion: "test", RuleVersion: "1"})
	}
	ids = map[string]string{"block": "0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a0a", "ask": "0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b0b",
		"note": "0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c0c", "internal": "0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d0d"}
	emit(ids["block"], constraints.LabelCheckSafety, rule, "block")
	emit(ids["ask"], constraints.LabelCheckDrift, constraints.SignalOutsideArea, "ask")
	emit(ids["note"], constraints.LabelCheckSafety, rule, "note")
	emit(ids["internal"], constraints.LabelCheckSafety, rule, "")
	for i := range blocks {
		id := strings.Repeat(string(rune('a'+i)), 32)
		emit(id, constraints.LabelCheckSafety, rule, "block")
		blockIDs = append(blockIDs, id)
	}
	return ids, rule, checkID, blockIDs
}

// demotableHome is a today home in Cloud mode under Lockdown: a measured
// demotion steps an enforce check back to monitor, and Recommended enforces
// nothing (Personal mode offers no Block at all).
func demotableHome(t *testing.T) string {
	t.Helper()
	home := todayHome(t)
	t.Setenv(devconfig.EnvMode, devconfig.ModeCloud)
	if err := settings.Save(store.Dir(home), settings.File{Version: settings.FileVersion, Preset: "lockdown"}); err != nil {
		t.Fatal(err)
	}
	return home
}

func wrongRun(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := checksMain(append([]string{"wrong"}, args...), &out, &errb, todayNow)
	return code, out.String(), errb.String()
}

// Every interruption type (a block, a question, a note) can be marked wrong,
// the label reaches the corpus export, and the reason stays on this machine.
func TestChecksWrongRecordsEveryInterruptionTypeIntoTheExport(t *testing.T) {
	home := todayHome(t)
	ids, rule, _, _ := wrongSeed(t, 0)
	for _, kind := range []string{"block", "ask", "note"} {
		code, out, errOut := wrongRun(t, ids[kind], "--reason", checksWrongReason)
		if code != exitOK || !strings.Contains(out, "marked wrong") {
			t.Fatalf("%s: exit %d, out=%q, stderr=%s", kind, code, out, errOut)
		}
	}
	path := filepath.Join(t.TempDir(), "labels.jsonl")
	code, out, errOut := checksRun(t, home, "--export-corpus", path)
	if code != exitOK {
		t.Fatalf("export: exit %d; stderr=%s", code, errOut)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	rows := strings.Split(strings.TrimSpace(string(raw)), "\n")
	if len(rows) != 3 {
		t.Fatalf("the export has %d rows, want 3:\n%s", len(rows), raw)
	}
	got := map[string]bool{}
	for _, line := range rows {
		var row struct{ Check, Rule, Label, Action, Tool string }
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			t.Fatal(err)
		}
		if row.Label != constraints.LabelFalse {
			t.Fatalf("a wrong answer was exported as %q: %s", row.Label, line)
		}
		if row.Tool != "Bash" {
			t.Fatalf("the export row lost the tool: %s", line)
		}
		got[row.Check+"|"+row.Rule+"|"+row.Action] = true
	}
	for _, want := range []string{"safety|" + rule + "|block", "drift|" + constraints.SignalOutsideArea + "|ask", "safety|" + rule + "|note"} {
		if !got[want] {
			t.Fatalf("the export lacks %s: %v", want, got)
		}
	}
	// The reason is on this machine only.
	if strings.Contains(string(raw), "SENTINEL_REASON") || strings.Contains(out, "SENTINEL_REASON") {
		t.Fatal("the reason reached the export or the report")
	}
	feedback, err := os.ReadFile(filepath.Join(store.Dir(home), safetyFeedbackFile))
	if err != nil || !strings.Contains(string(feedback), "SENTINEL_REASON") {
		t.Fatalf("the reason was not kept locally: %v", err)
	}
}

// Marking the same interruption twice records it once; an id the record does
// not hold, and an internal observation that issued nothing, are refused.
func TestChecksWrongIsRecordedOnceAndRefusesWhatWasNotIssued(t *testing.T) {
	todayHome(t)
	ids, _, _, _ := wrongSeed(t, 0)
	if code, _, errOut := wrongRun(t, ids["block"]); code != exitOK {
		t.Fatalf("first: exit %d; %s", code, errOut)
	}
	code, out, _ := wrongRun(t, ids["block"])
	if code != exitOK || !strings.Contains(out, "already marked wrong") {
		t.Fatalf("second: exit %d, out=%q", code, out)
	}
	for _, id := range []string{ids["internal"], "feedfeedfeedfeedfeedfeedfeedfeed"} {
		if code, _, errOut := wrongRun(t, id); code != exitError || !strings.Contains(errOut, "no interruption") {
			t.Fatalf("%s: exit %d; %s", id, code, errOut)
		}
	}
	if code, _, _ := wrongRun(t); code != exitUsage {
		t.Fatalf("no id: exit %d", code)
	}
	if code, _, _ := wrongRun(t, ids["ask"], "--reason", strings.Repeat("x", checksWrongMaxReason+1)); code != exitUsage {
		t.Fatalf("a long reason: exit %d", code)
	}
}

// Five blocks of a check marked wrong demote it, the answer that did says
// so, and the settings view shows the check as measured with the numbers.
func TestChecksWrongDemotesTheCheckAndShowsIt(t *testing.T) {
	home := demotableHome(t)
	_, rule, checkID, blockIDs := wrongSeed(t, earned.MinWrong)
	var last string
	for i, id := range blockIDs {
		code, out, errOut := wrongRun(t, id)
		if code != exitOK {
			t.Fatalf("%d: exit %d; %s", i, code, errOut)
		}
		last = out
		if (i < earned.MinWrong-1) == strings.Contains(out, "steps back to monitor") {
			t.Fatalf("answer %d: demotion text = %v:\n%s", i+1, !strings.Contains(out, "steps back"), out)
		}
	}
	if !strings.Contains(last, checkID) || !strings.Contains(last, "5 of 5 interruptions marked wrong") {
		t.Fatalf("the demotion does not say why:\n%s", last)
	}
	s, err := settings.ResolveAt(store.Dir(home), todayNow)
	if err != nil || s.Mode(checkID) != settings.Monitor || s.CheckSources[checkID] != settings.SourceMeasured {
		t.Fatalf("%s resolves to %s from %s (%v)", checkID, s.Mode(checkID), s.CheckSources[checkID], err)
	}
	var out, errb bytes.Buffer
	if code := safetySettingsMainAt([]string{"show"}, &out, &errb, todayNow); code != exitOK {
		t.Fatalf("safety show: %d %s", code, errb.String())
	}
	if !strings.Contains(out.String(), "measured") || !strings.Contains(out.String(), "steps back to monitor") {
		t.Fatalf("safety show does not show the change:\n%s", out.String())
	}
	// The change is a trace row too, never silent.
	mode, ok := false, false
	for _, rec := range readTraceForTest(t) {
		if rec.Stage == trace.StageCheckMode && rec.Outcome == earned.Demotion {
			mode = true
		}
		ok = ok || rec.Stage == trace.StageCheckLabel
	}
	if !mode || !ok {
		t.Fatalf("trace lacks the label (%v) or the change (%v); rule %s", ok, mode, rule)
	}
}

// --json prints one result event with the same words.
func TestChecksWrongJSONResult(t *testing.T) {
	todayHome(t)
	ids, rule, _, _ := wrongSeed(t, 0)
	code, out, errOut := wrongRun(t, ids["block"], "--json")
	if code != exitOK {
		t.Fatalf("exit %d; %s", code, errOut)
	}
	var ev map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(out)), &ev); err != nil {
		t.Fatalf("%v: %q", err, out)
	}
	if ev["event"] != "result" || ev["ok"] != true || ev["rule"] != rule || !strings.Contains(ev["text"].(string), "marked wrong") {
		t.Fatalf("event = %v", ev)
	}
}

// A governed agent session never marks an interruption wrong: the mark can
// step a check back, so it stays with the developer.
func TestChecksWrongIsRefusedInAnAgentSession(t *testing.T) {
	todayHome(t)
	ids, _, _, _ := wrongSeed(t, 0)
	t.Setenv("CLAUDECODE", "1")
	code, _, errOut := wrongRun(t, ids["block"])
	if code != exitError || !strings.Contains(errOut, "checks wrong") {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	if s, err := earned.Load(store.Dir(os.Getenv("OPENBOX_HOME"))); err == nil && len(s.Events) != 0 {
		t.Fatalf("a refused mark was counted: %+v", s)
	}
}

// The app's runner puts the flags first and the id last: the reason's words
// are the flag's value, never the id.
func TestChecksWrongReadsFlagsBeforeTheID(t *testing.T) {
	home := todayHome(t)
	ids, _, _, _ := wrongSeed(t, 0)
	code, out, errOut := wrongRun(t, "--json", "--reason", "not a secret", ids["block"])
	if code != exitOK || !strings.Contains(out, `"ok":true`) {
		t.Fatalf("exit %d, out=%q, stderr=%s", code, out, errOut)
	}
	feedback, err := os.ReadFile(filepath.Join(store.Dir(home), safetyFeedbackFile))
	if err != nil || !strings.Contains(string(feedback), "not a secret") || !strings.Contains(string(feedback), ids["block"]) {
		t.Fatalf("the reason was not kept against the id: %v %s", err, feedback)
	}
}

// A mark that would step a check back asks for the developer's confirmation
// first, as a lower safety mode does, and records nothing when it is refused:
// no label, no count, no demotion; a mark that does not demote asks for none.
func TestChecksWrongAsksBeforeADemotionAndRecordsNothingWhenRefused(t *testing.T) {
	home := demotableHome(t)
	_, _, checkID, blockIDs := wrongSeed(t, earned.MinWrong)
	var asked []string
	previous := confirmOutOfBand
	// Every mark is asked about; only the step-back is refused.
	confirmOutOfBand = func(_ io.Writer, reason string) error {
		asked = append(asked, reason)
		if strings.Contains(reason, "back to monitor") {
			return errNotConfirmed
		}
		return nil
	}
	t.Cleanup(func() { confirmOutOfBand = previous })
	for i, id := range blockIDs[:earned.MinWrong-1] {
		if code, _, errOut := wrongRun(t, id); code != exitOK {
			t.Fatalf("mark %d: exit %d; %s", i, code, errOut)
		}
	}
	if len(asked) != earned.MinWrong-1 {
		t.Fatalf("each mark asks once: %d asked, want %d: %v", len(asked), earned.MinWrong-1, asked)
	}
	for _, reason := range asked {
		if !strings.Contains(reason, "counts toward") || strings.Contains(reason, "back to monitor") {
			t.Fatalf("a mark that demotes nothing asked %q", reason)
		}
	}
	asked = nil
	last := blockIDs[earned.MinWrong-1]
	code, _, errOut := wrongRun(t, last)
	if code != exitError || !strings.Contains(errOut, "not confirmed") || len(asked) != 1 || !strings.Contains(asked[0], checkID) {
		t.Fatalf("the demoting mark: exit %d, asked %v, stderr=%s", code, asked, errOut)
	}
	st, _ := earned.Load(store.Dir(home))
	if len(st.Demotions) != 0 || st.Tally(checkID, todayNow, true).Wrong != earned.MinWrong-1 {
		t.Fatalf("a refused mark left a trace in the state: %+v", st)
	}
	for _, rec := range readTraceForTest(t) {
		if l, ok := constraints.CheckLabelOf(rec); ok && l.OccurrenceID == last {
			t.Fatal("a refused mark was labelled")
		}
	}
	// Confirmed, the same mark goes through and demotes.
	confirmOutOfBand = func(io.Writer, string) error { return nil }
	if code, out, errOut := wrongRun(t, last); code != exitOK || !strings.Contains(out, "steps back to monitor") {
		t.Fatalf("the confirmed mark: exit %d, out=%q, stderr=%s", code, out, errOut)
	}
}

// A mark that cannot be counted (the store is unusable) fails and writes no
// label, so it can be tried again; it is never answered as "already marked".
func TestChecksWrongIsRetryableWhenTheCountFails(t *testing.T) {
	home := todayHome(t)
	ids, _, _, _ := wrongSeed(t, 0)
	earnedPath := filepath.Join(store.Dir(home), earned.FileName)
	if err := os.MkdirAll(earnedPath, 0o700); err != nil { // an unreadable state
		t.Fatal(err)
	}
	if code, _, _ := wrongRun(t, ids["block"]); code != exitError {
		t.Fatalf("a failing count exited %d", code)
	}
	for _, rec := range readTraceForTest(t) {
		if _, ok := constraints.CheckLabelOf(rec); ok {
			t.Fatal("a mark that was not counted was labelled")
		}
	}
	if err := os.Remove(earnedPath); err != nil {
		t.Fatal(err)
	}
	code, out, errOut := wrongRun(t, ids["block"])
	if code != exitOK || strings.Contains(out, "already") {
		t.Fatalf("the retry: exit %d, out=%q, stderr=%s", code, out, errOut)
	}
}

// An interruption that was allowed once and later marked wrong counts once:
// it is one event in the tally, however it was answered.
func TestAnAllowedInterruptionMarkedWrongCountsOnce(t *testing.T) {
	home := todayHome(t)
	ids, rule, checkID, _ := wrongSeed(t, 0)
	dir := store.Dir(home)
	if _, err := settings.RecordInterruption(dir, rule, ids["block"], todayNow, todayNow); err != nil {
		t.Fatal(err)
	}
	if code, _, errOut := wrongRun(t, ids["block"]); code != exitOK {
		t.Fatalf("exit %d; %s", code, errOut)
	}
	st, _ := earned.Load(dir)
	if got := st.Tally(checkID, todayNow, true); got.Answers() != 1 || got.Wrong != 1 {
		t.Fatalf("tally = %+v, want one wrong interruption", got)
	}
}

// The settings view shows an active demotion in its preset preview as well as
// in the check's own mode, and a lifted one is recorded when it is looked at.
// Recommended blocks nothing, so the demotion is of a Lockdown check in Cloud
// mode (Personal mode offers no Block to step back from).
func TestSafetyShowPreviewAndLiftReflectTheMeasuredMode(t *testing.T) {
	demotableHome(t)
	_, _, checkID, blockIDs := wrongSeed(t, earned.MinWrong)
	for _, id := range blockIDs {
		if code, _, errOut := wrongRun(t, id); code != exitOK {
			t.Fatalf("exit %d; %s", code, errOut)
		}
	}
	show := func(now time.Time) safetyCheckView {
		t.Helper()
		var out, errb bytes.Buffer
		if code := safetySettingsMainAt([]string{"show", "--json"}, &out, &errb, now); code != exitOK {
			t.Fatalf("show: %d %s", code, errb.String())
		}
		var doc safetySettingsView
		if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
			t.Fatal(err)
		}
		for _, row := range doc.Checks {
			if row.Check == checkID {
				return row
			}
		}
		t.Fatalf("missing row for %s", checkID)
		return safetyCheckView{}
	}
	active := show(todayNow)
	if active.Mode != "monitor" || active.Source != "measured" || active.Measured == "" ||
		active.Presets["recommended"].Mode != "monitor" || active.Presets["lockdown"].Mode != "monitor" {
		t.Fatalf("active demotion: %+v", active)
	}

	// Once the marks have aged out, every read shows the preset again.
	expired := todayNow.AddDate(0, 0, earned.WindowDays)
	for range 2 {
		row := show(expired)
		if row.Mode != "enforce" || row.Source != "preset" || row.Measured != "" ||
			row.Presets["recommended"].Mode != "monitor" || row.Presets["lockdown"].Mode != "enforce" {
			t.Fatalf("expired demotion: %+v", row)
		}
	}
	lifts := 0
	for _, rec := range readTraceForTest(t) {
		if rec.Stage == trace.StageCheckMode && rec.Outcome == earned.Lift && rec.Detail["check"] == checkID {
			lifts++
		}
	}
	if lifts != 1 {
		t.Fatalf("safety show recorded %d lifts, want one", lifts)
	}
}

// A mark that meets the bar to step a check back but was held for the
// developer's confirmation says so; a plain success does not.
func TestChecksWrongReportsAHeldBackStepBack(t *testing.T) {
	note := heldBackNote("dangerous_commands", true, true, true)
	for _, want := range []string{"dangerous_commands", "back to monitor", "confirmation", "not stepped back"} {
		if !strings.Contains(note, want) {
			t.Errorf("the held-back note %q lacks %q", note, want)
		}
	}
	if got := heldBackNote("r", true, true, false); got != "" {
		t.Errorf("a counted mark says %q", got)
	}
	if got := heldBackNote("r", true, false, false); !strings.Contains(got, "approval key") {
		t.Errorf("an uncounted mark says %q", got)
	}
	if got := heldBackNote("r", false, true, false); got != "" {
		t.Errorf("an unmeasured mark says %q", got)
	}
}

// Every mark that counts is a lasting answer: a mark nobody confirms counts
// nothing, writes no label and leaves the check's mode and tally as they
// were, however far below the demotion bar it is.
func TestChecksWrongBelowTheBarNeedsTheConfirmationToo(t *testing.T) {
	home := todayHome(t)
	_, _, checkID, blockIDs := wrongSeed(t, 2)
	var asked []string
	previous := confirmOutOfBand
	confirmOutOfBand = func(_ io.Writer, reason string) error { asked = append(asked, reason); return errNotConfirmed }
	t.Cleanup(func() { confirmOutOfBand = previous })
	code, _, errOut := wrongRun(t, blockIDs[0])
	if code != exitError || !strings.Contains(errOut, "not confirmed") || len(asked) != 1 {
		t.Fatalf("an unconfirmed mark: exit %d, asked %v, stderr=%s", code, asked, errOut)
	}
	st, _ := earned.Load(store.Dir(home))
	if st.Tally(checkID, todayNow, true).Wrong != 0 {
		t.Fatalf("an unconfirmed mark counted: %+v", st.Tally(checkID, todayNow, true))
	}
	for _, rec := range readTraceForTest(t) {
		if l, ok := constraints.CheckLabelOf(rec); ok && l.OccurrenceID == blockIDs[0] {
			t.Fatal("an unconfirmed mark was labelled for the corpus")
		}
	}
	// Confirmed, it counts and is labelled; marked again it asks nothing.
	confirmOutOfBand = func(io.Writer, string) error { return nil }
	if code, out, errOut := wrongRun(t, blockIDs[0]); code != exitOK || !strings.Contains(out, "marked wrong") {
		t.Fatalf("the confirmed mark: exit %d, out=%q, stderr=%s", code, out, errOut)
	}
	st, _ = earned.Load(store.Dir(home))
	if st.Tally(checkID, todayNow, true).Wrong != 1 {
		t.Fatalf("a confirmed mark did not count: %+v", st.Tally(checkID, todayNow, true))
	}
	asked = nil
	confirmOutOfBand = func(_ io.Writer, reason string) error { asked = append(asked, reason); return errNotConfirmed }
	if code, out, _ := wrongRun(t, blockIDs[0]); code != exitOK || !strings.Contains(out, "already marked") || len(asked) != 0 {
		t.Fatalf("a repeat mark: exit %d, out=%q, asked %v", code, out, asked)
	}
}

// A label left by a mark that never counted (an earlier build wrote one) does
// not make confirming the mark a repeat: the confirmation seals the count.
func TestChecksWrongConfirmingALabelledButUncountedMarkCountsIt(t *testing.T) {
	home := todayHome(t)
	_, _, checkID, blockIDs := wrongSeed(t, 1)
	id := blockIDs[0]
	constraints.EmitCheckLabel(constraints.CheckLabel{Provider: "claude-code", SessionID: "sess-1", Check: constraints.LabelCheckSafety, OccurrenceID: id,
		Rule: checkID, Tool: "Bash", Answer: constraints.DriftAckWrong, Grade: "proven"})
	previous := confirmOutOfBand
	confirmOutOfBand = func(io.Writer, string) error { return nil }
	t.Cleanup(func() { confirmOutOfBand = previous })
	code, out, errOut := wrongRun(t, id)
	if code != exitOK || strings.Contains(out, "already marked") {
		t.Fatalf("exit %d, out=%q, stderr=%s: a label with no count read as a repeat", code, out, errOut)
	}
	if st, _ := earned.Load(store.Dir(home)); st.Tally(checkID, todayNow, true).Wrong != 1 {
		t.Fatalf("confirming did not seal the count: %+v", st.Tally(checkID, todayNow, true))
	}
}
