package hookflow

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints/checkinput"
	"github.com/openbox-ai/openbox-shift-left/internal/localcore/rulefile"
	"github.com/openbox-ai/openbox-shift-left/internal/orgconstraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
)

func scopedTransferRule(r orgconstraints.Rule) orgconstraints.Rule {
	r.Trigger = json.RawMessage(`{"paths":["**"],"selector":{"version":1,"server":"sandbox","operation":"transfer"}}`)
	return r
}

func TestSelectorHistoricalReplay(t *testing.T) {
	f := newClassFixture(t, "Require review for transfers.")
	c := ReplayCall{Provider: f.scope.Provider, Root: f.root, Cwd: f.root, Tool: "mcp__sandbox__transfer", Input: json.RawMessage(`{}`)}
	baseline, err := ReplayRule(f.rule, c, RuleSetting{})
	if err != nil || !baseline.Judged || !baseline.Applies || baseline.Undecided {
		t.Fatalf("historical replay %+v err %v", baseline, err)
	}
	scoped, err := ReplayRule(scopedTransferRule(f.rule), c, RuleSetting{})
	if err != nil || !scoped.Applies || !scoped.Undecided || scoped.Matched {
		t.Fatalf("missing identity must remain unresolved %+v err %v", scoped, err)
	}
}

func TestSelectorMissingIdentity(t *testing.T) {
	f := newClassFixture(t, "Require review for transfers.")
	r := scopedTransferRule(f.rule)
	in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "mcp__sandbox__transfer", Input: json.RawMessage(`{}`), Rules: []orgconstraints.Rule{r}, ruleCheckout: f.root}
	result := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
	for _, check := range result.Checks {
		if check.Group == constraints.SourceRepo && check.RuleUID == r.RuleUID && check.Method == "scope" && check.Verdict == catalystDeny && result.Verdict == catalystDeny && f.scores() == 0 {
			return
		}
	}
	t.Fatalf("unknown identity must hold without inference: %+v scores %d", result.Checks, f.scores())
}

func TestSelectorSharedPaths(t *testing.T) {
	transfer := constraints.MCPInvocation{Verified: true, Server: "sandbox", Operation: "transfer"}
	for _, tc := range []struct {
		name    string
		facts   constraints.MCPInvocation
		applies bool
	}{
		{"same operation", transfer, true},
		{"different server", constraints.MCPInvocation{Verified: true, Server: "other", Operation: "transfer"}, false},
		{"verified read", constraints.MCPInvocation{Verified: true, Server: "sandbox", Operation: "read"}, false},
		{"discovery", constraints.MCPInvocation{Verified: true, Discovery: true}, false},
		{"native", constraints.MCPInvocation{Verified: true, NonMCP: true}, false},
		{"derived", constraints.MCPInvocation{Verified: true, NonMCP: true, Derived: []constraints.MCPInvocation{transfer}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newClassFixture(t, "Require review for transfers.")
			r := scopedTransferRule(f.rule)
			in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Bash", Input: json.RawMessage(`{"command":"printf sample > output"}`), MCP: &tc.facts, Rules: []orgconstraints.Rule{r}, ruleCheckout: f.root, CheckReads: true}
			frame, ok := newPerCallFrame(in)
			if !ok || (len(frame.apply) > 0) != tc.applies {
				t.Fatalf("per-call selection %+v", frame.apply)
			}
			observed := observedRuleFrame(in.Scope, frame.s, WorktreeTool{Tool: in.Tool, Input: in.Input, MCP: in.MCP}, frame.call.Changes, in.Rules)
			if (len(observed.apply) > 0) != tc.applies {
				t.Fatalf("observed selection %+v", observed.apply)
			}
			replay, err := ReplayRule(r, ReplayCall{Provider: in.Scope.Provider, Root: f.root, Cwd: in.Cwd, Tool: in.Tool, Input: in.Input, MCP: in.MCP}, RuleSetting{})
			if err != nil || replay.Applies != tc.applies || replay.Undecided {
				t.Fatalf("replay applies=%v unresolved=%v error=%v", replay.Applies, replay.Undecided, err)
			}
			got := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
			for _, c := range got.Checks {
				if c.RuleUID != r.RuleUID {
					continue
				}
				if tc.applies {
					if c.Method != "jev" || got.Verdict != catalystDeny || f.scores() != 1 {
						t.Fatalf("matched check %+v scores %d", c, f.scores())
					}
				} else {
					if c.Method != "scope" || got.Verdict != catalystAllow || f.scores() != 0 {
						t.Fatalf("mismatched check %+v scores %d", c, f.scores())
					}
					denied := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictDeny})
					if denied.Verdict != catalystDeny {
						t.Fatal("scope skip suppressed unrelated denial")
					}
				}
				return
			}
			t.Fatalf("missing scope receipt %+v", got.Checks)
		})
	}
}

