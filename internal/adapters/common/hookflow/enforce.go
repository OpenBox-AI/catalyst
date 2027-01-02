package hookflow

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/check"
)

const maxIdentLen = 512

// CapIdent bounds an identifier to maxIdentLen runes.
func CapIdent(s string) string {
	r := []rune(s)
	if len(r) <= maxIdentLen {
		return s
	}
	return string(r[:maxIdentLen])
}

// OutputContract is the provider-specific half of enforcement.
type OutputContract interface {
	// ApprovalDecision is what a REQUIRE_APPROVAL verdict becomes. Codex rejects
	// `ask` outright, and its no-decision fallthrough auto-runs the tool under
	// approval_policy=never, so it maps to `deny`; strictly tighter, never a
	// silent proceed.
	ApprovalDecision() string

	// ContentFieldKeys names the tool_input fields that may hold a redactable
	// body, in the same precedence order the adapter's own reader uses.
	ContentFieldKeys() []string

	// Render turns a mapped decision plus an optional redacted tool input into
	// the exact bytes to write, and reports what was applied. Implementations
	// must never emit a response that loosens what the tool would otherwise do
	// (tighten-only).
	Render(decision, reason string, updatedInput json.RawMessage) (line []byte, applied string)
}

// ApplyResult is what the apply leg actually did, so the audit can record the
// truth instead of re-deriving it.
type ApplyResult struct {
	Warned bool
	// Decision is the provider literal that was applied; "" means proceed.
	Decision string
	// Redacted reports that a rewritten tool input was emitted.
	Redacted bool
	// Used in-process by the observer to bind a completion to the exact
	// replacement that this hook rendered. Registries keep only its digest.
	rewrittenInput *json.RawMessage
	// Emitted reports that anything was written at all.
	Emitted bool
	// Refused reflects the verdict even if the provider response could
	// not be written. Output failure never authorizes a state transition.
	Refused bool
	// Local evidence only; legacy return semantics above remain unchanged.
	WriteState    string
	BytesExpected int
	BytesWritten  int
}

// DecisionDeny is the one decision literal every provider spells the same way.
const DecisionDeny = "deny"

// DecisionHalt is the session-terminating decision: deny this call AND stop
// the session (Claude Code: `continue:false` + the deny; a provider with no
// session-stop lever renders its strongest per-call refusal instead; Codex
// maps it to deny).
const DecisionHalt = "halt"

// ApplyDecision writes the provider's hook response for a decision and reports
// what was applied. On the proceed path with nothing to say it writes nothing,
// byte-identical to observe. It never wedges a tool call: a nil stdout or any
// marshal/write fault degrades to proceed.
//
// A proceed whose input the local redaction rewrote names the rule that
// rewrote it: as the reason (the contract decides whether its answer carries
// one), as the agent's additionalContext and as a developer warning, each
// only where the provider's contract accepts it on that answer.
func ApplyDecision(stdout io.Writer, dec decision.Decision, localRedaction bool, origInput json.RawMessage, c OutputContract) ApplyResult {
	d, reason := MapVerdict(dec.Evaluation, c)
	if d == DecisionHalt && !dec.SessionHalt {
		d = DecisionDeny
	}
	result := ApplyResult{Refused: d != "", WriteState: "not_rendered"}
	if stdout == nil {
		return result // nowhere to write
	}

	var updated json.RawMessage
	rewriteNote := ""
	if d == "" {
		keys := c.ContentFieldKeys()
		updated = ApplyInputRedaction(dec, localRedaction, origInput, keys)
		if len(updated) > 0 {
			var warning Notice
			before := contentFieldValue(origInput, keys)
			rewriteNote, warning = redactionRewrite(provenRedaction(dec, before), before)
			reason = rewriteNote
			c = WithNotice(c, withEarlierWarning(innerNotice(c), warning))
		}
	} else {
		c = withDefaultNotice(c, verdictNotice(dec, d))
	}

	line, applied := c.Render(d, reason, updated)
	if _, free := contextFree(c); rewriteNote != "" && !free {
		// Only into the answer the contract rendered: context alone would
		// read as a rewrite that never happened.
		line = attachContext(line, "", rewriteNote)
	}
	if len(line) == 0 {
		result.WriteState = "empty"
		return result
	}
	n, err := stdout.Write(append(line, '\n'))
	result.WriteState, result.BytesExpected, result.BytesWritten = applicationWrite(len(line)+1, n, err)
	if err != nil {
		return result // preserve the refusal even if the host cannot receive it
	}
	result.Decision, result.Redacted, result.Emitted = applied, len(updated) > 0, true
	if result.Redacted && result.WriteState == "complete" {
		result.rewrittenInput = &updated
	}
	return result
}

