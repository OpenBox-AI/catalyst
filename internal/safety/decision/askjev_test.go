package decision

import (
	"context"
	"testing"
	"time"
)

func TestAskJevModesAndReplay(t *testing.T) {
	for _, finding := range []Finding{
		{Source: "atr", Check: "threat", Class: "uncertain", RuleID: "ATR-2026-12345"},
		{Source: "atr", Check: "threat", Class: "syntax", RuleID: "ATR-2026-12345"},
		{Source: "proof", Check: "threat", Class: "uncertain-effect", RuleID: "proof.sample/read"},
	} {
		for _, tc := range []struct {
			mode, preset string
			locked       bool
			deny, gap    Action
		}{
			{"enforce", "recommended", false, Hold, RecordOnly},
			{"monitor", "recommended", false, Warn, RecordOnly},
			{"enforce", "recommended", true, Hold, Hold},
			{"monitor", "recommended", true, Warn, Warn},
			{"enforce", "lockdown", false, Hold, Hold},
			{"monitor", "lockdown", false, Warn, Warn},
			{"off", "lockdown", true, Allow, Allow},
		} {
			for _, answer := range []Answer{JevAllow, JevDeny, JevTimeout, JevCanceled, JevInconclusive, JevUnavailable} {
				in := Input{Lane: "catalyst", Preset: tc.preset, Tier: "default", Findings: []Finding{finding}, Modes: map[string]Mode{"threat": {Mode: tc.mode, Locked: tc.locked}}}
				calls := 0
				v, got := ResolveJev(t.Context(), in, 3*time.Second, func(ctx context.Context) Answer {
					calls++
					if end, ok := ctx.Deadline(); !ok || time.Until(end) > 3*time.Second {
						t.Fatal("missing live deadline")
					}
					return answer
				})
				want := Allow
				if answer == JevDeny {
					want = tc.deny
				} else if answer.Gap() {
					want = tc.gap
					if answer == JevInconclusive && want == RecordOnly && finding.Class != "syntax" {
						want = Warn
					}
				}
				if v.Action != want || tc.mode == "off" && (calls != 0 || got != "") || tc.mode != "off" && (calls != 1 || got != answer) {
					t.Fatalf("%v %v %s: got %+v, answer %q, calls %d, want %s", finding.Class, tc, answer, v, got, calls, want)
				}
				in.Jev = got
				if err := NewRecord(in, v).Validate(); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
}

func TestAskJevCannotOverrideAnotherCheck(t *testing.T) {
	in := Input{Lane: "catalyst", Findings: []Finding{{Source: "atr", Class: "uncertain", Check: "threat"}, {Source: "organization", Check: "policy"}},
		Modes: map[string]Mode{"threat": {Mode: "enforce"}, "policy": {Mode: "enforce"}}}
	if got, a := ResolveJev(t.Context(), in, 0, func(context.Context) Answer { t.Error("model called on hard denial"); return JevAllow }); got.Action != Deny || a != "" {
		t.Fatal(got, a)
	}
	in.Modes["policy"] = Mode{Mode: "monitor"}
	if got, a := ResolveJev(t.Context(), in, 0, func(context.Context) Answer { return JevAllow }); got.Action != Warn || a != JevAllow || got.Index != 1 {
		t.Fatal(got, a)
	}
	in.Modes["threat"] = Mode{Mode: "enforce", Locked: true}
	ctx, cancel := context.WithCancel(t.Context())
	if got, a := ResolveJev(ctx, in, 0, func(context.Context) Answer { cancel(); return JevAllow }); got.Action != Hold || a != JevCanceled {
		t.Fatal(got, a)
	}
}

func TestProofWithoutLiveJudge(t *testing.T) {
	for _, tc := range []struct {
		lane, tier string
		action     Action
	}{{"mcp", "strict", Deny}, {"hook", "strict", Deny}, {"cli", "strict", Hold}, {"mcp", "default", Warn}, {"hook", "default", Warn}} {
		in := Input{Lane: tc.lane, Tier: tc.tier, Findings: []Finding{{Source: "proof", Class: "uncertain-effect", Check: "threat"}}}
		if v, a := ResolveJev(t.Context(), in, 0, func(context.Context) Answer { t.Fatal("unexpected judge"); return JevAllow }); v.Action != tc.action || a != "" {
			t.Fatal(tc, v)
		}
	}
}

func TestKnownProofHoldNeedsReviewChannel(t *testing.T) {
	for lane, want := range map[string]Action{"catalyst": Hold, "mcp": Deny, "hook": Deny} {
		in := Input{Lane: lane, Tier: "strict", Findings: []Finding{{Source: "proof", Class: "known-protected-write", Certainty: "known", Severity: "critical", Check: "threat"}}}
		if v := Evaluate(in); v.Action != want {
			t.Errorf("%s got %+v, want %s", lane, v, want)
		}
	}
}
