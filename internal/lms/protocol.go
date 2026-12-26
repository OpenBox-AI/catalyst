// Package lms runs bounded CLI inference and validates answers for OpenBox callers.
package lms

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
)

// ProtocolVersion is the "v" every line carries. Additive changes keep it at 1.
const ProtocolVersion = 1

// InterpretationVersion identifies model-owned extraction without semantic correction.
const InterpretationVersion = 2

// MaxLineBytes bounds one line in either direction, matching the helper.
const MaxLineBytes = 1 << 20

// Ops.
const (
	OpExtract     = "extract"
	OpJudge       = "judge"
	OpDrift       = "drift"
	OpDriftReply  = "drift_reply"
	OpATRSecurity = "atr_security"
	OpStatus      = "status"
)

// Extract schemas: the payload's extension point. session_goal extracts the
// goal and constraints from prompts; constraint_check classifies one
// constraint (its text is prompts[0]) into a check kind and target names.
const (
	SchemaSessionGoal     = "session_goal"
	SchemaConstraintCheck = "constraint_check"
)

// Error codes the helper answers with (schema $defs/error.code).
const (
	CodeRateLimited          = "rate_limited"
	CodeGuardrail            = "guardrail"
	CodeRefusal              = "refusal"
	CodeTimeout              = "timeout"
	CodeUnavailable          = "temporarily_unavailable"
	CodeQueuePressure        = "queue_pressure"
	CodeContextOverflow      = "context_overflow"
	CodeModelNotReady        = "model_not_ready"
	CodeDeviceNotEligible    = "device_not_eligible"
	CodeIntelligenceDisabled = "intelligence_disabled"
	CodeUnparseable          = "unparseable"
	CodeTooLarge             = "too_large"
	CodeBadRequest           = "bad_request"
	CodeBusy                 = "busy"
)

// Status states (schema $defs/statusResult.state).
const (
	StateAvailable            = "available"
	StateModelNotReady        = "model_not_ready"
	StateDeviceNotEligible    = "device_not_eligible"
	StateIntelligenceDisabled = "intelligence_disabled"
)

// Extract goal operations (schema $defs/extractResult.op).
const (
	GoalPreserve = "preserve"
	GoalRefine   = "refine"
	GoalReplace  = "replace"
	GoalComplete = "complete"
)

// Session is a request's identity: the logical session it serves (the
// tool, its OpenBox agent, the checkout key, the host session and run) and
// the prompt and goal revisions it was asked at. The helper coalesces and
// fences by it and echoes it in every answer; the client refuses an answer
// for another identity. CheckoutKey is the SHA-256 of the canonical checkout
// path (CheckoutKey), so the path itself never crosses the socket. Status
// carries none of it.
type Session struct {
	Selection      Selection `json:"-"`
	Provider       string    `json:"provider,omitempty"`
	AgentID        string    `json:"agent_id,omitempty"`
	CheckoutKey    string    `json:"checkout_key,omitempty"`
	SessionID      string    `json:"session_id,omitempty"`
	RunID          string    `json:"run_id,omitempty"`
	PromptRevision int       `json:"prompt_revision"`
	GoalRevision   int       `json:"goal_revision"`
}

// CheckoutKey is Session.CheckoutKey for a canonical checkout path.
func CheckoutKey(checkout string) string {
	sum := sha256.Sum256([]byte(checkout))
	return hex.EncodeToString(sum[:])
}

