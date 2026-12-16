package constraints

import "time"

// PersonalWarnDecision contains the temporary state of one native-thread hold.
// Only digests and structural identifiers persist. The explanation belongs to
// the privacy-gated trace, not session state.
type PersonalWarnDecision struct {
	Reference   string    `json:"reference"`
	Findings    []string  `json:"findings"`
	Thread      string    `json:"thread"`
	Context     string    `json:"context"`
	Basis       string    `json:"basis"`
	Action      string    `json:"action"`
	FindingsKey string    `json:"findings_key"`
	Private     bool      `json:"private,omitempty"`
	NativeID    string    `json:"native_id"`
	Expires     time.Time `json:"expires"`
	ResponseID  string    `json:"response_id,omitempty"`
	Choice      string    `json:"choice,omitempty"`
	// Holds counts how many times in a row this exact action was held in
	// its thread with no decision recorded. An older engine ignores it.
	Holds int `json:"holds,omitempty"`
}
