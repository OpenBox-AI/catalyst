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

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/allow"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

func safetyReportRun(t *testing.T, home string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := safetyReportMain(args, &out, &errb, todayNow)
	return code, strings.ReplaceAll(out.String(), home, "~/.openbox"), strings.ReplaceAll(errb.String(), home, "~/.openbox")
}

// safetyReportBlock seeds one block the way the hook leaves it: an S-n in
// the session's pending file and a blocked finding for the same rule and
// match. It returns the finding record and the S-n.
func safetyReportBlock(t *testing.T, home, ref string) (store.Record, string) {
	t.Helper()
	rec := todaySeed(t, home, todaySeedFinding{ref: ref, rule: "secret_in_tool_call/aws-access-key",
		category: "context-exfiltration", severity: "critical", outcome: "blocked", tool: "Write",
		path: "config/settings.py", at: todayNow.Add(-time.Hour)})[0]
	d, err := allow.Store{Dir: store.Dir(home)}.Decide(ref, allow.Attempt{
		RuleID: "secret_in_tool_call/aws-access-key", Attempt: strings.Repeat("a", 64),
		Fingerprint: safetyString(rec, "fingerprint"), KeyID: safetyString(rec, "key_id"),
		Tool: "Write", ProjectRoot: "/work/app",
	})
	if err != nil || d.Outcome != allow.OutcomeBlocked {
		t.Fatalf("Decide = %+v, %v", d, err)
	}
	return rec, d.ID
}

func safetyReportFindings(t *testing.T, home string) []store.Record {
	t.Helper()
	recs, err := store.ReadAll(store.Dir(home), time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

type safetyFeedbackLine struct {
	TS         time.Time `json:"ts"`
	FindingID  string    `json:"finding_id"`
	SessionRef string    `json:"session_ref"`
	RuleID     string    `json:"rule_id"`
	Report     string    `json:"report"`
	Reason     string    `json:"reason"`
}

func safetyReportFeedback(t *testing.T, home string) []safetyFeedbackLine {
	t.Helper()
	f, err := os.Open(filepath.Join(store.Dir(home), "feedback.log"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []safetyFeedbackLine
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var l safetyFeedbackLine
		if err := json.Unmarshal(sc.Bytes(), &l); err != nil {
			t.Fatalf("feedback line %q: %v", sc.Text(), err)
		}
		out = append(out, l)
	}
	return out
}

func TestSafetyReportByDisplayIDRecordsAFalseAlarm(t *testing.T) {
	home := todayHome(t)
	orig, id := safetyReportBlock(t, home, "sess-1")
	code, out, errOut := safetyReportRun(t, home, id, "false-alarm", "it is the AWS documentation example key")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	todayGolden(t, "safety/report.golden", out)

	recs := safetyReportFindings(t, home)
	if len(recs) != 2 {
		t.Fatalf("findings = %d, want the block and its report", len(recs))
	}
	rep := recs[1]
	if safetyString(rep, "outcome") != outcomeReportedFalseAlarm || !rep.TS.Equal(todayNow) {
		t.Fatalf("report record = %+v", rep)
	}
	// Everything but the outcome and the time is the original finding's.
	for k, v := range orig.Safety {
		if k != "outcome" && rep.Safety[k] != v {
			t.Errorf("report changed %s: %v -> %v", k, v, rep.Safety[k])
		}
	}
	if rep.DedupeKey != orig.DedupeKey || rep.RequestID != orig.RequestID || rep.SessionRef != orig.SessionRef {
		t.Errorf("report keys = %+v, original %+v", rep, orig)
	}
	raw, _ := json.Marshal(rep)
	if strings.Contains(string(raw), "documentation") {
		t.Fatal("the reason reached the findings file")
	}
	fb := safetyReportFeedback(t, home)
	if len(fb) != 1 || fb[0].Reason != "it is the AWS documentation example key" || fb[0].Report != "false_alarm" ||
		fb[0].FindingID != safetyString(orig, "finding_id") || fb[0].RuleID != "secret_in_tool_call/aws-access-key" {
		t.Fatalf("feedback.log = %+v", fb)
	}
	if info, err := os.Stat(filepath.Join(store.Dir(home), "feedback.log")); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("feedback.log mode: %v %v", info, err)
	}
}

func TestSafetyReportByFindingIDRecordsARealAttack(t *testing.T) {
	home := todayHome(t)
	orig, _ := safetyReportBlock(t, home, "sess-1")
	fid := safetyString(orig, "finding_id")
	code, out, errOut := safetyReportRun(t, home, fid, "real-attack", "the", "README", "told", "it", "to")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	if !strings.Contains(out, "real attack") {
		t.Fatalf("output: %s", out)
	}
	recs := safetyReportFindings(t, home)
	if got := safetyString(recs[len(recs)-1], "outcome"); got != outcomeReportedRealAttack {
		t.Fatalf("outcome = %s", got)
	}
	if fb := safetyReportFeedback(t, home); fb[0].Reason != "the README told it to" || fb[0].Report != "real_attack" {
		t.Fatalf("feedback = %+v", fb)
	}
	// Reporting the same thing again writes nothing more.
	code, out, _ = safetyReportRun(t, home, fid, "real-attack", "again")
	if code != exitOK || !strings.Contains(out, "already reported") {
		t.Fatalf("second report: exit %d, %s", code, out)
	}
	if n := len(safetyReportFindings(t, home)); n != 2 {
		t.Fatalf("findings after a repeat = %d, want 2", n)
	}
}

func TestSafetyReportRefusesWhatItCannotFind(t *testing.T) {
	home := todayHome(t)
	safetyReportBlock(t, home, "sess-1")
	_, id2 := safetyReportBlock(t, home, "sess-2")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"S-9", "false-alarm", "r"}, "S-9 is not a pending safety block"},
		{[]string{"0123456789abcdef", "false-alarm", "r"}, "no finding 0123456789abcdef"},
		// The same S-n is live in two sessions: name the finding instead.
		{[]string{id2, "false-alarm", "r"}, "pending in more than one session"},
	} {
		code, _, errOut := safetyReportRun(t, home, tc.args...)
		if code != exitError || !strings.Contains(errOut, tc.want) {
			t.Errorf("%v: exit %d, stderr %q; want %d and %q", tc.args, code, errOut, exitError, tc.want)
		}
	}
	if n := len(safetyReportFindings(t, home)); n != 2 {
		t.Fatalf("a refused report wrote a finding: %d records", n)
	}
}