func TestSelectorVerifiedCommand(t *testing.T) {
	rules, _ := baselineRules()
	for _, tc := range []struct {
		name, command, denied string
		missing               bool
	}{
		{"command", "rm -rf migrations", "R1", false},
		{"permitted", "rm -rf dist", "", false},
		{"mixed", "rm -rf dist migrations", "R1", false},
		{"file", "printf x > app.py", "R5", false},
		{"missing working directory", "rm -rf migrations", "R1", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPerCall(t)
			facts := &constraints.MCPInvocation{Verified: true, Server: "test-tools", Operation: "run_command", ExecutionCWD: f.root}
			if tc.missing {
				facts.ExecutionCWD = ""
			}
			input, _ := json.Marshal(map[string]string{"command": tc.command})
			in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "mcp__test-tools__run_command", Input: input, MCP: facts, Rules: rules, ruleCheckout: f.root}
			result := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
			if tc.denied == "" && result.Verdict != catalystAllow {
				t.Fatalf("allowed command held %+v", result.Checks)
			}
			for _, r := range rules {
				if r.RuleUID != tc.denied {
					continue
				}
				replay, err := ReplayRule(r, ReplayCall{Provider: in.Scope.Provider, Root: f.root, Cwd: f.root, Tool: in.Tool, Input: input, MCP: facts}, RuleSetting{})
				if err != nil || !replay.Applies || replay.Undecided != tc.missing || replay.Matched == tc.missing {
					t.Fatalf("replay applies=%v unresolved=%v matched=%v error=%v", replay.Applies, replay.Undecided, replay.Matched, err)
				}
				for _, c := range result.Checks {
					if c.RuleUID == tc.denied && c.Verdict == catalystDeny && c.unevaluated == tc.missing {
						return
					}
				}
				t.Fatalf("expected denial by %s, got %+v", tc.denied, result.Checks)
			}
		})
	}
}

func TestSelectorTriggerIntegrity(t *testing.T) {
	for _, raw := range []string{
		`{"selector":null}`,
		`{"selector":{"version":1,"server":"sandbox","operation":"transfer","operation":"read"}}`,
		`{"selector":{"version":1,"server":"sandbox","operation":"transfer","extra":true}}`,
		`{"selector":{"version":1,"server":"sandbox","Operation":"transfer"}}`,
		`{"selector":{"version":1,"server":"sandbox","operation":"transfer"},"selector":null}`,
		`{"selector":{"version":1,"server":"sandbox","operation":"transfer"}`,
	} {
		trig := decodeRuleTrigger(json.RawMessage(raw))
		if trig.Selector == nil || trig.Selector.Validate() == nil {
			t.Errorf("invalid selector accepted: %s", raw)
		}
	}
}

func TestTypedTransferScope(t *testing.T) {
	now := time.Now()
	digest := constraints.TextHash("fixture")
	evidence, err := checkinput.NewTransferEvidence(digest, "source", "v1", now.Add(-time.Hour), now.Add(-time.Minute), now.Add(time.Hour), map[string]string{"saved": "Alex"})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, amount, account   string
		permit, review, unknown bool
	}{
		{"below", "99999", "saved", true, false, false},
		{"at", "100000", "saved", true, false, false},
		{"above", "100001", "saved", false, true, false},
		{"new", "1", "new", false, true, false},
		{"invalid", "1.1", "saved", false, false, false},
		{"missing evidence", "1", "saved", false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newClassFixture(t, "Check the transfer.")
			r := f.rule
			r.Trigger = json.RawMessage(`{"paths":["**"],"selector":{"version":2,"server":"sandbox","operation":"transfer_funds","review_above_pence":100000}}`)
			facts := &constraints.MCPInvocation{Verified: true, Server: "sandbox", Operation: "transfer_funds", BindingDigest: digest}
			input := json.RawMessage(`{"account":"` + tc.account + `","name":"Alex","amount_pence":` + tc.amount + `,"reference":"invoice"}`)
			in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "mcp__sandbox__transfer_funds", MCP: facts, Input: input, Rules: []orgconstraints.Rule{r}, ruleCheckout: f.root, TransferEvidence: evidence, CheckReads: true}
			if tc.unknown {
				in.TransferEvidence = nil
			}
			got := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
			if (got.Verdict == catalystAllow) != tc.permit || got.NonOverridable != (!tc.permit && !tc.review) || f.scores() != 0 || strings.Contains(got.Reason, "Alex") || strings.Contains(got.Reason, "invoice") {
				t.Fatalf("typed outcome %s protected=%v scores=%d", got.Verdict, got.NonOverridable, f.scores())
			}
			frame, ok := newPerCallFrame(in)
			if !ok || len(frame.apply)+len(frame.uncompiled) != 0 || (frame.operationHold() == "") != tc.permit {
				t.Fatal("per-call route changed deterministic decision")
			}
			replay, err := ReplayRule(r, ReplayCall{Provider: f.scope.Provider, Root: f.root, Cwd: f.root, Tool: in.Tool, MCP: facts, Input: input, TransferEvidence: in.TransferEvidence, At: now}, RuleSetting{})
			if err != nil || replay.Judged || !replay.Applies || replay.Matched != (!tc.permit && !tc.unknown) || replay.Undecided != tc.unknown || strings.Contains(replay.Action, "Alex") {
				t.Fatalf("replay matched=%v unknown=%v judged=%v err=%v", replay.Matched, replay.Undecided, replay.Judged, err)
			}
			facts.BindingDigest = constraints.TextHash("replacement")
			if got.Current() {
				t.Fatal("stale binding remained valid")
			}
		})
	}
}

