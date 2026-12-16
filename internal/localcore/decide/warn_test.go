package decide

import (
	"testing"
	"time"
)

// warnInput is one ready snapshot whose single rule reports a violation.
func warnInput(onViolation, checkKind string, judgedInterruptions int) Input {
	rule := Rule{RuleUID: "r1", RuleRevisionUID: "r1v1", Label: "no-secrets", Status: StatusActive,
		CheckKind: checkKind, OnViolation: onViolation, OnTimeout: ActionAllow}
	return Input{
		Snapshot: Snapshot{Readiness: ReadinessReady, Generation: 1, PolicyHash: "h", Rules: []Rule{rule}},
		Facts: &Facts{PackGeneration: 1, PackPolicyHash: "h", Results: []Result{{RuleUID: "r1", RuleRevisionUID: "r1v1",
			Result: ResultViolation, Occurrences: []Occurrence{{Path: "secrets/key.txt", Fingerprint: "f"}}}}},
		InputDigest:         "d",
		JudgedInterruptions: judgedInterruptions,
		Now:                 time.Unix(0, 0),
	}
}

// A warn rule's violation lets the action go on: the verdict stays ALLOW,
// nothing waits on the finding, and the finding is recorded as warned so the
// caller can tell the agent and the developer.
func TestDecideWarnAllowsAndReportsTheFinding(t *testing.T) {
	for _, kind := range []string{"path_scope", "judged"} {
		t.Run(kind, func(t *testing.T) {
			d := Decide(warnInput(ActionWarn, kind, 0))
			if d.Verdict != VerdictAllow || d.Approver != "" || len(d.Unresolved) != 0 {
				t.Fatalf("warn decision = verdict %d approver %q unresolved %v; want ALLOW with nothing unresolved", d.Verdict, d.Approver, d.Unresolved)
			}
			if len(d.Findings) != 1 {
				t.Fatalf("findings = %v; want the one warned violation", d.Findings)
			}
			f := d.Findings[0]
			if f.Result != FindingViolation || f.Reason != ReasonWarned || f.Approver != ApproverNone || len(f.Replies) != 0 || f.Path != "secrets/key.txt" {
				t.Fatalf("finding = %+v; want a warned violation at secrets/key.txt with no approver", f)
			}
			if d.JudgedInterruption {
				t.Fatal("a warned judged finding interrupted the developer")
			}
		})
	}
}

// A warn rule is reported even past the judged interruption cap: it never
// interrupts, so the cap does not turn it into a silent capped finding.
func TestDecideWarnIgnoresTheJudgedCap(t *testing.T) {
	d := Decide(warnInput(ActionWarn, "judged", DefaultJudgedCap))
	if d.Verdict != VerdictAllow || len(d.Findings) != 1 || d.Findings[0].Reason != ReasonWarned || d.Findings[0].Result != FindingViolation {
		t.Fatalf("capped warn decision = %+v; want ALLOW with one warned violation", d)
	}
}

// The other actions keep their verdicts: warn is weaker than every one of
// them, and adding it changed none.
func TestDecideStricterActionsUnchanged(t *testing.T) {
	for action, want := range map[string]int{ActionAcknowledge: VerdictRequireApproval, ActionApprove: VerdictRequireApproval, ActionBlock: VerdictBlock} {
		if got := Decide(warnInput(action, "path_scope", 0)).Verdict; got != want {
			t.Errorf("%s: verdict %d, want %d", action, got, want)
		}
	}
	if ViolationActions[0] != ActionWarn {
		t.Errorf("ViolationActions = %v; warn is the weakest and comes first", ViolationActions)
	}
}
