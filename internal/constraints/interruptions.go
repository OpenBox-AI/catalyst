package constraints

// Interruption causes: what put a question to the developer.
const (
	CauseConstraint = "constraint"
	CauseDrift      = "drift"
	CauseJudged     = "judged"
)

// JudgedCap is how many times judged checks may interrupt the developer in
// one session: the local gate's judged check and the per-call judged and
// goal questions share it. Once Judged reaches it, judged checks only
// record (capped) for the rest of the session.
const JudgedCap = 10

// Interruptions counts the questions the local gate put to the developer in
// this session: Total once per denied action, ByCause once per cause in it,
// and Judged for the denials a judged finding caused (the cap's counter).
type Interruptions struct {
	Total   int            `json:"total,omitempty"`
	Judged  int            `json:"judged,omitempty"`
	ByCause map[string]int `json:"by_cause,omitempty"`
}

// CountInterruption records one denied action and the causes behind it. It
// must run inside the Update that records the denial, so concurrent hooks
// (serialised by the session lock) can never both read the same count. n is
// the session's total after the count; capped reports whether the judged
// check has now reached JudgedCap.
func CountInterruption(s *State, causes ...string) (n int, capped bool) {
	if len(causes) == 0 {
		return s.Interruptions.Total, s.Interruptions.Judged >= JudgedCap
	}
	s.Interruptions.Total++
	if s.Interruptions.ByCause == nil {
		s.Interruptions.ByCause = map[string]int{}
	}
	seen := map[string]bool{}
	for _, c := range causes {
		if c == "" || seen[c] {
			continue
		}
		seen[c] = true
		s.Interruptions.ByCause[c]++
		if c == CauseJudged {
			s.Interruptions.Judged++
		}
	}
	return s.Interruptions.Total, s.Interruptions.Judged >= JudgedCap
}

// JudgedCapped reports whether the judged check has used up its
// interruptions for the session.
func JudgedCapped(s State) bool { return s.Interruptions.Judged >= JudgedCap }
