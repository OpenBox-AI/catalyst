package hookflow

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"log"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

// EnforcementVerdictWarn is the verdict of an enforcement record that lists
// the warnings a call went on with: warn rules it broke and, in notify mode,
// goal drift. It is not a governance verdict and never counts as a block:
// the review surfaces count only BLOCK, HALT and unanswered REQUIRE_APPROVAL.
const EnforcementVerdictWarn = "WARN"

// What a WARN finding is about.
const (
	WarnSourceRule = "rule"
	WarnSourceGoal = "goal"
)

// FindingResultDrift is a WARN finding's result for goal drift; a broken
// warn rule's result is a violation, as a block's is.
const FindingResultDrift = "drift"

// warnedFinding is one warning a call's answer, or a hold, told the agent,
// as its WARN record lists it.
type warnedFinding struct {
	id     string
	source string
	label  string
	result string
	reason string
}

// summary is the one line the developer is shown for the warning.
func (w warnedFinding) summary() string {
	if w.source == WarnSourceGoal {
		return "Off-goal change: " + w.reason
	}
	return `Rule "` + w.label + `" was broken: ` + w.reason
}

// warnID is a warning's stable id: the session, the call that carries it,
// what warned and the occurrence it is about (an earlier call's judgement,
// or this call's fingerprint).
func warnID(scope constraints.Scope, toolUseID, source, rule, revision, occurrence string) string {
	sum := sha256.Sum256([]byte(strings.Join([]string{scope.Provider, scope.SessionID, toolUseID, source, rule, revision, occurrence}, "\x00")))
	return "W-" + hex.EncodeToString(sum[:12])
}

// ruleWarned is the WARN finding for a warn rule's break of the call
// occurrence names, at subject.
func ruleWarned(scope constraints.Scope, toolUseID, occurrence string, r constraints.ActiveRule, subject string) warnedFinding {
	return warnedFinding{id: warnID(scope, toolUseID, WarnSourceRule, r.UID, r.RevisionUID, occurrence),
		source: WarnSourceRule, label: r.Label, result: "violation", reason: subject}
}

// goalWarned is the WARN finding for goal drift told in notify mode.
func goalWarned(scope constraints.Scope, toolUseID, occurrence, reason string) warnedFinding {
	return warnedFinding{id: warnID(scope, toolUseID, WarnSourceGoal, constraints.GoalItemID, "", occurrence),
		source: WarnSourceGoal, label: "goal", result: FindingResultDrift, reason: reason}
}

// subject is where the call acts, content-free: the first file it changes,
// its remote MCP action, or its tool. Unlike trigger it never quotes a
// command line.
func (f perCallFrame) subject() string {
	if t := f.trigger(); !strings.HasPrefix(t, "running `") {
		return t
	}
	return f.call.Input.Action.Tool
}

// judgedSubject is subject for an earlier call a judgement is about.
func judgedSubject(j constraints.PostJudgement) string {
	if len(j.WindowMembers) > 0 {
		return j.Trigger + " while these calls ran: " + strings.Join(j.WindowMembers, ", ") + " (writer uncertain)"
	}
	if strings.HasPrefix(j.Trigger, "running `") || j.Trigger == "" {
		return j.Tool
	}
	return j.Trigger
}

// exactRuleWarning is what the agent is told about a warn rule its call
// breaks: which rule and its words, then, with the answer of a call that goes
// on, that it goes on, or, as the reason of a call held once to say so (held),
// nothing about going on: the hold's own ending says it has not run.
func exactRuleWarning(r constraints.ActiveRule, trigger string, held bool) string {
	text := fmt.Sprintf("OpenBox rule %s: %s breaks %s.\n", r.Label, trigger, constraints.Quoted(TruncateBytes(oneLine(r.Text), 300)))
	if held {
		return text + "The rule is set to warn, not block, and the developer is told."
	}
	return text + "The rule is set to warn, so this call goes on and the developer is told.\n" +
		"Next: unless the developer asked for this, undo it and follow the rule."
}

// recordWarnings appends one WARN record to the enforcement sink listing
// warned, for the review surfaces and the desktop app's notifications. Like
// RecordEnforcement it is best-effort and content-free.
func recordWarnings(logger *log.Logger, scope constraints.Scope, warned []warnedFinding) {
	if len(warned) == 0 || scope.SessionID == "" {
		return
	}
	rec := EnforcementRecord{ModelOnly: devconfig.Standalone(), SessionID: scope.SessionID, Verdict: EnforcementVerdictWarn, Source: "local",
		Timestamp: time.Now().UTC().Format(time.RFC3339Nano)}
	for _, w := range warned {
		rec.Findings = append(rec.Findings, EnforcementFinding{FindingID: w.id, Label: w.label, Result: w.result,
			Source: w.source, Reason: TruncateBytes(w.reason, 300)})
	}
	line, err := json.Marshal(rec)
	if err != nil {
		logger.Printf("warning record skipped (marshal): %v", err)
		return
	}
	if err := AppendSegment(DefaultEnforcementPath(), line); err != nil {
		logger.Printf("warning record skipped: %v", err)
	}
}
