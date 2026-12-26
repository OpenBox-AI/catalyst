package hookflow

import (
	"context"
	"log"
	"slices"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/builtin"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
)

// A pass belongs to one provider checkpoint. Every detector uses its own
// resolved mode. Only the combined findings are written to the local journal.
type securityDecision struct {
	inspection *inspectionEvidence
	input      decision.Input
	dir        string
	logger     *log.Logger
	audit      func(decision.Record)
	// afterReply runs the audit once the lane has answered its caller. Nil
	// means that the lane has no reply left to write.
	afterReply func(func())
}

func newSecurityDecision(lane string, logger *log.Logger) *securityDecision {
	return &securityDecision{input: decision.Input{Lane: lane, Tier: "default", Deployment: "per_user", Modes: make(map[string]decision.Mode)}, logger: logger}
}

func (s *securityDecision) configure(dir string, resolved settings.Settings, personal bool) {
	s.dir, s.input.Preset = dir, resolved.Preset
	s.input.Tier = "default"
	switch resolved.Preset {
	case "lockdown":
		s.input.Tier = "strict"
	case "relaxed":
		s.input.Tier = "permissive"
	}
	s.input.Deployment = "managed"
	if devconfig.Standalone() {
		s.input.Deployment = "per_user"
	}
	for id := range resolved.Checks {
		s.input.Modes[id] = decision.Mode{Mode: hookCheckMode(resolved, personal, id), Locked: resolved.Locked(id)}
	}
}

func (s *securityDecision) mode(id, mode string) {
	if mode == "" {
		mode = settings.Enforce
	}
	state := s.input.Modes[id]
	state.Mode = mode
	s.input.Modes[id] = state
}

// cell lets one detector retain the native notice for its own finding even
// when a stronger finding decides the checkpoint.
func (s *securityDecision) cell(f decision.Finding) decision.Action {
	in := s.input
	in.Findings = []decision.Finding{f}
	return decision.Evaluate(in).Action
}

func (s *securityDecision) add(f decision.Finding) decision.Action {
	s.input.Findings = append(s.input.Findings, f)
	return s.cell(f)
}

func (s *securityDecision) finish() decision.Verdict {
	v := decision.Evaluate(s.input)
	if s.dir != "" {
		record := decision.NewRecord(s.input, v)
		if err := decision.WriteRecord(s.dir, record); err != nil {
			if s.logger != nil {
				s.logger.Printf("safety: cannot write the local decision record: %v", err)
			}
		} else if s.audit != nil && s.input.Jev == "" {
			audit, logger := s.audit, s.logger
			run := func() {
				defer func() {
					if r := recover(); r != nil && logger != nil {
						logger.Printf("safety: the background review could not be submitted: %v", r)
					}
				}()
				audit(record)
			}
			if s.afterReply != nil {
				s.afterReply(run)
			} else {
				run()
			}
		}
	}
	return v
}

// Store-safe aliases are for the local decision record only. Existing
// occurrence, confirmation and delivery IDs remain byte-for-byte unchanged.
func selfProtectionFinding(rule string) decision.Finding {
	return decision.Finding{Source: "self", Check: builtin.CheckSelfProtection, RuleID: strings.Replace(rule, "self-protection/", "self_protection/", 1), Final: true, Certainty: "known"}
}

func (s *securityDecision) gateFailure(personal bool) decision.Action {
	mode := settings.Enforce
	if personal {
		mode = settings.Monitor
	}
	s.mode("gate", mode)
	// A panic can interrupt the construction of a finding. The only
	// effective verdict in that case is the gate's failure response.
	s.input.Findings = nil
	s.audit = nil
	s.input.Jev = ""
	return s.add(decision.Finding{Source: "evaluation_failed", Class: "gate", Check: "gate", Final: true})
}

func hookDecision(in SafetyInput, logger *log.Logger) *securityDecision {
	lane := "hook"
	switch {
	case in.DeferCatalystVerdict:
		lane = "catalyst"
	case in.Tool == "":
		lane = "prompt"
	}
	return newSecurityDecision(lane, logger)
}

func threatCheckFor(checkpoint string) string {
	switch checkpoint {
	case atr.CheckpointAIRequest:
		return builtin.CheckThreatInPrompt
	case atr.CheckpointToolResult:
		return builtin.CheckThreatInToolResult
	default:
		return builtin.CheckThreatInToolCall
	}
}

func (in RuntimeATRInput) securityPass() *securityDecision {
	if in.pass != nil {
		return in.pass
	}
	lane := "hook"
	if in.catalyst {
		lane = "catalyst"
	}
	return newSecurityDecision(lane, in.logger)
}

func (s *securityDecision) organization(rule string) decision.Action {
	return s.add(decision.Finding{Source: "organization", Check: builtin.CheckOrgBlockList, RuleID: rule, Final: true, Certainty: "known"})
}

