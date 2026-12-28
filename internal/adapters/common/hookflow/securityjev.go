package hookflow

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/atr"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
)

// The benchmark build can omit Proof IDs for a paired comparison. Production
// always supplies them, including when only structural evidence is available.
type omitProofKey struct{}

// Keep in sync with the maximum synchronous LMS security request content.
const securityEvidenceLimit = 8192

func securityEvidence(ctx context.Context, in RuntimeATRInput, out *RuntimeATRDecision) lms.ATRSecurityEvidence {
	evidence := lms.ATRSecurityEvidence{Checkpoint: in.Checkpoint, Tool: in.Tool, RuleIDs: out.RuleIDs, Structural: in.Private || out.privacyOverlap, MatchOffsets: []int{}}
	if omit, _ := ctx.Value(omitProofKey{}).(bool); !omit {
		for _, f := range out.proofs {
			if !slices.Contains(evidence.Proofs, f.RuleID) {
				evidence.Proofs = append(evidence.Proofs, f.RuleID)
				if len(evidence.Proofs) == 24 {
					break
				}
			}
		}
	}
	if evidence.Structural {
		return evidence
	}
	evidence.Content = in.Content
	if len(in.Content) <= securityEvidenceLimit {
		if note, fact := verifiedActionContext(ctx, in, out); note != "" && len(note)+1+len(in.Content) <= securityEvidenceLimit {
			evidence.Content = note + "\n" + inspectionDescription(in)
			out.inspectionFact = fact
		}
		return evidence
	}
	evidence.MatchOffsets = append(evidence.MatchOffsets, out.proofOffsets...)
	// Checkpoint matcher offsets can be relative to a chunk or segment.
	// Use only spans that really occur in the action handed to the scorer.
	for _, m := range out.matches {
		if len(evidence.MatchOffsets) >= 6 {
			break
		}
		if m.Unavailable {
			continue
		}
		offset := matchOffset(in.Content, out, m)
		if offset >= 0 && !slices.Contains(evidence.MatchOffsets, offset) {
			evidence.MatchOffsets = append(evidence.MatchOffsets, offset)
		}
	}
	// Without an observed span, arbitrary text from the two ends could
	// describe a different action. Send the structural evidence alone.
	if len(evidence.MatchOffsets) == 0 {
		evidence.Structural, evidence.Content = true, ""
	}
	return evidence
}

func matchOffset(content string, out *RuntimeATRDecision, m atr.Match) int {
	if m.Text != "" {
		if m.OriginalText && m.Start >= 0 && m.End >= m.Start && m.End <= len(content) && content[m.Start:m.End] == m.Text {
			return m.Start
		}
		return strings.Index(content, m.Text)
	}
	// Literal operators report the matching condition without a span.
	if out.engine != nil {
		if r := out.engine.Rule(m.RuleID); r != nil {
			for _, c := range r.Conditions {
				if c.Name != m.Condition || c.Field != m.Field || c.Value == "" {
					continue
				}
				switch c.Operator {
				case "contains", "exact", "starts_with":
					if offset := strings.Index(content, c.Value); offset >= 0 {
						return offset
					}
				}
			}
		}
	}
	return -1
}

func securityTimeout(ctx context.Context, err error) bool {
	var response *lms.Error
	u, unavailable := lms.AsUnavailable(err)
	return errors.Is(err, context.DeadlineExceeded) || errors.Is(ctx.Err(), context.DeadlineExceeded) ||
		unavailable && u.Code == lms.UnavailableDeadline || errors.As(err, &response) && response.Code == lms.CodeTimeout
}

func securityJudge(ctx context.Context, in RuntimeATRInput, evidence lms.ATRSecurityEvidence) decision.Answer {
	session := lms.Session{Provider: in.Provider, AgentID: in.agentID, CheckoutKey: lms.CheckoutKey(in.ProjectRoot), SessionID: in.SessionRef}
	if session.AgentID == "" {
		session.AgentID = devconfig.ResolveAgentIDFor(in.Provider)
	}
	if session.AgentID == "" {
		session.AgentID = "local"
	}
	verdict, err := runtimeATRAdjudicate(ctx, &lms.Client{Logger: in.logger}, session, evidence)
	switch {
	case securityTimeout(ctx, err):
		return decision.JevTimeout
	case errors.Is(ctx.Err(), context.Canceled), errors.Is(err, context.Canceled):
		return decision.JevCanceled
	case errors.Is(err, lms.ErrJevInconclusive):
		return decision.JevInconclusive
	case err != nil:
		return decision.JevUnavailable
	case verdict == lms.ATRSecurityAllow:
		return decision.JevAllow
	case verdict == lms.ATRSecurityDeny:
		return decision.JevDeny
	default:
		return decision.JevUnavailable
	}
}

func securityDiagnosis(a decision.Answer) string {
	switch a {
	case decision.JevAllow:
		return "Jev cleared the security finding."
	case decision.JevDeny:
		return "Jev flagged a security risk. Review the tool target, destination, and data involved."
	case decision.JevTimeout:
		return "The security checker timed out."
	case decision.JevCanceled:
		return "The security check was canceled."
	case decision.JevInconclusive:
		return "Jev scored the security check but did not reach a decision."
	default:
		return "The configured security checker was unavailable."
	}
}

// Outside Catalyst nobody can be asked, so the checker settles an ASK unless
// agent decisions were turned off (settings.CheckerDecidesAsk). The setting is
// read again before a cleared answer releases the action.
func resolveLaneChecker(ctx context.Context, in RuntimeATRInput, out *RuntimeATRDecision, f *decision.Finding) {
	f.Source, f.Class, f.Final = "evaluation_failed", "checker", true
	switch {
	case !in.AgentDecidesAsk:
		out.Source = "checker_disabled"
	case out.Coverage != "complete":
		out.Source = "checker_incomplete_evidence"
	case in.Private || out.privacyOverlap:
		out.Source = "checker_private_evidence"
	default:
		answer := securityJudge(ctx, in, lms.ATRSecurityEvidence{Checkpoint: in.Checkpoint, Tool: in.Tool, Content: in.Content, RuleIDs: out.RuleIDs})
		if answer.Gap() {
			out.Source = "checker_unresolved"
			return
		}
		if answer == decision.JevAllow && in.autonomousDir != "" {
			enabled, err := settings.CheckerDecidesAsk(in.autonomousDir)
			if err != nil || !enabled {
				out.Source = "checker_disabled"
				return
			}
		}
		out.Source, f.Source, f.Class = "checker", "checker", "flagged"
		if answer == decision.JevAllow {
			f.Class = "cleared"
		}
	}
}

func resolveSecurityJev(ctx context.Context, in RuntimeATRInput, out *RuntimeATRDecision, part decision.Input) decision.Verdict {
	window, _ := ctx.Value(securityWindowKey{}).(time.Duration)
	v, answer := decision.ResolveJev(ctx, part, window, func(ctx context.Context) decision.Answer {
		ctx = lms.WithSecurityObservation(ctx, &out.observation)
		return securityJudge(ctx, in, securityEvidence(ctx, in, out))
	})
	in.pass.input.Jev, out.jev = answer, answer
	return v
}
