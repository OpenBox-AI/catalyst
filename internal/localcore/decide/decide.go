// Package decide evaluates authored rules locally.
package decide

import (
	"sort"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

// Snapshot readiness states. Only ready and ready-empty can admit an
// authored-rule decision; the others are refresh conditions, never
// acknowledgeable.
const (
	ReadinessUninitialized = "uninitialized"
	ReadinessReadyEmpty    = "ready-empty"
	ReadinessReady         = "ready"
	ReadinessStale         = "stale"
	ReadinessFailed        = "failed"
)

// Fact results the client reports per authored rule.
const (
	ResultPass          = "pass"
	ResultViolation     = "violation"
	ResultUnavailable   = "unavailable"
	ResultNotApplicable = "not_applicable"
)

// Finding results the leg records.
const (
	FindingViolation   = "violation"
	FindingUnavailable = "unavailable"
	FindingSuppressed  = "suppressed"
	FindingCapped      = "capped"
)

// Rule actions (constraint_rule_revisions.on_violation / on_timeout).
const (
	ActionAcknowledge = "acknowledge"
	ActionApprove     = "approve"
	ActionBlock       = "block"
	ActionAllow       = "allow"
	// ActionWarn lets the action go on and reports the finding: the agent is
	// told which rule it broke and the call is recorded as warned. It never
	// raises the verdict.
	ActionWarn = "warn"
)

// ViolationActions and TimeoutActions are every value a rule's on_violation
// and on_timeout may hold, in order of strictness; the rule file accepts
// exactly these. Each value's meaning lives in one table its tests check is
// complete (unknownActions here, ruleModes in hookflow).
var (
	ViolationActions = []string{ActionWarn, ActionAcknowledge, ActionApprove, ActionBlock}
	TimeoutActions   = []string{ActionAllow, ActionAcknowledge, ActionBlock}
)

// Approvers of a finding.
const (
	ApproverSelf  = "self"
	ApproverAdmin = "admin"
	ApproverNone  = "none"
)

// Replies a finding allows. A performed violation the developer may
// acknowledge takes exception or wrong; an unperformed check takes only an
// exception for that one action.
const (
	ReplyException = "exception"
	ReplyWrong     = "wrong"
)

// Verdicts, as Core's five-tier scale.
const (
	VerdictAllow           = 0
	VerdictConstrain       = 1
	VerdictRequireApproval = 2
	VerdictBlock           = 3
	VerdictHalt            = 4
)

// Rule statuses that enforce; anything else in a snapshot only advises.
const (
	StatusActive    = "active"
	StatusAdvisory  = "advisory"
	StatusProbation = "probation"
)

// DefaultJudgedCap is the per-session judged interruption cap.
const DefaultJudgedCap = 5

// Rule is one snapshot member as the decision needs it.
type Rule struct {
	RuleUID         string `json:"rule_uid"`
	RuleRevisionUID string `json:"rule_revision_uid"`
	Label           string `json:"label"`
	Instruction     string `json:"instruction"`
	Owner           string `json:"owner"`
	Status          string `json:"status"`
	CheckKind       string `json:"check_kind"`
	OnViolation     string `json:"on_violation"`
	OnTimeout       string `json:"on_timeout"`
}

// Snapshot is the agent's current authored-rule set and its readiness.
type Snapshot struct {
	Readiness  string `json:"readiness"`
	Generation int64  `json:"generation"`
	PolicyHash string `json:"policy_hash"`
	Rules      []Rule `json:"rules"`
}

// Occurrence is one changed location a check matched.
type Occurrence struct {
	Path        string `json:"path"`
	Fingerprint string `json:"fingerprint"`
}

// Result is the client's structural report for one authored rule.
type Result struct {
	RuleUID         string       `json:"rule_uid"`
	RuleRevisionUID string       `json:"rule_revision_uid"`
	Result          string       `json:"result"`
	ReasonCode      string       `json:"reason_code,omitempty"`
	Occurrences     []Occurrence `json:"occurrences,omitempty"`
}

// Facts is metadata.openbox_constraints, already schema-validated.
type Facts struct {
	ActionID        string   `json:"action_id"`
	AttemptID       string   `json:"attempt_id"`
	Repo            string   `json:"repo"`
	PackGeneration  int64    `json:"pack_generation"`
	PackPolicyHash  string   `json:"pack_policy_hash"`
	Results         []Result `json:"results"`
	ManagedSettings *bool    `json:"managed_settings,omitempty"`
}

// Grant is a stored acknowledgement grant for this session. A once-grant
// copied from a violation carries that occurrence's path and fingerprint and
// resolves only that occurrence; one copied from an unperformed check carries
// neither and resolves only the unavailable result.
type Grant struct {
	Kind            string    `json:"kind"` // session_exception | once
	RuleRevisionUID string    `json:"rule_revision_uid"`
	InputDigest     string    `json:"input_digest,omitempty"`
	Path            string    `json:"path,omitempty"`
	Fingerprint     string    `json:"fingerprint,omitempty"`
	ExpiresAt       time.Time `json:"expires_at,omitzero"`
	Consumed        bool      `json:"consumed,omitempty"`
}

// Suppression is the developer's stored wrong-label suppression.
type Suppression struct {
	RuleRevisionUID string `json:"rule_revision_uid"`
	Repo            string `json:"repo"`
	Path            string `json:"path"`
	CheckKind       string `json:"check_kind"`
	Fingerprint     string `json:"fingerprint"`
}

// Input is everything one decision depends on. Provider is the governed
// tool; InputDigest identifies the exact action input a once-grant binds.
type Input struct {
	Provider            string        `json:"provider"`
	Snapshot            Snapshot      `json:"snapshot"`
	Facts               *Facts        `json:"facts"`
	InputDigest         string        `json:"input_digest"`
	Grants              []Grant       `json:"grants,omitempty"`
	Suppressions        []Suppression `json:"suppressions,omitempty"`
	JudgedInterruptions int           `json:"judged_interruptions,omitempty"`
	JudgedCap           int           `json:"judged_cap,omitempty"`
	Now                 time.Time     `json:"now"`
}

// Finding is one occurrence the decision recorded.
type Finding struct {
	RuleUID         string   `json:"rule_uid"`
	RuleRevisionUID string   `json:"rule_revision_uid"`
	Label           string   `json:"label"`
	Result          string   `json:"result"`
	Path            string   `json:"path,omitempty"`
	Fingerprint     string   `json:"fingerprint,omitempty"`
	CheckKind       string   `json:"check_kind"`
	Approver        string   `json:"approver"`
	Replies         []string `json:"replies"`
	Advisory        bool     `json:"advisory,omitempty"`
	Reason          string   `json:"reason,omitempty"`
}

// Decision is the leg's immutable outcome for one attempt.
type Decision struct {
	Readiness string `json:"readiness"`
	Verdict   int    `json:"verdict"`
	// Approver is set when the verdict is REQUIRE_APPROVAL: self only when
	// every unresolved finding is self-acknowledgeable, admin otherwise.
	Approver string `json:"approver,omitempty"`
	// Retryable marks a deny that a fresh evaluation after a pack refresh
	// may clear: stale, unready or mismatched policy.
	Retryable bool   `json:"retryable,omitempty"`
	Reason    string `json:"reason,omitempty"`
	// Findings holds every non-pass occurrence, resolved ones included.
	Findings []Finding `json:"findings"`
	// Unresolved are the findings this verdict waits on, in a stable order.
	Unresolved []Finding `json:"unresolved"`
	// ConsumedOnce indexes, ascending, the once-grants into Input.Grants this
	// decision spends. Grants are spent only by a decision the leg admits: a
	// decision still waiting on another finding spends none, so the retry
	// after that finding's acknowledgement can still use them. The caller
	// consumes every one atomically or none.
	ConsumedOnce []int `json:"consumed_once"`
	// CoverageLost counts unperformed checks a rule's on_timeout allowed.
	CoverageLost int `json:"coverage_lost,omitempty"`
	// JudgedInterruption is true when this decision interrupts the developer
	// for a judged finding; it counts toward the per-session judged cap.
	JudgedInterruption bool `json:"judged_interruption,omitempty"`
}

// ReasonWarned marks a violation of a warn rule: recorded, never waited on.
const ReasonWarned = "warned"

// Reasons for decisions that never reach a finding.
const (
	ReasonNotReady       = "constraint_policy_not_ready"
	ReasonPolicyMismatch = "constraint_policy_changed"
	ReasonMissingFacts   = "constraint_facts_missing"
	ReasonUnknownRule    = "constraint_facts_unknown_rule"
	ReasonMissingResult  = "constraint_result_missing"
)

// Decide maps one attempt's facts onto the agent's snapshot. It never
// grants anything: grants and suppressions only resolve occurrences they
// exactly match, and a stale or unready policy is a retryable deny that no
// acknowledgement can clear.
func Decide(in Input) Decision {
	d := Decision{Readiness: in.Snapshot.Readiness, Findings: []Finding{}, Unresolved: []Finding{}, ConsumedOnce: []int{}}
	switch in.Snapshot.Readiness {
	case ReadinessReadyEmpty:
		return d // no authored rules: the leg adds nothing
	case ReadinessReady:
	default:
		d.Verdict, d.Retryable, d.Reason = VerdictBlock, true, ReasonNotReady
		return d
	}
	if in.Facts == nil {
		// Authored rules exist and the client sent no evidence: nothing was
		// checked, so the rules' unavailable policy applies to every one.
		in.Facts = &Facts{}
		d.Reason = ReasonMissingFacts
	} else if in.Facts.PackPolicyHash != in.Snapshot.PolicyHash || in.Facts.PackGeneration != in.Snapshot.Generation {
		d.Verdict, d.Retryable, d.Reason = VerdictBlock, true, ReasonPolicyMismatch
		return d
	}
	byRule := map[string]Rule{}
	for _, r := range in.Snapshot.Rules {
		byRule[r.RuleUID] = r
	}
	results := map[string]Result{}
	for _, r := range in.Facts.Results {
		rule, ok := byRule[r.RuleUID]
		if !ok || rule.RuleRevisionUID != r.RuleRevisionUID {
			// A result for a rule this snapshot does not hold means the
			// client checked another policy: refresh, never acknowledge.
			d.Verdict, d.Retryable, d.Reason = VerdictBlock, true, ReasonUnknownRule
			d.Findings, d.Unresolved = []Finding{}, []Finding{}
			return d
		}
		results[r.RuleUID] = r
	}
	cap := in.JudgedCap
	if cap == 0 {
		cap = DefaultJudgedCap
	}
	judgedSurfaced := false
	var spent []int
	rules := append([]Rule(nil), in.Snapshot.Rules...)
	sort.Slice(rules, func(i, j int) bool { return rules[i].RuleUID < rules[j].RuleUID })
	for _, rule := range rules {
		res, ok := results[rule.RuleUID]
		if !ok {
			res = Result{RuleUID: rule.RuleUID, RuleRevisionUID: rule.RuleRevisionUID, Result: ResultUnavailable, ReasonCode: ReasonMissingResult}
		}
		// Host settings describe how well the hooks are protected from
		// removal; they do not change an active rule's configured action.
		advisory := rule.Status != StatusActive
		switch res.Result {
		case ResultPass, ResultNotApplicable:
			continue
		case ResultViolation:
			occ := res.Occurrences
			if len(occ) == 0 {
				occ = []Occurrence{{}}
			}
			for _, o := range occ {
				f := Finding{RuleUID: rule.RuleUID, RuleRevisionUID: rule.RuleRevisionUID, Label: rule.Label,
					Result: FindingViolation, Path: o.Path, Fingerprint: o.Fingerprint, CheckKind: rule.CheckKind, Advisory: advisory}
				switch {
				case suppressed(in, rule, o):
					f.Result, f.Approver, f.Replies = FindingSuppressed, ApproverNone, []string{}
					d.Findings = append(d.Findings, f)
					continue
				case sessionException(in, rule):
					f.Approver, f.Replies, f.Reason = ApproverNone, []string{}, "session_exception"
					d.Findings = append(d.Findings, f)
					continue
				}
				if rule.OnViolation == ActionWarn {
					// A warn rule reports its finding and never holds the
					// action, so it is not waited on, spends no once-grant and
					// does not count against the judged interruption cap.
					f.Approver, f.Replies, f.Reason = ApproverNone, []string{}, ReasonWarned
					d.Findings = append(d.Findings, f)
					continue
				}
				// An unlinked agent's wrong reply is one continuation for this
				// exact action input, never a lasting suppression.
				if i := onceGrant(in, rule, o); i >= 0 && !advisory {
					f.Approver, f.Replies, f.Reason = ApproverNone, []string{}, "once"
					spent = append(spent, i)
					d.Findings = append(d.Findings, f)
					continue
				}
				f.Approver, f.Replies = violationApprover(rule.OnViolation)
				if rule.CheckKind == "judged" && !advisory {
					if in.JudgedInterruptions >= cap {
						f.Result, f.Advisory = FindingCapped, true
					} else {
						judgedSurfaced = true
					}
				}
				d.Findings = append(d.Findings, f)
				if !f.Advisory && f.Result == FindingViolation {
					d.Unresolved = append(d.Unresolved, f)
				}
			}
		case ResultUnavailable:
			f := Finding{RuleUID: rule.RuleUID, RuleRevisionUID: rule.RuleRevisionUID, Label: rule.Label,
				Result: FindingUnavailable, CheckKind: rule.CheckKind, Advisory: advisory, Reason: res.ReasonCode}
			if i := onceGrant(in, rule, Occurrence{}); i >= 0 && !advisory {
				f.Approver, f.Replies = ApproverNone, []string{}
				f.Reason = "once"
				spent = append(spent, i)
				d.Findings = append(d.Findings, f)
				continue
			}
			switch unknownAction(rule.OnTimeout) {
			case check.ActNote:
				f.Approver, f.Replies, f.Advisory = ApproverNone, []string{}, true
				d.CoverageLost++
			case check.ActBlock:
				f.Approver, f.Replies = ApproverNone, []string{}
			default: // ask: an explicit exception for this one action only
				f.Approver, f.Replies = ApproverSelf, []string{ReplyException}
			}
			if rule.CheckKind == "judged" && !f.Advisory {
				if in.JudgedInterruptions >= cap {
					f.Result, f.Advisory = FindingCapped, true
				} else {
					judgedSurfaced = true
				}
			}
			d.Findings = append(d.Findings, f)
			if !f.Advisory && f.Result == FindingUnavailable {
				d.Unresolved = append(d.Unresolved, f)
			}
		default:
			d.Verdict, d.Retryable, d.Reason = VerdictBlock, true, ReasonUnknownRule
			return d
		}
	}
	d.Verdict, d.Approver = aggregate(d.Unresolved)
	// One judged interruption per surfaced decision, however many judged
	// findings it holds; the live leg counts it once per action.
	d.JudgedInterruption = judgedSurfaced && d.Verdict != VerdictAllow
	if d.Verdict == VerdictAllow {
		d.Unresolved = []Finding{}
		sort.Ints(spent)
		for i, g := range spent {
			if i == 0 || spent[i-1] != g {
				d.ConsumedOnce = append(d.ConsumedOnce, g)
			}
		}
	}
	return d
}

// unknownActions is, per on_timeout, what an authored rule's unavailable
// result does: block (also forced onto every rule that blocks or needs an
// approval, localcore's stricter) denies; allow declares that an unchecked
// result may pass, so it is a note; acknowledge asks the developer. These
// are the rule author's declared outcomes and the core's decision vectors
// (TestLocalVerdictMatchesTheDecisionVectors), not a local check that could
// not decide, so they do not follow check.Act's silent note for unknown
// grades. Every TimeoutActions value has an entry
// (TestUnknownActionCoversEveryOnTimeout).
var unknownActions = map[string]check.Action{
	ActionBlock:       check.ActBlock,
	ActionAllow:       check.ActNote,
	ActionAcknowledge: check.ActAsk,
}

// unknownAction is what a rule's unavailable result does. A value outside
// TimeoutActions never reaches here (the rule file and the pack reject it);
// were it to, it asks, never passes.
func unknownAction(onTimeout string) check.Action {
	if a, ok := unknownActions[onTimeout]; ok {
		return a
	}
	return check.ActAsk
}

func violationApprover(onViolation string) (string, []string) {
	switch onViolation {
	case ActionApprove:
		return ApproverAdmin, []string{}
	case ActionBlock:
		return ApproverNone, []string{}
	}
	return ApproverSelf, []string{ReplyException, ReplyWrong}
}

// aggregate is max severity over the unresolved findings: any block-only
// finding blocks; otherwise any finding requires approval, by an admin when
// any one needs an admin (an admin tie stays admin) and by the developer
// only when every one is theirs.
func aggregate(unresolved []Finding) (int, string) {
	if len(unresolved) == 0 {
		return VerdictAllow, ""
	}
	approver := ApproverSelf
	for _, f := range unresolved {
		switch f.Approver {
		case ApproverNone:
			return VerdictBlock, ""
		case ApproverAdmin:
			approver = ApproverAdmin
		}
	}
	return VerdictRequireApproval, approver
}

func suppressed(in Input, rule Rule, o Occurrence) bool {
	for _, s := range in.Suppressions {
		if s.RuleRevisionUID == rule.RuleRevisionUID && s.Repo == in.Facts.Repo && s.Path == o.Path &&
			s.CheckKind == rule.CheckKind && s.Fingerprint == o.Fingerprint && o.Fingerprint != "" {
			return true
		}
	}
	return false
}

func sessionException(in Input, rule Rule) bool {
	for _, g := range in.Grants {
		if g.Kind == "session_exception" && g.RuleRevisionUID == rule.RuleRevisionUID && !g.Consumed {
			return true
		}
	}
	return false
}

// onceGrant finds an unspent, unexpired once-grant for this exact action
// input and this exact occurrence: a grant copied from one occurrence never
// resolves another occurrence of the same rule, and one copied from an
// unperformed check (no occurrence) never resolves a violation.
func onceGrant(in Input, rule Rule, o Occurrence) int {
	for i, g := range in.Grants {
		if g.Kind == "once" && g.RuleRevisionUID == rule.RuleRevisionUID && !g.Consumed &&
			g.InputDigest != "" && g.InputDigest == in.InputDigest && in.Now.Before(g.ExpiresAt) &&
			g.Path == o.Path && g.Fingerprint == o.Fingerprint {
			return i
		}
	}
	return -1
}