// decideATR applies the same ordered policy to a complete scan, a partial
// scan and an unavailable engine. The deterministic baseline remains a
// separate observation for diagnostics. A checker can resolve only its own
// uncertain finding and cannot clear another detector's denial.
func decideATR(ctx context.Context, in RuntimeATRInput, out *RuntimeATRDecision) {
	s := in.securityPass()
	check := threatCheckFor(in.Checkpoint)
	if s.input.Lane != "browser" {
		s.mode(check, in.mode)
		s.mode(builtin.CheckOrgBlockList, in.orgMode)
	}
	if !in.offline && !in.Private && s.input.Modes[check].Mode != settings.Off {
		s.auditOnFinish(ctx, in.Provider, in.Content)
	}
	start := len(s.input.Findings)
	switch {
	case out.Source == "check_off":
		out.Final = atr.VerdictAllow
		if in.catalyst {
			renderCatalystSecurity(out)
		}
		return
	case out.Source == "organization_atr":
		s.organization(out.DecidingRule)
	case out.Source == "atr_unavailable":
		s.add(decision.Finding{Source: "evaluation_failed", Check: check, Class: "atr", Final: true})
	default:
		if out.OrgWarned != "" {
			s.organization(out.OrgWarned)
			start++
		}
		if out.Coverage != "complete" {
			class := "coverage"
			if out.Baseline == atr.VerdictAllow && out.exhausted {
				class = "atr"
			}
			if out.Baseline == atr.VerdictAsk && in.catalyst {
				class = "review"
			}
			a := s.add(decision.Finding{Source: "evaluation_failed", Check: check, Class: class, Final: true})
			if a.Stops() {
				out.Source = "atr_unavailable"
			}
		}
	}
	// The detector retains the grade of every distinct rule. Keep lower
	// grades as observations when a stronger match ended the scan.
	for _, id := range out.RuleIDs {
		f := decision.Finding{Source: "atr", Check: check, RuleID: id, Class: "observed", Certainty: "known"}
		if out.engine != nil {
			if r := out.engine.Rule(id); r != nil {
				f.Severity = r.Severity
			}
		}
		if s.input.Lane == "browser" {
			f.Source = "browser"
		} else if id == out.DecidingRule && out.Source != "organization_atr" {
			switch out.Baseline {
			case atr.VerdictDeny:
				f.Class = "blocking"
				f.Final = out.Coverage != "complete" || out.CorpusVersion == ""
			case atr.VerdictAsk:
				f.Class, f.Certainty = "uncertain", "maybe"
				if in.catalyst && out.quietAsk {
					f.Class = "syntax"
				}
			}
		}
		s.add(f)
	}
	part := s.input
	part.Findings = part.Findings[start:]
	v := decision.Evaluate(part)
	appendProofs(ctx, in, out)
	out.inspection = s.inspection
	part.Findings = s.input.Findings[start:]
	if v.Action == decision.AskJev && !in.catalyst {
		resolveLaneChecker(ctx, in, out, &part.Findings[v.Index])
	}
	v = decision.Evaluate(part)
	if in.catalyst && v.Action == decision.AskJev && decision.Evaluate(s.input).Action == decision.AskJev {
		// A stronger deterministic result never needs a live model call.
		out.DecidingRule = part.Findings[v.Index].RuleID
		requested := v.Index
		v = resolveSecurityJev(ctx, in, out, part)
		out.jevDecided = v.Index == requested
		out.jevUnlocked = !s.input.Modes[check].Locked && s.input.Preset != "lockdown"
	}
	if v.Index >= 0 {
		winner := part.Findings[v.Index]
		switch {
		case winner.Source == "proof" && (v.Action == decision.Warn || v.Action.Stops()):
			out.Source, out.DecidingRule, out.decidingCheck = "proof", winner.RuleID, winner.Check
		case winner.Source == "evaluation_failed" && winner.Class == "proof":
			out.Source, out.decidingCheck = "proof_unavailable", winner.Check
		case winner.Source == "atr" && winner.Class == "blocking":
			out.Source, out.DecidingRule = "atr", winner.RuleID
		case out.jev != "":
			out.Source = "checker"
		}
	}
	out.verdict = v
	out.Final = atr.VerdictAllow
	if v.Action.Stops() {
		out.Final = atr.VerdictDeny
	}
	out.Warned = v.Action == decision.Warn
	if in.catalyst {
		renderCatalystSecurity(out)
	}
	for _, f := range out.proofs {
		if !slices.Contains(out.RuleIDs, f.RuleID) {
			out.RuleIDs = append(out.RuleIDs, f.RuleID)
		}
	}
}

// A releasable bundled finding must be the finding selected by a hold row.
// Legacy review material lacks a stored row, so classify its original
// structural evidence through the same table before binding a confirmation.
func (s RuntimeATRDecision) holdsRule(rule string) bool {
	if s.NonOverridable || rule == "" || rule != s.DecidingRule {
		return false
	}
	if s.verdict.RowID != "" {
		return s.verdict.Action == decision.Hold
	}
	if s.Source != "atr" || s.Baseline != atr.VerdictDeny {
		return false
	}
	f := decision.Finding{Source: "atr", Class: "blocking", Check: builtin.CheckThreatInToolCall, RuleID: rule, Final: s.Coverage != "complete" || s.CorpusVersion == ""}
	return decision.Evaluate(decision.Input{Lane: "catalyst", Findings: []decision.Finding{f}}).Action == decision.Hold
}