func applicationWrite(expected, written int, err error) (string, int, int) {
	state := "complete"
	if err != nil {
		state = "failed"
	}
	if written != expected {
		state = "partial"
		if written == 0 {
			state = "failed"
		}
	}
	return state, expected, written
}

// MaxCommandLen bounds the shell command carried on the local decision
// request, measured in bytes (not runes) so the marshaled DecisionRequest
// stays small even after JSON escaping expands control bytes (up to ×6); a
// rune cap would let an adversarial multibyte/control-heavy command overrun
// the intended bound. 8 KiB is ample: the command is only a policy match axis
// (not redacted), and Bash commands are far smaller in practice.
const MaxCommandLen = 8 << 10 // 8 KiB (bytes)

// MaxRedactBody bounds the body handed to the in-process secret detector, to
// keep a slow scan off the hot path.
//   - The file path (buildDecisionRequest) skips: over the cap, Content stays
//     nil and the tool proceeds unredacted (fail-open).
//   - The telemetry path (RedactText) truncates and then scans.
const MaxRedactBody = 512 << 10 // 512 KiB (bytes)

// MaxJSONCompareBytes bounds the jsonEqual double-parse. 256 KiB is ample for
// any real tool_input.
const MaxJSONCompareBytes = 256 << 10 // 256 KiB (bytes)

// redact is RedactText with a fresh redactor.
func redact(s string) string { return RedactText(decision.NewRedactor(), s) }

// RedactText redacts a content body for secrets before it is attached to an
// event.
//   - The file path must not truncate because the redacted body is replayed
//     into the developer's actual write; a short reconstruction corrupts the
//     file.
//   - Skipping was fail-open on the one in-transit control, and it left a real
//     hole: the client caps at 65536 runes (capBody), which is at most 256 KiB
//     of UTF-8; strictly less than this 512 KiB cap.
func RedactText(r *decision.Redactor, s string) string {
	if r == nil {
		return s
	}
	if len(s) > MaxRedactBody {
		s = TruncateBytes(s, MaxRedactBody)
	}
	out, _, _ := r.RedactText(s)
	return out
}

// TruncateBytes cuts s to at most n bytes on a rune boundary, so a truncated
// body is still valid UTF-8 (a split rune would land on the wire as U+fffd and
// could break a JSON body the caller is carrying).
func TruncateBytes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// NewDecider builds the local step that runs before the evaluation: secret
// redaction, and nothing else.
func NewDecider() decision.Decider { return decision.NewRedactor() }

// ApplyFailurePolicy is the Go analog of the SDK's _handle_api_error, applied
// between obtain and apply.
//   - Fail-open (default): a fail-open decision stays VerdictUnknown →
//     mapVerdict emits nothing → proceed (byte-identical to observe).
//   - A real verdict (dec.FailOpen==false) under either policy: the failure
//     policy governs only the evaluation-unavailable case, never a real
//     ALLOW/constrain/BLOCK answer; a loaded-bundle decider's allow still
//     proceeds under fail-closed.
func ApplyFailurePolicy(dec decision.Decision, policy FailurePolicy) decision.Decision {
	if !dec.FailOpen || policy != FailClosed {
		return dec
	}
	dec.Evaluation.Verdict = client.VerdictHalt
	dec.Evaluation.Reason = failClosedReason(dec.Evaluation.Reason, dec.Class)
	return dec
}

// disabledAgentReason is the denial for an agent core refuses as disabled. It
// names the agent and the remedy, because the generic sentence below reads as
// an outage and sends the developer to wait for one.
const disabledAgentReason = "request denied; this tool's OpenBox agent is disabled (your Developer role may have " +
	"been removed). Ask an OpenBox admin to restore it, then run `openbox doctor`."

// failClosedReason the cause is the decider's internal diagnostic (empty on a
// cold-start fail-open today) and class the failure class behind it; both
// fixed, content-free strings, never tool content (INV-2).
func failClosedReason(cause, class string) string {
	if class == client.ClassAgentInactive {
		return disabledAgentReason
	}
	r := "request denied; no governance decision could be obtained and this session is fail-closed"
	if cause != "" {
		r += " (" + cause + ")"
	}
	return r
}

