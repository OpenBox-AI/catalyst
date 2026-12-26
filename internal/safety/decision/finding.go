// Package decision maps value-free security findings to a single action.
// Detectors classify evidence. The table is the only mode-to-action mapping.
package decision

import "regexp"

// Finding is an observation, never an instruction to a consumer. Class is
// the detector's rule class. Evidence contains only digests, never matches.
type Finding struct {
	Observation *ProofObservation `json:"observation,omitempty"`
	Source      string            `json:"source"`
	Check       string            `json:"check"`
	RuleID      string            `json:"rule_id,omitempty"`
	Class       string            `json:"class,omitempty"`
	Certainty   string            `json:"certainty,omitempty"`
	Reach       string            `json:"reach,omitempty"`
	Severity    string            `json:"severity,omitempty"`
	Final       bool              `json:"final,omitempty"`
	Evidence    []string          `json:"evidence,omitempty"`
}

type Mode struct {
	Mode   string `json:"mode"`
	Locked bool   `json:"locked,omitempty"`
}

type Input struct {
	Jev        Answer          `json:"jev,omitempty"`
	Lane       string          `json:"lane"`
	Preset     string          `json:"preset,omitempty"`
	Deployment string          `json:"deployment,omitempty"`
	Tier       string          `json:"tier,omitempty"`
	Modes      map[string]Mode `json:"modes"`
	Findings   []Finding       `json:"findings"`
}

// Keep the wire rule grammar and total length in sync with store.Record.Validate.
var ruleID = regexp.MustCompile(`^(ATR-[0-9]{4}-[0-9]{5}|[a-z][a-z0-9_.]{2,63}(/[a-z][a-z0-9_-]{1,63})?)$`)

func ValidRuleID(s string) bool { return len(s) <= 64 && ruleID.MatchString(s) }

// ProofObservation is the bounded, value-free output of a single-call reader.
// File identities, spellings, account names, and matched text are excluded.
type ProofObservation struct {
	Selector    uint16 `json:"selector,omitempty"`
	Kind        uint8  `json:"kind"`
	Target      uint8  `json:"target,omitempty"`
	Certainty   uint8  `json:"certainty"`
	Flow        uint8  `json:"flow,omitempty"`
	Set         string `json:"set,omitempty"`
	LinkTo      bool   `json:"link_to,omitempty"`
	Confirmable bool   `json:"confirmable,omitempty"`
	Confidence  int    `json:"confidence_milli"`
	Filesystem  string `json:"filesystem"`
}