var (
	providerName = regexp.MustCompile(`^[a-z0-9_-]{1,64}$`)
	hex64        = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

func (s Session) validate(op string) error {
	if op == OpStatus {
		if s != (Session{}) {
			return badRequest("status carries no session identity")
		}
		return nil
	}
	switch {
	case s.SessionID == "":
		return badRequest("session_id is required")
	case len(s.SessionID) > 128:
		return badRequest("session_id must be at most 128 bytes")
	case !providerName.MatchString(s.Provider):
		return badRequest("provider is required")
	case s.AgentID == "" || len(s.AgentID) > 256:
		return badRequest("agent_id must be 1..256 bytes")
	case !hex64.MatchString(s.CheckoutKey):
		return badRequest("checkout_key must be 64 lowercase hex")
	case len(s.RunID) > 128:
		return badRequest("run_id must be at most 128 bytes")
	case s.PromptRevision < 0 || s.GoalRevision < 0:
		return badRequest("revisions must not be negative")
	}
	return nil
}

// Request is one request line: its id, the session identity (required for
// every op except status, so a model transcript is never shared between
// sessions and the helper coalesces extraction per identity), the op, the
// relative budget the helper measures from receipt, and the payload.
type Request struct {
	V  int    `json:"v"`
	ID string `json:"id"`
	Session
	Op       string          `json:"op"`
	BudgetMS int             `json:"budget_ms"`
	Payload  json.RawMessage `json:"payload"`
}

// Validate applies the schema's request rules that a typed struct cannot hold
// on its own. A failure is a *Error with code bad_request, the same answer the
// helper gives, so a caller handles a locally refused request and a remotely
// refused one the same way.
func (r Request) Validate() error {
	switch {
	case r.V != ProtocolVersion:
		return badRequest("unsupported protocol version %d", r.V)
	case r.ID == "" || len(r.ID) > 64:
		return badRequest("id must be 1..64 bytes")
	case !knownOp(r.Op):
		return badRequest("unknown op %q", r.Op)
	case r.BudgetMS < 1 || r.BudgetMS > 120000:
		return badRequest("budget_ms must be 1..120000 (got %d)", r.BudgetMS)
	case finopsOp(r.Op) && r.BudgetMS > 15000:
		return badRequest("FinOps budget_ms must be at most 15000")
	case finopsOp(r.Op) && len(r.Payload) > FinopsInputBytes:
		return &Error{Code: CodeTooLarge}
	}
	if err := r.Session.validate(r.Op); err != nil {
		return err
	}
	if len(r.Payload) == 0 || r.Payload[0] != '{' {
		return badRequest("payload must be a JSON object")
	}
	return nil
}

func knownOp(op string) bool {
	switch op {
	case OpExtract, OpJudge, OpDrift, OpDriftReply, OpATRSecurity, OpFinops, OpFinopsTitle, OpStatus:
		return true
	}
	return false
}

func badRequest(format string, args ...any) *Error {
	return &Error{Code: CodeBadRequest, Message: fmt.Sprintf(format, args...)}
}

// Response is one response line: the request's id and session identity
// echoed, then Result when OK, Error otherwise. A refusal of a request the
// helper could not parse echoes no identity.
type Response struct {
	V  int    `json:"v"`
	ID string `json:"id"`
	Session
	OK     bool            `json:"ok"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *Error          `json:"error,omitempty"`
}

// Error is the helper's refusal of one request. It is an answer, not an
// outage: the helper was reached and said no (Unavailable is the outage).
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message,omitempty"`
}

func (e *Error) Error() string {
	if e.Message == "" {
		return "lms: " + e.Code
	}
	return "lms: " + e.Code + ": " + e.Message
}

// StatusPayload is the empty status payload.
type StatusPayload struct{}

// ModelIdentity identifies the requested model and the identity the CLI reported.
type ModelIdentity struct {
	Provider    string `json:"provider,omitempty"`
	Effort      string `json:"effort,omitempty"`
	Served      string `json:"served_model,omitempty"`
	Variant     string `json:"variant"`
	DisplayName string `json:"display_name"`
}

// StatusResult reports CLI inference readiness.
type StatusResult struct {
	State           string         `json:"state"`
	Reason          string         `json:"reason"`
	ContextSize     int            `json:"context_size"`
	QueueDepth      int            `json:"queue_depth"`
	OSVersion       string         `json:"os_version"`
	ProtocolVersion int            `json:"protocol_version"`
	Model           *ModelIdentity `json:"model,omitempty"`
}

// ConstraintRef is one numbered constraint as the model is shown it.
type ConstraintRef struct {
	ID   string `json:"id"`
	Text string `json:"text"`
}

// CurrentGoal is one source's goal and live constraint references.
type CurrentGoal struct {
	Text        string          `json:"text"`
	Constraints []ConstraintRef `json:"constraints"`
}

// MarshalJSON keeps constraints an array: the schema requires it, and a nil
// slice would otherwise encode as null.
func (g CurrentGoal) MarshalJSON() ([]byte, error) {
	type wire CurrentGoal
	w := wire(g)
	w.Constraints = nonNil(w.Constraints)
	return json.Marshal(w)
}

// ExtractPayload asks for the session goal and constraints after Revision.
type ExtractPayload struct {
	InterpretationVersion int          `json:"interpretation_version"`
	Schema                string       `json:"schema"`
	Revision              int          `json:"revision"`
	CurrentGoal           *CurrentGoal `json:"current_goal,omitempty"`
	AcceptedMemory        *CurrentGoal `json:"accepted_memory,omitempty"` // developer-owned, read-only
	Prompts               []string     `json:"prompts"`
}

func (p ExtractPayload) MarshalJSON() ([]byte, error) {
	type wire ExtractPayload
	w := wire(p)
	w.InterpretationVersion = InterpretationVersion
	return json.Marshal(w)
}

// ExtractResult is the extraction for the revision it echoes back.
type ExtractResult struct {
	InterpretationVersion int      `json:"interpretation_version"`
	Uncertainties         []string `json:"uncertainties"`
	Revision              int      `json:"revision"`
	Op                    string   `json:"op"`
	Goal                  string   `json:"goal"`
	NewConstraints        []string `json:"new_constraints"`
	Released              []string `json:"released"`
	NonGoals              []string `json:"non_goals"`
	// Requirements are specific details of the result (numbers, limits,
	// behaviours, steps, deadlines): re-told to the agent, never enforced.
	Requirements []string `json:"requirements"`
	AreaPaths    []string `json:"area_paths"`
}

// MarshalJSON keeps every required array an array rather than null.
func (r ExtractResult) MarshalJSON() ([]byte, error) {
	type wire ExtractResult
	w := wire(r)
	w.InterpretationVersion = InterpretationVersion
	w.Uncertainties = nonNil(w.Uncertainties)
	w.NewConstraints = nonNil(w.NewConstraints)
	w.Released = nonNil(w.Released)
	w.NonGoals = nonNil(w.NonGoals)
	w.Requirements = nonNil(w.Requirements)
	w.AreaPaths = nonNil(w.AreaPaths)
	return json.Marshal(w)
}

// UnmarshalJSON rejects an old helper instead of silently restoring the old interpretation flow.
func (r *ExtractResult) UnmarshalJSON(data []byte) error {
	type wire ExtractResult
	var w wire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	if w.InterpretationVersion != InterpretationVersion {
		return fmt.Errorf("unsupported extraction interpretation version %d", w.InterpretationVersion)
	}
	if w.Uncertainties == nil {
		return fmt.Errorf("extraction uncertainties must be an array")
	}
	*r = ExtractResult(w)
	return nil
}

// Constraint check kinds (schema $defs/constraintCheckResult.kind).
const (
	CheckKindPathScope    = "path_scope"
	CheckKindDesignTokens = "design_tokens"
	CheckKindJudged       = "judged"
	CheckKindAdvisory     = "advisory"
)

// ConstraintCheckResult is the constraint_check extraction: the check kind and
// the targets as the model named them ("example-backend", "frontend"). The
// model never sees the file system; the caller resolves the names to
// directories.
type ConstraintCheckResult struct {
	InterpretationVersion int      `json:"interpretation_version"`
	Kind                  string   `json:"kind"`
	DenyTargets           []string `json:"deny_targets"`
	AllowTargets          []string `json:"allow_targets"`
	NeedsJudge            bool     `json:"needs_judge"`
}

// MarshalJSON keeps both target lists arrays rather than null.
func (r ConstraintCheckResult) MarshalJSON() ([]byte, error) {
	type wire ConstraintCheckResult
	w := wire(r)
	w.InterpretationVersion = InterpretationVersion
	w.DenyTargets = nonNil(w.DenyTargets)
	w.AllowTargets = nonNil(w.AllowTargets)
	return json.Marshal(w)
}

// Candidate is an existing component a judge call compares a hunk against.
type Candidate struct {
	Name  string   `json:"name"`
	Path  string   `json:"path"`
	Props []string `json:"props,omitempty"`
}

func (r *ConstraintCheckResult) UnmarshalJSON(data []byte) error {
	type wire ConstraintCheckResult
	var w wire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	if w.InterpretationVersion != InterpretationVersion {
		return fmt.Errorf("unsupported classification interpretation version %d", w.InterpretationVersion)
	}
	*r = ConstraintCheckResult(w)
	return nil
}

// FamilyTextCriterion is the judge family whose rule is free text: the
// helper puts the criterion to the model verbatim and the hunk is an action
// summary rather than a component. An empty family is component reuse, and
// such a payload carries no family field at all.
const FamilyTextCriterion = "text-criterion"

// FamilyBatch puts several plain-text criteria (and the goal) to the judge
// in one call: Items lists them, Hunk is the action summary, RuleText and
// Candidates are empty, and the result answers each item.
const FamilyBatch = "batch"

// GoalCriterionPrefix opens the criterion that checks an action against the
// developer's goal. The batch judge's goal rules apply to a criterion that
// begins with it.
const GoalCriterionPrefix = "The action serves the developer's goal: "

// JudgeItem is one criterion of a batch judgement.
type JudgeItem struct {
	ID        string `json:"id"`
	Criterion string `json:"criterion"`
}

// JudgeItemResult is one item's verdict: PASS, FAIL or UNSURE and a short
// reason.
type JudgeItemResult struct {
	ID      string `json:"id"`
	Verdict string `json:"verdict"`
	Reason  string `json:"reason"`
}

// JudgePayload asks whether one hunk honours one rule.
type JudgePayload struct {
	Family       string             `json:"family,omitempty"`
	RuleText     string             `json:"rule_text"`
	Hunk         string             `json:"hunk"`
	Candidates   []Candidate        `json:"candidates"`
	Items        []JudgeItem        `json:"items,omitempty"`
	Adjudication *AdjudicationInput `json:"adjudication,omitempty"`
	// Reasoning is what the agent wrote just before the call (redacted and
	// capped by the caller), and Plan is the agent's own task list. Both are
	// the agent's words, put to the judge as data inside the action block to
	// show what the call is for: they never widen a goal. A batch with
	// neither is put exactly as before.
	Reasoning string   `json:"reasoning,omitempty"`
	Plan      []string `json:"plan,omitempty"`
	// FirstMessage is the developer's first prompt of the session (redacted
	// and capped by the caller). It is put to the judge as a block of its
	// own beside the goal, as data: it never widens the goal.
	FirstMessage string `json:"first_message,omitempty"`
}

// MarshalJSON keeps candidates an array rather than null.
func (p JudgePayload) MarshalJSON() ([]byte, error) {
	type wire JudgePayload
	w := wire(p)
	w.Candidates = nonNil(w.Candidates)
	return json.Marshal(w)
}

// JudgeResult is PASS, FAIL or UNSURE with a one-line reason.
type JudgeResult struct {
	Verdict string            `json:"verdict"`
	Reason  string            `json:"reason"`
	Items   []JudgeItemResult `json:"items,omitempty"`
	// Observation and Thought are what a batch that checks the goal also
	// answers: what the action does, and how that bears on the goal.
	Observation string `json:"observation,omitempty"`
	Thought     string `json:"thought,omitempty"`
}

// DriftPayload asks for a clarifying question about off-goal activity.
type DriftPayload struct {
	Goal    string   `json:"goal"`
	Signals []string `json:"signals"`
	Paths   []string `json:"paths"`
}

// MarshalJSON keeps signals and paths arrays rather than null.
func (p DriftPayload) MarshalJSON() ([]byte, error) {
	type wire DriftPayload
	w := wire(p)
	w.Signals = nonNil(w.Signals)
	w.Paths = nonNil(w.Paths)
	return json.Marshal(w)
}

// DriftResult is the question to put to the developer.
type DriftResult struct {
	Question string `json:"question"`
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

// Result is a successful response's result object, undecoded.
type Result json.RawMessage

// Decode unmarshals the result into v.
func (r Result) Decode(v any) error {
	if len(r) == 0 {
		return fmt.Errorf("lms: empty result")
	}
	if err := json.Unmarshal(r, v); err != nil {
		return fmt.Errorf("lms: decode result: %w", err)
	}
	return nil
}

// RuleCompileSchema is the extract schema that compiles one rule's text:
// prompts[0] is the text, prompts[1] (optional) the scope, prompts[2]
// (optional) the developer's corrections.
const RuleCompileSchema = "rule_compile"

// RuleCompilePromptVersion identifies the rule_compile prompt and schema. A
// lock entry records the version that compiled it, and a stored applicability
// class is keyed by the version that classified it, so changing the prompt
// reclassifies every rule without rewriting a lock entry that is still fresh.
const RuleCompilePromptVersion = "rule-compile-5"

// The applicability classes rule_compile assigns. An action rule limits what
// a single tool call may do; a workflow rule describes how a task is carried
// out over time; unclear is everything else.
const (
	ApplicabilityAction   = "action"
	ApplicabilityWorkflow = "workflow"
	ApplicabilityUnclear  = "unclear"
)

// ConditionNode is one node of a compiled condition. Node 0 is the root;
// all and any combine their children, not negates its one child, and call
// names one helper with string arguments.
type ConditionNode struct {
	Op       string   `json:"op"`
	Call     string   `json:"call,omitempty"`
	Args     []string `json:"args,omitempty"`
	Children []int    `json:"children,omitempty"`
}

// CompileExample is an example action the model proposes with the label it
// intends: breaks or ok.
type CompileExample struct {
	Action string `json:"action"`
	Expect string `json:"expect"`
}

// RuleCompileResult is the rule_compile extraction: a bounded condition of
// helper calls, or cannot_express, with a one-sentence explanation and a few
// example actions. The client renders and type-checks the condition; the
// model never writes an expression.
type RuleCompileResult struct {
	InterpretationVersion int              `json:"interpretation_version"`
	CannotExpress         bool             `json:"cannot_express"`
	Nodes                 []ConditionNode  `json:"nodes"`
	Explanation           string           `json:"explanation"`
	Examples              []CompileExample `json:"examples"`
	// Applicability is the rule's class; CommandTriggers are the command
	// prefixes an action rule applies to ("gh pr create"), none for every
	// action.
	Applicability   string   `json:"applicability,omitempty"`
	Subject         string   `json:"subject,omitempty"`
	CommandTriggers []string `json:"command_triggers,omitempty"`
}

// MarshalJSON keeps the lists arrays and stamps the interpretation version.
func (r RuleCompileResult) MarshalJSON() ([]byte, error) {
	type wire RuleCompileResult
	w := wire(r)
	w.InterpretationVersion = InterpretationVersion
	w.Nodes = nonNil(w.Nodes)
	w.Examples = nonNil(w.Examples)
	return json.Marshal(w)
}

// UnmarshalJSON rejects an answer from a helper that interprets differently.
func (r *RuleCompileResult) UnmarshalJSON(data []byte) error {
	type wire RuleCompileResult
	var w wire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	if w.InterpretationVersion != InterpretationVersion {
		return fmt.Errorf("unsupported rule compile interpretation version %d", w.InterpretationVersion)
	}
	*r = RuleCompileResult(w)
	return nil
}
