package timeline

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"testing"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// catalystRecord is a Catalyst pre-action pass of one call, its considered
// checks decoded the way the journal returns them.
func catalystRecord(t *testing.T, call, invocation string, considered ...map[string]any) trace.Record {
	t.Helper()
	r := toolRecord("claude-code", call, invocation, "")
	r.Stage = trace.StagePerCall
	r.Outcome = "catalyst"
	raw, err := json.Marshal(map[string]any{"verdict": "ALLOW", "considered": considered})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &r.Detail); err != nil {
		t.Fatal(err)
	}
	return r
}

// A Catalyst pass that let an action proceed with a warning shows the action
// as warned, naming each rule that warned, never as a pass; a pass with no
// warning stays ok.
func TestTimelineShowsCatalystAdvisoriesAsWarnings(t *testing.T) {
	const allowed = "ALLOW — plan: Rule plan (warn): no definition of done yet. The action proceeds with this warning."
	warned := projectForTest(t,
		toolRecord("claude-code", "call", "pre", "succeeded"),
		catalystRecord(t, "call", "pre",
			map[string]any{"rule_uid": "5a1d0f6e-0b7c-5d2e-9f00-1a2b3c4d5e6f", "source": "repo", "method": "jev", "result": "advisory", "reason": "plan: Rule plan (warn): no definition of done yet."},
			map[string]any{"rule_uid": "C-2", "source": "session", "method": "jev", "result": "advisory", "reason": "The jev check returned allow."},
			map[string]any{"rule_uid": "goal", "source": "goal", "method": "jev", "result": "ok"},
			map[string]any{"rule_uid": "ATR-2026-00120", "source": "security", "method": "atr", "result": "ok"},
			map[string]any{"rule_uid": "c0ffee00-0000-5000-8000-000000000000", "source": "repo", "method": "class", "result": "ok", "reason": "pr-flow: This workflow rule is a reminder for the task, not a check of each action."},
		),
		governanceRecord("call", "pre", "catalyst", "allow", allowed, 1),
	)
	if len(warned) != 1 {
		t.Fatalf("got %d activities, want one", len(warned))
	}
	item := warned[0].Item
	if item.Status != "warning" {
		t.Fatalf("status %q, want warning", item.Status)
	}
	want := []Finding{{Category: "rule", RuleID: "plan"}, {Category: "constraint", RuleID: "C-2"}}
	if !slices.Equal(item.Findings, want) {
		t.Fatalf("findings = %+v, want %+v", item.Findings, want)
	}

	passed := projectForTest(t,
		toolRecord("claude-code", "call", "pre", "succeeded"),
		catalystRecord(t, "call", "pre",
			map[string]any{"rule_uid": "goal", "source": "goal", "method": "jev", "result": "ok"},
			map[string]any{"rule_uid": "c0ffee00-0000-5000-8000-000000000000", "source": "repo", "method": "class", "result": "ok"},
		),
		governanceRecord("call", "pre", "catalyst", "allow", "", 1),
	)
	if got := passed[0].Item; got.Status != "ok" || len(got.Findings) != 0 {
		t.Fatalf("a clean pass = %q %+v", got.Status, got.Findings)
	}

	// An ATR ask the pass proceeded with is a safety warning.
	safety := projectForTest(t,
		toolRecord("claude-code", "call", "pre", "succeeded"),
		catalystRecord(t, "call", "pre", map[string]any{"rule_uid": "ATR-2026-00042", "source": "security", "method": "atr", "result": "advisory"}),
		governanceRecord("call", "pre", "catalyst", "allow", "", 1),
	)
	if got := safety[0].Item; got.Status != "warning" || !slices.Equal(got.Findings, []Finding{{Category: "security", RuleID: "ATR-2026-00042"}}) {
		t.Fatalf("ATR advisory = %q %+v", got.Status, got.Findings)
	}
}