// CapCommand bounds the local-only command to MaxCommandLen bytes, truncating
// at a UTF-8 rune boundary so a multibyte rune is never split (which would
// corrupt the JSON string).
func CapCommand(s string) string {
	return TruncateBytes(s, MaxCommandLen)
}

// CompactAny drops empty-string values from an attribute map (absent-when-
// unknown, like the Mapper's compact) and returns nil when nothing is left, so
// the request carries no empty axes for a policy to spuriously not-match on.
func CompactAny(m map[string]any) map[string]any {
	if len(Compact(m)) == 0 {
		return nil
	}
	return m
}

// LogEnforceDecision emits one terse, secret-free (INV-1) and content-free
// (INV-2) diagnostic line for an obtained enforce decision; verdict / source /
// fail_open / stale only, never the command, file path, or reason free text.
func LogEnforceDecision(logger *log.Logger, toolName string, dec decision.Decision, policy FailurePolicy) {
	verdict := string(dec.Evaluation.Verdict)
	if verdict == "" {
		verdict = "UNKNOWN" // VerdictUnknown (""); a fail-open / unevaluated decision
	}
	logger.Printf("enforce decision: tool=%s verdict=%s would_block=%t source=%s fail_open=%t policy=%s session_halt=%t",
		CapIdent(toolName), verdict, dec.Evaluation.WouldBlock(), OrDash(dec.Source), dec.FailOpen, policy, dec.SessionHalt)
}

// ApplyInputRedaction turns a local redaction (secret detection) into the
// Claude Code `updatedInput` to emit, or nil to emit nothing.
//   - Local redaction is on (secret detection [default on] or content
//     capture).
//   - The Decision carries a non-empty RedactedContent.FileText.
//   - The rewrite replaces only the values check.Act rewrites: proven ones
//     (provenRedaction) that the changed file does not hold yet. An inferred value stays as the agent wrote it, so a
//     body with nothing proven in it is not rewritten at all.
//   - Reconstructing the original tool_input with only the content field
//     replaced produces a valid object that differs from the original.
//
// The egress copy is not this: it is the decision's own RedactedContent,
// every value replaced whatever its grade.
func ApplyInputRedaction(dec decision.Decision, localRedaction bool, origInput json.RawMessage, contentFieldKeys []string) json.RawMessage {
	if !localRedaction {
		return nil
	}
	red := provenRedaction(dec, contentFieldValue(origInput, contentFieldKeys)).RedactedContent
	if red == nil || red.FileText == "" {
		return nil
	}
	rebuilt := RedactToolInput(origInput, red.FileText, contentFieldKeys)
	if len(rebuilt) == 0 {
		return nil // no recognized content field / unparseable original → skip
	}
	if jsonEqual(rebuilt, origInput) {
		return nil // redaction changed nothing after reconstruction → no-op
	}
	return rebuilt
}

// provenRedaction is dec with its redaction narrowed to what the local
// rewrite may put on disk: of the values the detector replaced in before
// (the content field the decider scanned), only those check.Act rewrites
// stay replaced, and RedactionCategories names only their categories. A
// value the detector replaced but the alignment cannot locate stays
// replaced, with everything after it: the rewrite never guesses the agent's
// bytes. dec itself, the egress copy, is not changed.
func provenRedaction(dec decision.Decision, before string) decision.Decision {
	red := dec.RedactedContent
	if red == nil || red.FileText == "" {
		return dec
	}
	kept, partial := map[string]bool{}, false
	rewrite := func(s decision.Span) bool {
		if !s.Located {
			partial = true // it and everything after it stay replaced
			return true
		}
		if rewritesSpan(s) && !inFile(dec, s) {
			kept[s.Category] = true
			return true
		}
		return false
	}
	text := decision.Rewrite(before, red.FileText, dec.RedactionCategories, rewrite)
	if text == red.FileText {
		return dec
	}
	var cats []string
	for _, c := range dec.RedactionCategories {
		if partial || kept[c] {
			cats = append(cats, c)
		}
	}
	out := dec
	out.RedactedContent = &client.Content{FileText: text}
	out.RedactionCategories = cats
	return out
}

func rewritesSpan(s decision.Span) bool {
	return !s.Located || check.Act(check.ActRewrite, check.Grade(s.Grade), "", false) == check.ActRewrite
}

// inFile reports a value that the file already holds. Replacing it would
// protect nothing and could destroy the developer's only copy.
func inFile(dec decision.Decision, s decision.Span) bool {
	if dec.InFile == nil {
		return false
	}
	held, _ := dec.InFile(s)
	return held
}

