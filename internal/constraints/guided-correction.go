package constraints

// GuidedCorrections counts, under one goal, the stopped attempts for which
// the agent had a correction to follow. PersonalWarnDecision.Holds counts
// repeats of one exact action, so it starts again when the agent revises the
// action. This count does not. Both fields hold only digests and numbers.
type GuidedCorrections struct {
	// Goal is the digest of the goal that the counts belong to.
	Goal string `json:"goal,omitempty"`
	// Holds is the number of stopped attempts by the digest of the agent and
	// the rule.
	Holds map[string]int `json:"holds,omitempty"`
}

// maxGuidedCorrections bounds the stored digests. At the limit a new rule
// counts as already corrected, so the agent cannot loop on corrections.
const maxGuidedCorrections = 64

// CorrectionOffered reports whether the agent already got a correction for
// this key under the current goal.
func CorrectionOffered(s State, key string) bool {
	return s.Corrections.Goal == TextHash(goalFingerprint(s.EffectiveGoal())) &&
		(s.Corrections.Holds[key] > 0 || len(s.Corrections.Holds) >= maxGuidedCorrections)
}

// ProblemDigest identifies, within one session, the problem that key names
// under the current goal. It is empty when the session has no secret salt.
func ProblemDigest(s State, key string) string {
	return actionDigest(s.ActionSalt, "problem\x00"+TextHash(goalFingerprint(s.EffectiveGoal()))+"\x00"+key)
}

// OfferCorrection counts a stopped attempt and reports whether the agent
// should get the correction, which is once for each key and goal. A new goal
// starts the counts again.
func OfferCorrection(s *State, key string) bool {
	if goal := TextHash(goalFingerprint(s.EffectiveGoal())); s.Corrections.Goal != goal {
		s.Corrections = GuidedCorrections{Goal: goal}
	}
	offered := CorrectionOffered(*s, key)
	if s.Corrections.Holds == nil {
		s.Corrections.Holds = make(map[string]int)
	}
	if _, known := s.Corrections.Holds[key]; known || len(s.Corrections.Holds) < maxGuidedCorrections {
		s.Corrections.Holds[key]++
	}
	return !offered
}