func TestQuietSecurityFindingDoesNotImplyAgentWarning(t *testing.T) {
	quiet := map[string]any{"kind": "finding", "source": "security", "method": "jev", "result": "advisory", "quiet": true}
	warning := map[string]any{"kind": "finding", "source": "security", "method": "atr", "result": "advisory", "rule_uid": "ATR-test"}
	for _, tc := range []struct {
		name, wantStatus string
		checks           []map[string]any
		want             []Finding
	}{
		{"clean allow", "ok", nil, nil},
		{"quiet only", "ok", []map[string]any{quiet}, nil},
		{"quiet with independent gap", "not_checked", []map[string]any{quiet, {"kind": "gap", "source": "repo", "method": "jev", "result": "unsure"}}, nil},
		{"delivered with quiet", "warning", []map[string]any{quiet, warning}, []Finding{{Category: "security", RuleID: "ATR-test"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := projectForTest(t, toolRecord("claude-code", "call", "pre", "succeeded"), catalystRecord(t, "call", "pre", tc.checks...), governanceRecord("call", "pre", "catalyst", "allow", "", 1))
			got := a[0].Item
			if matches(a[0], Filters{Verdict: "warn"}) != (tc.wantStatus == "warning") {
				t.Fatalf("warn filter disagrees with %s", tc.wantStatus)
			}
			if got.Status != tc.wantStatus || !slices.Equal(got.Findings, tc.want) || got.EvidenceCount != 3 {
				t.Fatalf("status %s, findings %+v, evidence count %d", got.Status, got.Findings, got.EvidenceCount)
			}
		})
	}
}

// Only a Catalyst pre-action record is read: another per-call record with an
// advisory-looking result adds nothing.
func TestTimelineReadsAdvisoriesOnlyFromCatalyst(t *testing.T) {
	r := catalystRecord(t, "call", "pre", map[string]any{"rule_uid": "plan", "source": "repo", "result": "advisory"})
	r.Outcome = "allow"
	if got, _ := CatalystRowNotices(r); got != nil {
		t.Fatalf("findings from a non-Catalyst record: %+v", got)
	}
	r.Outcome = "catalyst"
	r.Detail["considered"] = "not a list"
	if got, _ := CatalystRowNotices(r); got != nil {
		t.Fatalf("findings from a malformed record: %+v", got)
	}
}

func TestProtectedSessionCommandExplainsPrivateBlock(t *testing.T) {
	r := catalystRecord(t, "call", "pre", map[string]any{"source": "security", "method": "protection", "result": "breaks", "kind": "pass", "rule_uid": "self-protection/session-commands", "reason": "private text"})
	r.Detail["verdict"] = "DENY"
	g := governanceRecord("call", "pre", "local_constraints", "deny", "", 1)
	g.Activity.Execution = "prevented"
	g.Activity.Governance.Applied, g.Activity.Governance.WriteState = "deny", "complete"
	g.Activity.Governance.Refused, g.Activity.Governance.Emitted = true, true
	item := projectForTest(t, r, g)[0].Item
	if item.Status != "blocked" || item.CheckReason != "OpenBox reserves this command for the developer." {
		t.Fatalf("status=%q reason=%q", item.Status, item.CheckReason)
	}
}

func TestPrivateProtectionReasonsUseOnlyKnownRuleIDs(t *testing.T) {
	for _, tc := range []struct{ id, want string }{
		{"self-protection/home-folder", "A built-in rule blocked this action (OpenBox home folder)."},
		{"self-protection/a-private-label", ""},
	} {
		r := catalystRecord(t, "call", "pre", map[string]any{"source": "security", "method": "protection", "result": "breaks", "rule_uid": tc.id, "reason": "private text"})
		r.Detail["verdict"] = "DENY"
		_, _, reason := catalystRowReasons(r)
		if reason != tc.want {
			t.Errorf("rule %s: got %q, want %q", tc.id, reason, tc.want)
		}
	}
}

func TestRowKind(t *testing.T) {
	for _, tc := range []struct {
		result, kind     string
		quiet, probation bool
		want             string
	}{
		{"advisory", "gap", false, false, "gap"}, {"ok", "finding", false, false, "finding"}, {"advisory", "", true, false, "gap"}, {"advisory", "", false, false, "finding"}, {"advisory", "", true, true, "finding"}, {"ok", "", false, false, "pass"}, {"breaks", "", false, false, "pass"},
	} {
		if got := RowKind(tc.result, tc.quiet, tc.probation, tc.kind); got != tc.want {
			t.Errorf("%+v: %q", tc, got)
		}
	}
}

func TestTimelineClassifiesGapsAndReminders(t *testing.T) {
	gap := catalystRecord(t, "call", "pre", map[string]any{"kind": "gap", "result": "advisory", "source": "goal"})
	item := projectForTest(t, gap)[0].Item
	if item.Status != "not_checked" || item.CheckReason != "Goal check could not decide" || len(item.Findings) != 0 {
		t.Fatalf("gap: %+v", item)
	}
	reminder := toolRecord("claude-code", "call", "pre", "")
	reminder.Stage, reminder.Outcome = trace.StageCatalystReminder, "held_for_reminder"
	a := projectForTest(t, reminder)[0]
	if a.Item.Status != "reminded" || matches(a, Filters{Attention: true}) {
		t.Fatalf("reminder: %+v", a.Item)
	}
}

func TestSession2323(t *testing.T) {
	raw, err := os.ReadFile("testdata/session-2323-considered.json")
	if err != nil {
		t.Fatal(err)
	}
	var calls [][]map[string]any
	if err := json.Unmarshal(raw, &calls); err != nil {
		t.Fatal(err)
	}
	var records []trace.Record
	for i, checks := range calls {
		call, inv := "call-"+strconv.Itoa(i), "pre-"+strconv.Itoa(i)
		records = append(records, toolRecord("claude-code", call, inv, "succeeded"), catalystRecord(t, call, inv, checks...), governanceRecord(call, inv, "catalyst", "allow", "", 1))
	}
	counts := map[string]int{}
	attention := 0
	activities := projectForTest(t, records...)
	if len(calls) != 30 || len(activities) != 30 {
		t.Fatalf("fixture calls %d, activities %d", len(calls), len(activities))
	}
	for _, a := range activities {
		counts[a.Item.Status]++
		if matches(a, Filters{Attention: true}) {
			attention++
			if a.Item.Status != "warning" {
				t.Fatalf("unexpected attention: %+v", a.Item)
			}
		}
	}
	if counts["warning"] != 7 || counts["not_checked"] != 15 || counts["ok"] != 8 || attention != 7 {
		t.Fatalf("counts %+v; attention %d", counts, attention)
	}
}