// mayLoseSecret reports a rewrite that could replace a value the file already
// holds, because the file could not be compared with the change.
func mayLoseSecret(dec decision.Decision, before string) bool {
	if before == "" || dec.InFile == nil || dec.RedactedContent == nil || dec.RedactedContent.FileText == "" {
		return false
	}
	return slices.ContainsFunc(decision.Spans(before, dec.RedactedContent.FileText, dec.RedactionCategories), func(s decision.Span) bool {
		if !rewritesSpan(s) {
			return false
		}
		_, known := dec.InFile(s)
		return !known
	})
}

// RedactToolInput rebuilds a tool_input object with only the recognized
// content field replaced by redactedBody, preserving every other field byte-
// for-byte.
func RedactToolInput(origInput json.RawMessage, redactedBody string, contentFieldKeys []string) json.RawMessage {
	if len(origInput) == 0 {
		return nil
	}
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(origInput, &obj); err != nil || len(obj) == 0 {
		return nil // not a (non-empty) object → nothing safe to reconstruct
	}
	key, _ := contentField(obj, contentFieldKeys)
	if key == "" {
		return nil // no recognized non-empty content field to redact
	}
	val, err := json.Marshal(redactedBody)
	if err != nil {
		return nil
	}
	obj[key] = val
	out, err := json.Marshal(obj)
	if err != nil {
		return nil
	}
	return out
}

// contentField is the first of keys that holds a non-empty string in obj,
// and that string: the body fileText reads and RedactToolInput rewrites.
func contentField(obj map[string]json.RawMessage, keys []string) (key, value string) {
	for _, k := range keys {
		raw, ok := obj[k]
		if !ok {
			continue
		}
		var s string
		if err := json.Unmarshal(raw, &s); err != nil || s == "" {
			continue // absent / non-string / empty → not what fileText() would read
		}
		return k, s
	}
	return "", ""
}

// contentFieldValue is contentField of a raw tool_input, or "" when it is
// not an object.
func contentFieldValue(input json.RawMessage, keys []string) string {
	var obj map[string]json.RawMessage
	if json.Unmarshal(input, &obj) != nil {
		return ""
	}
	_, v := contentField(obj, keys)
	return v
}

func jsonEqual(a, b json.RawMessage) bool {
	if len(a) == 0 || len(b) == 0 {
		return false
	}
	if len(a) > MaxJSONCompareBytes || len(b) > MaxJSONCompareBytes {
		return false // oversized → not-equal (apply the redaction); bound the re-parse
	}
	ca, err1 := canonicalJSON(a)
	cb, err2 := canonicalJSON(b)
	if err1 != nil || err2 != nil {
		return false
	}
	return bytes.Equal(ca, cb)
}

func canonicalJSON(raw json.RawMessage) ([]byte, error) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return json.Marshal(v)
}

// MapVerdict is the SDK enforce_verdict cascade ported to Claude Code
// decisions, in the same priority order.
//   - HALT → halt (the SDK terminates the workflow; here the provider's
//     session-stop shape; ApplyDecision downgrades it to deny unless the
//     decision is marked session-halting).
//   - BLOCK → deny (the SDK raises a non-retryable block).
//   - A failed guardrail validation → deny, checked after HALT/BLOCK but
//     before approval and independent of the verdict value; exactly as the
//     SDK, so a guardrail failure is never silently swallowed by an approval
//     flow.
func MapVerdict(e client.Evaluation, c OutputContract) (decision, reason string) {
	switch e.Verdict {
	case client.VerdictHalt:
		return DecisionHalt, GovReason(e, "action halted by OpenBox governance policy")
	case client.VerdictBlock:
		return DecisionDeny, GovReason(e, "action blocked by OpenBox governance policy")
	}
	if g := e.Guardrail; g != nil && !g.Passed {
		return DecisionDeny, GuardrailReason(g)
	}
	if e.SelfApproval() {
		// The developer's own acknowledgement resolves it: a deny naming the
		// findings and their replies, never the host's approval prompt, which
		// would ask the developer to approve a request no admin will see.
		return DecisionDeny, GovReason(e, "this change needs your acknowledgement per your organization's rules")
	}
	if e.Verdict == client.VerdictRequireApproval {
		return c.ApprovalDecision(), ApprovalReason(e)
	}
	return "", ""
}

