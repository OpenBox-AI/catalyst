package lms

// JudgeObservation is the content-free part of a scored action check.
type JudgeObservation struct {
	Answer string `json:"answer"`
	Band   string `json:"band"`
	Cut    bool   `json:"cut"`
}

func (s ActionJudgeScore) Observation() JudgeObservation {
	p, ok := s.Probabilities[s.Answer]
	if !ok || (s.Answer != jevCompliant && s.Answer != jevViolating && s.Answer != jevInsufficient) {
		return JudgeObservation{}
	}
	band := "low"
	if p >= jevConfidence {
		band = "high"
	} else if p >= 0.5 {
		band = "mid"
	}
	return JudgeObservation{Answer: s.Answer, Band: band}
}

func jevActionVerdict(id string, score ActionJudgeScore) AdjudicationVerdict {
	out := AdjudicationVerdict{ID: id, Result: "flagged", Verdict: "DENY"}
	switch {
	case score.Answer == jevCompliant && score.Probabilities[jevCompliant] >= jevConfidence:
		out.Result, out.Verdict = jevCompliant, "ALLOW"
		out.Reason = "Jev classified the submitted action and supporting evidence as compliant."
	case score.Answer == jevViolating && score.Probabilities[jevViolating] >= jevConfidence:
		out.Reason = "Jev classified the submitted action as violating the requirement."
	default:
		out.Verdict = "ALLOW"
		out.Reason = "Jev could not decide this check. The fallback for this check is ALLOW."
	}
	return out
}
