package hookflow

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"regexp"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// decisionFindingRef is local to one finding on one native action. Without an
// action id an invocation can record its own finding, but cannot join another
// invocation's tool result.
func (a TraceActivity) decisionFindingRef(category, rule, fingerprint string) string {
	return a.decisionFindingRefAt(correlationID(a.Correlation.ToolCallID), category, rule, fingerprint)
}

// decisionFindingRefAt is decisionFindingRef for the native action with id
// action: a repeated Catalyst hold reports the references of the tool call
// that first held the action (PersonalWarnDecision.Origin), so one held
// action keeps one finding until it is decided.
func (a TraceActivity) decisionFindingRefAt(action, category, rule, fingerprint string) string {
	if a.SessionRef == "" || a.InvocationID == "" || a.Correlation.ThreadID == "" {
		return ""
	}
	if action == "" {
		action = a.InvocationID
	}
	key := strings.Join([]string{a.Provider, a.SessionRef, a.Correlation.ThreadID, action, category, rule, fingerprint}, "\x00")
	digest := sha256.Sum256([]byte(key))
	return "F-" + hex.EncodeToString(digest[:12])
}

func (a TraceActivity) decisionFinding(ref, category, rule string) {
	if ref == "" || a.SessionRef == "" || a.Correlation.ThreadID == "" {
		return
	}
	a.Emit(trace.Record{Stage: trace.StageDecisionFinding, Outcome: "warn",
		Detail: map[string]any{"finding_ref": ref, "category": category, "rule_id": structuralLabel(rule), "mode": "warn"}})
}

// Link a direct denial to an explicit response from the agent that received it.
func (a TraceActivity) catalystDenialRefs(note string, checks []CatalystActionCheck) string {
	for _, check := range checks {
		if check.Verdict != catalystDeny || check.RuleUID == "" || check.Group == "security" {
			continue
		}
		category := "rule"
		switch check.Group {
		case "session":
			category = "constraint"
		case "goal":
			category = "goal"
		}
		ref := a.decisionFindingRef(category, check.RuleUID, "")
		if ref == "" {
			continue
		}
		a.Emit(trace.Record{Stage: trace.StageDecisionFinding, Outcome: "block",
			Detail: map[string]any{"finding_ref": ref, "category": category, "rule_id": structuralLabel(check.RuleUID), "mode": "block"}})
		note += "\nFinding " + ref + "."
	}
	return note
}

func decisionRefNote(note, ref string) string {
	if note == "" || ref == "" {
		return note
	}
	if line, rest, found := strings.Cut(note, "\n"); found {
		return line + " Finding " + ref + ".\n" + rest
	}
	return note + " Finding " + ref + "."
}

// Require an explicit first-person statement and a reference in the same
// sentence. Mere mentions, isolated references and third-person reports do
// not establish the coding agent's decision.
var decisionResponse = regexp.MustCompile(`(?i)^I (?:treated|considered|classified|dismissed) (?:OpenBox finding |finding )?((?:F|W)-[0-9a-f]{24}) as (?:a )?false positive(?:[.!]$| because (.+)$| and (?:continued|proceeded)[.!]?$|$)`)
var decisionChangedCourse = regexp.MustCompile(`(?i)^I (?:changed course|chose a different approach|did not proceed) (?:because of|in response to|after) (?:OpenBox finding |finding )?((?:F|W)-[0-9a-f]{24})(?:[.!]$| because (.+)$|$)`)