// verdictNotice is what the developer is told about a refusal mapped from
// core's verdict: which check stopped the call and the policy or approval
// to look up. A refusal because no verdict could be obtained (fail-closed)
// names that, not a policy: there was none.
func verdictNotice(dec decision.Decision, d string) Notice {
	e := dec.Evaluation
	n := Notice{Kind: NoticeBlock, Cause: "governance policy", Ref: e.PolicyID, Detail: e.Reason}
	if d == DecisionHalt {
		n.Kind = NoticeHalt
	}
	switch {
	case dec.FailOpen && dec.Class == client.ClassAgentInactive:
		n.Cause, n.Ref = "this tool's OpenBox agent is disabled", ""
	case dec.FailOpen:
		n.Cause, n.Ref = "no governance decision (fail-closed)", ""
	case e.Verdict == client.VerdictHalt || e.Verdict == client.VerdictBlock:
	case e.Guardrail != nil && !e.Guardrail.Passed:
		n.Cause, n.Detail = "guardrails "+ReasonTypes(e.Guardrail.Reasons), ""
	case e.SelfApproval():
		n.Cause = "needs your acknowledgement"
	case e.Verdict == client.VerdictRequireApproval:
		n.Cause = "needs approval"
		if ref := e.ApprovalRef(); ref != "" {
			n.Ref = ref
		}
	}
	return n
}

// ApprovalReason builds the local, content-free permissionDecisionReason shown
// on the CC `ask` prompt for a REQUIRE_APPROVAL verdict.
func ApprovalReason(e client.Evaluation) string {
	msg := GovReason(e, "this action requires human approval per OpenBox governance policy")
	if ref := e.ApprovalRef(); ref != "" {
		msg += " (approval: " + ref + ")"
	}
	return msg
}

// GovReason builds the local, content-free permissionDecisionReason shown to
// the developer for a deny/ask. It is shown on this machine only (stdout →
// Claude Code) and is never egressed.
func GovReason(e client.Evaluation, fallback string) string {
	reason := e.Reason
	if reason == "" {
		reason = fallback
	}
	msg := "OpenBox governance: " + reason
	if e.PolicyID != "" {
		msg += " (policy: " + e.PolicyID + ")"
	}
	return msg
}

// GuardrailReason renders a guardrail-failure deny reason from the category
// types only (e.g. "[pii,secrets]"); never the guardrail reason free text,
// which can describe detected content (INV-2).
func GuardrailReason(g *client.GuardrailResult) string {
	return "OpenBox guardrails validation failed " + ReasonTypes(g.Reasons)
}

// DefaultEnforcementPath is the configured enforcement audit sink, a sibling
// of the advisory sink (~/.config/openbox/enforcements.jsonl), overridable via
// OPENBOX_ENFORCEMENT_FILE (tests point it at a temp file). Records go to its
// dated segments beside it (SegmentPath); read them with Segments.
func DefaultEnforcementPath() string {
	if p := os.Getenv(devconfig.EnvEnforcementFile); p != "" {
		return p
	}
	return filepath.Join(openboxConfigDir(), "enforcements.jsonl")
}

// RecordEnforcement appends one enforcement-decision audit line for an applied
// decision. It is best-effort and off the blocking path: it runs after the
// stdout decision is already written, and any failure (marshal / mkdir / open
// / write) is logged to stderr and swallowed, never surfaced (INV-3).
func RecordEnforcement(logger *log.Logger, sessionID, toolKind string, dec decision.Decision, res ApplyResult) {
	rec := EnforcementRecord{
		SessionID:       sessionID,
		ToolKind:        toolKind,
		Verdict:         string(dec.Evaluation.Verdict),
		WouldBlock:      dec.Evaluation.WouldBlock(),
		AppliedDecision: res.Decision,
		Source:          dec.Source,
		FailOpen:        dec.FailOpen,
		PolicyID:        dec.Evaluation.PolicyID,
		ApprovalRef:     dec.Evaluation.ApprovalRef(), // correlates an ask to the governance approval; id only, no content
		Timestamp:       time.Now().UTC().Format(time.RFC3339Nano),
		Reason:          dec.Evaluation.Reason, // verbatim policy-authored reason; never the GovReason stdout framing
		Constraints:     dec.Evaluation.Constraints,
	}
	if res.Warned {
		rec.ModelOnly = true
		rec.Verdict = EnforcementVerdictWarn
		rec.AppliedDecision = "warn"
		rec.Reason = redact(rec.Reason)
		rec.ApprovalRef = ""
	}
	if g := dec.Evaluation.Guardrail; g != nil {
		rec.GuardrailCategories = ReasonTypeCategories(g.Reasons) // category types only (INV-2)
	}
	if cd := dec.Evaluation.ConstraintDecision; cd != nil {
		findings := cd.Unresolved
		if res.Warned {
			findings = append(append([]client.ConstraintFinding{}, findings...), cd.Advisory...)
		}
		for _, f := range findings {
			rec.Findings = append(rec.Findings, EnforcementFinding{FindingID: f.FindingID, Label: f.Label, Result: f.Result, Path: f.Path})
		}
	}
	if res.Redacted {
		rec.Redacted = true
		rec.RedactionCategories = dec.RedactionCategories // category names only (INV-2)
	}
	traceGateVerdict(sessionID, toolKind, rec.Verdict, rec.Source, rec.FailOpen, rec.AppliedDecision, rec.Redacted, rec.RedactionCategories, rec.PolicyID, dec.Class)
	line, err := json.Marshal(rec)
	if err != nil {
		logger.Printf("enforcement record skipped (marshal): %v", err)
		return
	}
	if err := AppendSegment(DefaultEnforcementPath(), line); err != nil {
		logger.Printf("enforcement record skipped: %v", err)
	}
}