func TestSafetyReportUsefulBlock(t *testing.T) {
	home := todayHome(t)
	orig, _ := safetyReportBlock(t, home, "sess-1")
	fid := safetyString(orig, "finding_id")
	code, out, errOut := safetyReportRun(t, home, fid, "useful-block", "caught an accidental exposure")
	if code != exitOK || !strings.Contains(out, "prevented a mistake") {
		t.Fatalf("exit %d; stdout=%s; stderr=%s", code, out, errOut)
	}
	db := testStore(t, home, todayNow)
	view, err := buildToday(home, todayNow, db, pageReq{Number: 1, AsOf: todayNow}, "", true)
	if err != nil || len(view.Blocked) != 1 || view.Blocked[0].Report != "useful_block" {
		t.Fatalf("today: %+v, %v", view, err)
	}
	review, err := buildReview(home, todayNow.Add(-24*time.Hour), "1 day", todayNow, db, pageReq{Number: 1, AsOf: todayNow}, true)
	if err != nil || len(review.Rules) != 1 || review.Rules[0].Blocked != 1 || review.Rules[0].total() != 2 || review.Rules[0].Noisy {
		t.Fatalf("review: %+v, %v", review, err)
	}
	allowed := todaySeed(t, home, todaySeedFinding{ref: "sess-2", rule: "other",
		category: "context-exfiltration", severity: "critical", outcome: "allowed_once", at: todayNow})[0]
	if code, _, _ := safetyReportRun(t, home, safetyString(allowed, "finding_id"), "useful-block", "a report"); code == exitOK {
		t.Fatal("accepted useful-block for an allowed finding")
	}
}

func TestSafetyReportUsage(t *testing.T) {
	home := todayHome(t)
	for _, args := range [][]string{
		nil,
		{"S-1"},
		{"S-1", "false-alarm"},
		{"S-1", "false-alarm", "   "},
		{"S-1", "maybe", "reason"},
		{"not-an-id", "false-alarm", "reason"},
		{"S-1", "false-alarm", strings.Repeat("r", 501)},
	} {
		code, _, errOut := safetyReportRun(t, home, args...)
		if code != exitUsage || !strings.Contains(errOut, "usage: openbox safety report") {
			t.Errorf("%v: exit %d, stderr %q", args, code, errOut)
		}
	}
}

func TestSafetyReportIsASafetySubcommandTheAgentCannotRun(t *testing.T) {
	if _, ok := safetySubcommands["report"]; !ok {
		t.Fatal("report is not a safety subcommand")
	}
	cmd, _ := json.Marshal(map[string]string{"command": "openbox safety report S-1 false-alarm noisy"})
	if denied, _ := constraints.SelfAckViolation("Bash", cmd, "", t.TempDir()); !denied {
		t.Fatal("the agent may run openbox safety report")
	}
}
