package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore"
	"github.com/openbox-ai/openbox-shift-left/internal/readindex"
)

func reviewRun(t *testing.T, home string, args ...string) (int, string, string) {
	t.Helper()
	var out, errb bytes.Buffer
	code := reviewMain(args, &out, &errb, todayNow)
	// Paths under the isolated home print as the default home would.
	return code, strings.ReplaceAll(out.String(), home, "~/.openbox"), errb.String()
}

func reviewWeek(t *testing.T, home string) {
	t.Helper()
	day := func(d, h int) time.Time { return todayNow.AddDate(0, 0, -d).Add(time.Duration(h) * time.Minute) }
	privacy := func(outcome string, at time.Time) todaySeedFinding {
		return todaySeedFinding{ref: "sess-1", rule: "secret_in_tool_call/github_token", category: "context-exfiltration",
			severity: "high", outcome: outcome, tool: "Write", at: at}
	}
	atr := func(outcome string, at time.Time) todaySeedFinding {
		return todaySeedFinding{ref: "sess-2", rule: "ATR-2026-00403", category: "prompt-injection",
			severity: "high", outcome: outcome, tool: "Bash", at: at}
	}
	todaySeed(t, home,
		// Ten days ago: outside the default week, inside --since 30d.
		privacy("blocked", day(10, 0)),
		privacy("blocked", day(6, 0)), privacy("allowed_once", day(6, 1)),
		privacy("allowed_always", day(5, 0)), privacy("allowed_always", day(3, 0)), privacy("allowed_always", day(1, 0)),
		privacy("blocked", day(0, -60)),
		atr("blocked", day(4, 0)), atr("allowed_always", day(4, 1)), atr("allowed_always", day(2, 0)),
		atr("allowed_always", day(2, 1)), atr("reported_real_attack", day(2, 2)),
		todaySeedFinding{ref: "sess-3", rule: "secret_in_tool_call/aws-access-key", category: "context-exfiltration",
			severity: "critical", outcome: "blocked", tool: "Write", path: "config/settings.py", at: day(2, 0)},
		todaySeedFinding{ref: "sess-3", rule: "secret_in_tool_call/aws-access-key", category: "context-exfiltration",
			severity: "critical", outcome: "reported_false_alarm", tool: "Write", path: "config/settings.py", at: day(2, 5)},
		// Watched only: not a review row.
		todaySeedFinding{ref: "sess-3", rule: "personal_data/email", category: "context-exfiltration",
			severity: "medium", mode: "monitor", outcome: "watched", tool: "Read", path: ".env", at: day(1, 0)},
	)
	rfc := func(t time.Time) string { return t.Format(time.RFC3339Nano) }
	todaySeedEnforcements(t,
		hookflow.EnforcementRecord{SessionID: "sess-4", ToolKind: "Write", Verdict: "BLOCK", Timestamp: rfc(day(5, 1)),
			Findings: []hookflow.EnforcementFinding{{FindingID: "f-1", Label: "no-backend", Result: "violation", Path: "example-backend/a.ts"}}},
		hookflow.EnforcementRecord{SessionID: "sess-4", ToolKind: "Write", Verdict: "REQUIRE_APPROVAL", Timestamp: rfc(day(1, 1)),
			Findings: []hookflow.EnforcementFinding{{FindingID: "f-2", Label: "keep-env", Result: "violation", Path: ".env"}}},
		// Outside the default week.
		hookflow.EnforcementRecord{SessionID: "sess-4", ToolKind: "Write", Verdict: "BLOCK", Timestamp: rfc(day(9, 0)),
			Findings: []hookflow.EnforcementFinding{{FindingID: "f-3", Label: "no-backend", Result: "violation", Path: "example-backend/b.ts"}}},
	)
	todaySeedAcks(t, home,
		localcore.Acknowledgement{AcknowledgementID: "a-1", Label: "no-backend", Type: "wrong", Grant: "suppression",
			Reason: "generated", At: day(5, 0)},
		localcore.Acknowledgement{AcknowledgementID: "a-2", Label: "no-backend", Type: "wrong", Grant: "none",
			Reason: "again", At: day(3, 0)},
		localcore.Acknowledgement{AcknowledgementID: "a-3", Label: "no-backend", Type: "feedback", FeedbackLabel: "wrong",
			Grant: "none", At: day(1, 0)},
		localcore.Acknowledgement{AcknowledgementID: "a-4", Label: "keep-env", Type: "exception", Grant: "session_exception",
			Reason: "rotating", At: day(1, 0)},
		localcore.Acknowledgement{AcknowledgementID: "a-5", Label: "keep-env", Type: "wrong", Grant: "none",
			At: day(20, 0)},
	)
}

func TestReviewEmptyGolden(t *testing.T) {
	home := todayHome(t)
	code, out, errOut := reviewRun(t, home)
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	todayGolden(t, "review/empty.golden", out)
}

