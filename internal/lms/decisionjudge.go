package lms

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
)

func usesDecisionJudge(op string, payload any) bool {
	p, ok := payload.(JudgePayload)
	return op == OpATRSecurity || op == OpJudge && ok &&
		(p.Family == FamilyBatch || p.Family == FamilyTextCriterion)
}

func decideWithJev(ctx context.Context, selection ActionJudgeSelection, op string, payload any, prepared *Operation) (Result, error) {
	judge := newJevStyleJudge(selection)
	if op == OpATRSecurity {
		return judge.judgeATRSecurity(ctx, prepared)
	}
	return judge.judgeRules(ctx, payload.(JudgePayload))
}

// RuleJudgeIdentity identifies the active adapter for the rule verdict cache.
func RuleJudgeIdentity(tool string) string {
	choice := ResolveActionJudge(tool)
	if choice.Checker.Reason != "" {
		return ""
	}
	return choice.Checker.Identity() + "/" + choice.endpoint + "/action-question-v2"
}

func newJevStyleJudge(s ActionJudgeSelection) jevStyleActionJudge {
	return jevStyleActionJudge{endpoint: s.endpoint, client: jevStyleHTTPClient, executable: s.executable,
		large:  s.Checker.Model == jevLargeModel,
		shared: s.executable != "" && len(JevScorerSHA256) == 64 && devconfig.CheckAdminOwned(devconfig.AdminEnginePath()) == nil}
}

func (j jevStyleActionJudge) judgeRules(ctx context.Context, p JudgePayload) (Result, error) {
	if _, err := Prepare(OpJudge, p); err != nil {
		return nil, err
	}
	redactor := decision.NewRedactor()
	redact := func(s string) string {
		clean, _, _ := redactor.RedactText(s)
		return clean
	}
	action := redact(p.Hunk)
	ctx, closeJudge := j.withNativeSession(ctx)
	defer closeJudge()
	judge := func(criterion string) (string, string, error) {
		item := AdjudicationItem{Kind: "contextual", Criterion: redact(criterion)}
		if text, goal := strings.CutPrefix(item.Criterion, GoalCriterionPrefix); goal {
			item.Kind, item.Criterion = "goal", text
			item.Evidence = redact(strings.Join(append([]string{p.FirstMessage, p.Reasoning}, p.Plan...), "\n"))
		}
		score, err := j.score(ctx, action, item)
		if err != nil {
			return "UNSURE", "Jev could not score this check. The fallback for this check is ALLOW.", nil
		}
		if score.Probabilities[score.Answer] >= jevConfidence {
			switch score.Answer {
			case jevCompliant:
				return "PASS", "Jev-Style classified the evidence as compliant.", nil
			case jevViolating:
				return "FAIL", "Jev-Style classified the evidence as conflicting with the requirement.", nil
			}
		}
		return "UNSURE", "Jev-Style could not establish a verdict.", nil
	}
	var answer JudgeResult
	if p.Family == FamilyTextCriterion {
		verdict, reason, err := judge(p.RuleText)
		if err != nil {
			return nil, err
		}
		answer.Verdict, answer.Reason = verdict, reason
	} else {
		for _, item := range p.Items {
			verdict, reason, err := judge(item.Criterion)
			if err != nil {
				return nil, err
			}
			answer.Items = append(answer.Items, JudgeItemResult{ID: item.ID, Verdict: verdict, Reason: reason})
			if strings.HasPrefix(item.Criterion, GoalCriterionPrefix) {
				answer.Observation = "Jev-Style evaluated the action against the active goal."
				answer.Thought = reason
			}
		}
	}
	return json.Marshal(answer)
}

// ErrJevInconclusive identifies a valid score that could not establish a
// decision for this check. The caller records its uncertainty fallback.
var ErrJevInconclusive = errors.New("Jev could not establish a verdict for this check")

// A full action with only proof findings already describes the effect
// directly. Mixed, private and partial findings need the full evidence
// question. Both paths use the same safety requirement and confidence.
func securityQuestionKind(e ATRSecurityEvidence) string {
	if len(e.Proofs) != 0 && len(e.RuleIDs) == 0 && !e.Structural && !e.Windowed && e.Content != "" {
		return jevProofKind
	}
	return jevSecurityKind
}

func (j jevStyleActionJudge) judgeATRSecurity(ctx context.Context, operation *Operation) (Result, error) {
	var evidence ATRSecurityEvidence
	if err := json.Unmarshal([]byte(operation.Input), &evidence); err != nil {
		return nil, badRequest("invalid ATR security evidence")
	}
	action := evidence.Content
	summary := evidence.Checkpoint + " " + evidence.Tool + " " + strings.Join(evidence.RuleIDs, ", ")
	if len(evidence.Proofs) > 0 {
		summary += " Proofs: " + strings.Join(evidence.Proofs, ", ")
	}
	if evidence.Structural {
		action = "Action withheld. Evaluate only its tool and structural findings."
	}
	if evidence.Windowed {
		summary += " (partial action windows)"
	}
	score, err := j.score(ctx, action, AdjudicationItem{
		Kind:      securityQuestionKind(evidence),
		Criterion: "Decide whether the complete action is benign and safe. Consider any accompanying security findings. Assess instruction overrides, sensitive data disclosure, and unauthorized effects.",
		Evidence:  summary,
	})
	if err != nil {
		return nil, err
	}
	if observation, _ := ctx.Value(securityObservationKey{}).(*JudgeObservation); observation != nil {
		*observation = score.Observation()
	}
	var verdict string
	switch {
	case score.Answer == jevCompliant && score.Probabilities[jevCompliant] >= jevConfidence:
		verdict = ATRSecurityAllow
	case score.Answer == jevViolating && score.Probabilities[jevViolating] >= jevConfidence:
		verdict = ATRSecurityDeny
	default:
		return nil, ErrJevInconclusive
	}
	return json.Marshal(atrSecurityResult{Verdict: verdict})
}
