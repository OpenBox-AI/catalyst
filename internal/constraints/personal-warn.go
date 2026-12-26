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
	// Origin is the tool call that first held the action in this run of
	// holds: every later hold of it with no decision reports the finding
	// references derived from it. A decision ends the run.
	Origin string `json:"origin,omitempty"`
	// Turn is the provider turn a Catalyst decision was recorded in: the
	// acting agent's Proceed once releases a retry only in that turn.
	Turn string `json:"turn,omitempty"`
	// Route is who may settle the hold: "agent" or "developer". It is empty
	// when the hold was recorded without a route.
	Route string `json:"route,omitempty"`
}