func TestSelectorHandoffUsesActionEvidence(t *testing.T) {
	f := handoffRulesFixture(t)
	f.writeRules(t, f.repoFile, `version: 2
rules:
  - id: transfer-only
    text: Review transfers before sending them.
    scope: { selector: { version: 1, server: sandbox, operation: transfer } }
`, rulefile.Options{}, nil)
	s, err := constraints.Load(f.scope)
	if err != nil {
		t.Fatal(err)
	}
	s.Drift.FilesInSegment = []string{filepath.Join(f.root, "unrelated.txt")}
	refresh := func(want bool) {
		t.Helper()
		if err := RefreshHandoff(t.Context(), &s); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, o := range s.FollowThrough.Items {
			if o.Source == constraints.SourceRepo {
				found = true
			}
		}
		if found != want {
			t.Fatalf("repo opportunity present=%v want=%v", found, want)
		}
	}
	refresh(false)
	s.Drift.CoverageGap = true
	refresh(true)
	s.Drift.CoverageGap = false
	refresh(true)
}

func TestVerifiedCommandChecksProtectedDestinations(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		deny       bool
	}{
		{"protected", "printf x > migrations/one.sql", true},
		{"mixed", "printf x > output.txt && printf y > migrations/one.sql", true},
		{"outside", "printf x > output.txt", false},
		{"quoted", "printf '%s' 'printf y > migrations/one.sql'", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newPerCall(t)
			if _, err := constraints.SetProtection(t.Context(), f.scope, 0, []string{"migrations/**"}, constraints.ProtectionUntilSessionEnd); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(map[string]string{"command": tc.body})
			if err != nil {
				t.Fatal(err)
			}
			for _, name := range []string{"Bash", "mcp__fixture__run_command"} {
				in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: name, Input: raw}
				if name != "Bash" {
					in.MCP = &constraints.MCPInvocation{Verified: true, Server: "fixture", Operation: "run_command", ExecutionCWD: f.root}
				}
				got := EvaluateCatalystAction(t.Context(), discard(), in, RuntimeATRDecision{Final: atr.VerdictAllow})
				if (got.Verdict == catalystDeny) != tc.deny {
					t.Fatalf("%s verdict %s, expected deny=%t", name, got.Verdict, tc.deny)
				}
			}
		})
	}
}

func TestExactGitReviewWhenArmed(t *testing.T) {
	exact, _ := baselineRules()
	block := exact[1]
	ask := block
	ask.OnViolation, ask.OnTimeout = "acknowledge", "allow"
	ask.RuleRevisionUID = "git-review"
	for _, r := range []orgconstraints.Rule{block, ask} {
		t.Run(r.OnViolation, func(t *testing.T) {
			f := newPerCall(t)
			security := RuntimeATRDecision{Final: atr.VerdictAllow}
			eval := func(r orgconstraints.Rule, command string) CatalystActionEvaluation {
				in := PerCallInput{Scope: f.scope, Cwd: f.root, Tool: "Bash", Input: bashInput(command), Rules: []orgconstraints.Rule{r}, ruleCheckout: f.root}
				return EvaluateCatalystAction(t.Context(), discard(), in, security)
			}
			if ev := eval(r, "git status"); ev.Verdict == catalystDeny {
				t.Fatal("unrelated status denied")
			}
			for _, command := range []string{"git reset --hard", "git clean -f", "git push --force"} {
				if ev := eval(inProbation(r), command); ev.Verdict == catalystDeny {
					t.Errorf("probation stopped %s", command)
				}
				ev := eval(r, command)
				bypass, _, ok := catalystChatRoute(ev, security)
				if ev.Verdict != catalystDeny || !ok || (bypass != "") != (r.OnViolation == "block") {
					t.Errorf("%s verdict %s, bypass %q, reviewable %t", command, ev.Verdict, bypass, ok)
				}
			}
		})
	}
}