// ObserveDecisionResponse reads the provider's ordinary visible assistant
// reply. The same content-capture and privacy boundary applies to the matched
// decision as to the reply itself. It remains a local trace observation.
func (a TraceActivity) ObserveDecisionResponse(reply string, redact func(string) string, withheld bool) {
	if reply == "" || withheld || a.ContentPrivate || a.SessionRef == "" || a.Correlation.ThreadID == "" {
		return
	}
	capture, err := devconfig.ResolveContentCaptureFor(a.Provider)
	if err != nil || !capture {
		return
	}
	// Drop overlong replies to bound processing without accepting a partial
	// claim. Stop after a small number of unique references.
	const maxReply = 32 << 10
	if len(reply) > maxReply {
		return
	}
	type reportedDecision struct {
		outcome, reason string
	}
	byRef := make(map[string]reportedDecision)
	var refs []string
	inFence := false
	for line := range strings.SplitSeq(reply, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "\x60\x60\x60") || strings.HasPrefix(line, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		outcome := "agent_false_positive"
		match := decisionResponse.FindStringSubmatch(line)
		if match == nil {
			outcome = "agent_changed_course"
			match = decisionChangedCourse.FindStringSubmatch(line)
		}
		if match == nil {
			continue
		}
		ref := strings.ToUpper(match[1][:2]) + strings.ToLower(match[1][2:])
		reason := strings.TrimSpace(match[2])
		if previous, exists := byRef[ref]; exists {
			if previous.outcome != outcome {
				byRef[ref] = reportedDecision{}
			} else if previous.reason == "" {
				byRef[ref] = reportedDecision{outcome, reason}
			}
			continue
		}
		if len(refs) < 16 {
			refs = append(refs, ref)
			byRef[ref] = reportedDecision{outcome, reason}
		}
	}
	for _, ref := range refs {
		reported := byRef[ref]
		if reported.outcome == "" || reported.reason == "" {
			continue
		}
		r := a.Record(trace.Record{Stage: trace.StageDecisionResponse, Outcome: reported.outcome,
			Detail: map[string]any{"finding_ref": ref}})
		field := trace.CaptureField(TruncateBytes(RedactWith(redact, reported.reason), 320), true, true)
		r.Activity.Content = map[string]trace.ContentAvailability{"reason": field.Availability()}
		r.Detail["content"] = map[string]trace.ContentField{"reason": field}
		trace.Emit(r)
	}
}

var decisionNoticeRef = regexp.MustCompile(`(?m)^(?:OpenBox warning \[[^\n]{1,192}\] about [^\n]* )?Finding ([FW]-[0-9a-f]{24})(?:\.| for )`)

// ObserveDecisionOutput records which references reached the actual provider
// stdout. The adapter wraps its real writer, outside all warning queues and
// provider output caps, so partial and dropped warnings cannot create receipts.
func (a TraceActivity) ObserveDecisionOutput(stdout io.Writer) io.Writer {
	if a.InvocationID == "" || a.SessionRef == "" || a.Correlation.ThreadID == "" || stdout == nil {
		return stdout
	}
	return decisionOutput{stdout: stdout, activity: a}
}

type decisionOutput struct {
	stdout   io.Writer
	activity TraceActivity
}

func (o decisionOutput) Write(line []byte) (int, error) {
	n, err := o.stdout.Write(line)
	if err != nil || n != len(line) || len(line) > 64<<10 || !bytes.Contains(line, []byte("Finding ")) {
		return n, err
	}
	var response struct {
		SystemMessage      string `json:"systemMessage"`
		HookSpecificOutput struct {
			AdditionalContext        string `json:"additionalContext"`
			PermissionDecision       string `json:"permissionDecision"`
			PermissionDecisionReason string `json:"permissionDecisionReason"`
		} `json:"hookSpecificOutput"`
	}
	if json.Unmarshal(line, &response) != nil {
		return n, err
	}
	seen := make(map[string]bool)
	record := func(context, recipient string) {
		for _, match := range decisionNoticeRef.FindAllStringSubmatch(context, -1) {
			ref := match[1]
			if seen[ref] {
				continue
			}
			seen[ref] = true
			o.activity.Emit(trace.Record{Stage: trace.StageDecisionNotice, Outcome: recipient,
				Detail: map[string]any{"finding_ref": ref}})
		}
	}
	if h := response.HookSpecificOutput; h.PermissionDecision == DecisionDeny && (strings.HasPrefix(h.PermissionDecisionReason, personalWarnHoldPrefix) || strings.HasPrefix(h.PermissionDecisionReason, "DENY — ")) {
		record(h.PermissionDecisionReason, "model")
	}
	record(response.HookSpecificOutput.AdditionalContext, "model")
	record(response.SystemMessage, "developer")
	return n, err
}