// EnforcementRecord is one line in the enforcement audit sink: the governance
// decision that was actually applied to a tool call; distinct from an Advisory
// record, which captures what OpenBox would enforce on the observe/flush path.
//
// It carries the policy-authored reason (Reason, verbatim from
// client.Evaluation.Reason) and a generated Timestamp, so a denial is
// diagnosable from this one file instead of joining reason (stdout) and clock
// (elsewhere). It still never carries the tool content, the guardrail
// reason free text, or a secret: Reason is the top-level, policy-authored
// string already written to stdout on every deny/ask (never the tool
// command/file/output content); the *nested* client.GuardrailReason.Reason
// can quote scanned content and stays excluded on purpose — only its category
// types are recorded, via GuardrailCategories below (INV-2).
type EnforcementRecord struct {
	ModelOnly           bool             `json:"model_only,omitempty"`
	SessionID           string           `json:"session_id"`
	ToolKind            string           `json:"tool_kind,omitempty"`
	Verdict             string           `json:"verdict"`
	WouldBlock          bool             `json:"would_block"`
	AppliedDecision     string           `json:"applied_decision,omitempty"` // deny|ask|block|halt|"" (proceed); the provider literal that was applied
	Source              string           `json:"source,omitempty"`
	FailOpen            bool             `json:"fail_open"`
	Stale               bool             `json:"stale,omitempty"`
	PolicyID            string           `json:"policy_id,omitempty"`
	ApprovalRef         string           `json:"approval_ref,omitempty"` // server correlation id for a REQUIRE_APPROVAL (INV-2 safe); see client.Evaluation.ApprovalRef
	Timestamp           string           `json:"ts"`                     // generated, UTC, RFC3339Nano; always present (not omitempty)
	Reason              string           `json:"reason,omitempty"`       // verbatim client.Evaluation.Reason; policy-authored, never content-derived
	Constraints         []map[string]any `json:"constraints,omitempty"`
	GuardrailCategories []string         `json:"guardrail_categories,omitempty"`
	// Redacted / RedactionCategories record a Tier-1 redact-and-continue: whether
	// the tool body was rewritten and which secret categories fired (aws_key,
	// entropy, …); content-free (INV-2): category names only, never the secret or
	// the body.
	Redacted            bool     `json:"redacted,omitempty"`
	RedactionCategories []string `json:"redaction_categories,omitempty"`
	// Findings are the authored-rule findings the verdict waited on, so the
	// review surfaces can name the rule and the file a block was for.
	Findings []EnforcementFinding `json:"findings,omitempty"`
}

// EnforcementFinding is one authored-rule finding of an applied decision: the
// rule's label, what was found and the file it was found in. Content-free:
// the label is authored, the path is structural.
type EnforcementFinding struct {
	FindingID string `json:"finding_id"`
	Label     string `json:"label"`
	Result    string `json:"result"`
	Path      string `json:"path,omitempty"`
	// Source and Reason are set on a WARN record's findings: what warned
	// (WarnSourceRule or WarnSourceGoal) and one content-free line saying
	// where (a file path, an MCP server and tool, or a tool name; never a
	// command line or a model's words).
	Source string `json:"source,omitempty"`
	Reason string `json:"reason,omitempty"`
}