func TestReviewWeekGolden(t *testing.T) {
	home := todayHome(t)
	reviewWeek(t, home)
	code, out, errOut := reviewRun(t, home)
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	todayGolden(t, "review/week.golden", out)
}

func TestReviewWeekJSONGolden(t *testing.T) {
	home := todayHome(t)
	reviewWeek(t, home)
	code, out, errOut := reviewRun(t, home, "--json")
	if code != exitOK {
		t.Fatalf("exit %d; stderr=%s", code, errOut)
	}
	todayGolden(t, "review/week.json.golden", out)
}

func TestReviewFlagsNoisyRulesWithTheirFix(t *testing.T) {
	home := todayHome(t)
	reviewWeek(t, home)
	_, out, _ := reviewRun(t, home, "--json")
	var v reviewView
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	got := map[string]reviewRule{}
	for _, r := range v.Rules {
		got[r.Rule] = r
	}
	privacy := got["secret_in_tool_call/github_token"]
	if privacy.Blocked != 2 || privacy.AllowedOnce != 1 || privacy.AllowedAlways != 3 || !privacy.Noisy ||
		privacy.Fix != "openbox safety set secret_in_tool_call monitor" {
		t.Errorf("privacy row = %+v", privacy)
	}
	if r := got["ATR-2026-00403"]; !r.Noisy || r.Fix != "openbox safety show" {
		t.Errorf("ATR row = %+v", r)
	}
	if r := got["secret_in_tool_call/aws-access-key"]; r.Noisy || r.FalseAlarm != 1 || r.Blocked != 1 {
		t.Errorf("secret row = %+v", r)
	}
	if r := got["no-backend"]; !r.Noisy || r.Wrong != 3 || r.Suppressions != 1 || !strings.Contains(r.Fix, "no-backend") {
		t.Errorf("rule-file row = %+v", r)
	}
	if r, ok := got["keep-env"]; ok && (r.Noisy || r.Wrong != 0) {
		t.Errorf("an acknowledgement outside the window counted: %+v", r)
	}
	if _, ok := got["personal_data/email"]; ok {
		t.Error("a watched-only rule became a review row")
	}
}

func TestReviewSinceWidensTheWindow(t *testing.T) {
	home := todayHome(t)
	reviewWeek(t, home)
	_, out, _ := reviewRun(t, home, "--since", "30d", "--json")
	var v reviewView
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		t.Fatal(err)
	}
	for _, r := range v.Rules {
		if r.Rule == "secret_in_tool_call/github_token" && r.Blocked != 3 {
			t.Errorf("30 days: privacy blocks = %d, want 3", r.Blocked)
		}
		if r.Rule == "keep-env" && r.Wrong != 1 {
			t.Errorf("30 days: keep-env wrong = %d, want 1", r.Wrong)
		}
	}
	if v.Window != "30 days" {
		t.Errorf("window = %q", v.Window)
	}
}

func TestReviewRejectsABadSince(t *testing.T) {
	home := todayHome(t)
	for _, bad := range []string{"0d", "-3d", "week", "1000d"} {
		if code, _, _ := reviewRun(t, home, "--since", bad); code != exitUsage {
			t.Errorf("--since %s: exit %d, want %d", bad, code, exitUsage)
		}
	}
	if code, _, _ := reviewRun(t, home, "--since", "48h"); code != exitOK {
		t.Errorf("--since 48h: exit %d", code)
	}
}

func TestReviewVerbIsRegistered(t *testing.T) {
	if _, ok := lookupVerb("review"); !ok {
		t.Fatal("the review verb is not registered")
	}
}

// A review reads raw rows inside the retention window and rollups for the
// days the store folded, so its counts are the same whatever the window,
// including after the window is widened over days already folded. The
// counts with nothing folded are the ones the file readers printed
// (TestIndexParity pins them).
func TestReviewCountsFollowRetentionWindow(t *testing.T) {
	home := todayHome(t)
	reviewWeek(t, home)
	windows := []string{"7d", "30d"}
	if err := devconfig.SetRetentionDays(30); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{}
	for _, w := range windows {
		_, want[w], _ = reviewRun(t, home, "--since", w, "--json")
	}
	for _, days := range []int{1, 7, 30} {
		if err := devconfig.SetRetentionDays(days); err != nil {
			t.Fatal(err)
		}
		for _, w := range windows {
			if _, got, _ := reviewRun(t, home, "--since", w, "--json"); got != want[w] {
				t.Errorf("%d-day retention, --since %s: review differs from the one with nothing folded\nwant %s\ngot  %s", days, w, want[w], got)
			}
		}
	}
	db, err := readindex.Open(home)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	folded, err := db.RuleRollups(todayNow.AddDate(0, 0, -30), todayNow)
	if err != nil || len(folded) == 0 {
		t.Fatalf("the 1-day window folded nothing into rollups: %+v, %v", folded, err)
	}
}
