package hookflow

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"regexp"
	"strings"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lmstrace"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// HandoffMarker explicitly distinguishes a proposed completion from a clarification.
const HandoffMarker = "[Catalyst handoff]"

// A plain declaration covers clients without a structured completion signal.
// Other languages and ambiguous summaries can use the explicit marker.
var completionStatement = regexp.MustCompile(`(?i)^(?:(?:done|finished|completed)[.!]|(?:the |this )?(?:task|implementation|work|update) is (?:complete|finished|done)[.!]|i(?: have|'ve)? (?:finished|completed) (?:the|this|your) [^?!\n]{1,160}[.!])$`)

// A marker is a proposal only when the agent is handing work back. A
// request for input must leave the current correction opportunity intact.
var inputRequest = regexp.MustCompile(
	`(?im)(?:^|[.!][ \t]+)[ \t*#>-]*(?:(?:(?:can|could|would|will) you )?(?:please |kindly )?` +
		`(?:approve|confirm|clarify|advise|choose|let (?:me|us) know|(?:provide|give|share|send) (?:your |me )?(?:feedback|thoughts|input))\b|` +
		`(?:i(?:’m|'m| am|’d|'d| would)? |we (?:are )?)?(?:need|awaiting|waiting for|appreciate) (?:your )?(?:approval|confirmation|clarification|feedback|input)\b)` +
		`|\b(?:ready|submitted|pending|waiting) (?:for )?your (?:approval|confirmation|feedback|input)\b`)
var questionEnd = regexp.MustCompile(`[?？][*_~]*([[:space:]]|$)`)

func proposesHandoff(message string) bool {
	message, marked := strings.CutSuffix(strings.TrimSpace(message), HandoffMarker)
	message = strings.TrimSpace(message)
	if questionEnd.MatchString(message) || inputRequest.MatchString(message) {
		return false
	}
	if marked {
		return true
	}
	first, _, _ := strings.Cut(message, "\n")
	last := message[strings.LastIndex(message, "\n")+1:]
	lower := strings.ToLower(message)
	if strings.Contains(message, "?") || strings.Contains(lower, "still need") || strings.Contains(lower, "not finished") || strings.Contains(lower, "not complete") {
		return false
	}
	return completionStatement.MatchString(strings.TrimSpace(first)) || completionStatement.MatchString(strings.TrimSpace(last))
}

// TraceRuleReview takes only structural identifiers, never rule or tool content.
func TraceRuleReview(scope constraints.Scope, outcome, ref string) {
	if scope.RuleDecisionsOnly {
		return
	}
	lmstrace.Timeline(trace.Record{Provider: scope.Provider, SessionID: scope.SessionID, SessionRef: "sref1_" + scope.Key(), Stage: "catalyst.rule.review", Outcome: outcome, Detail: map[string]any{"reference": ref}})
}

func RuleHandoffStop(ctx context.Context, logger *log.Logger, out io.Writer, ev StopEvent) bool {
	if ev.Hook != "Stop" || ev.Scope.SessionID == "" || !localConstraintsOn() {
		return false
	}
	if !proposesHandoff(ev.LastAssistantMessage) {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, handoffTimeout)
	defer cancel()
	var reason string
	var event, reference string
	_, err := constraints.UpdateCtx(ctx, ev.Scope, func(s *constraints.State) error {
		f := &s.FollowThrough
		fresh := refreshHandoff(ctx, s, ev.Scope.RuleDecisionsOnly, ev.CaptureContent && !ev.Scope.RuleDecisionsOnly && !TraceActivityFrom(ctx).ContentPrivate)
		binding := constraints.HandoffBinding(*s)
		if fresh == nil && len(constraints.OutstandingObligations(*s)) == 0 {
			if len(f.Items) > 0 {
				event, reference = "evidence_checked", binding
			}
			f.PendingRepair = ""
			f.Pending = ""
			return nil
		}
		if fresh != nil || binding == "" {
			binding = "unverified"
		}
		if f.PendingRepair != "" || (f.Pending != "" && f.Pending != "unverified") {
			if f.Pending != binding {
				event, reference = "developer_decision_pending", binding
			}
			f.Pending = binding
			return nil
		}
		f.PendingRepair = binding
		f.Pending = ""
		event, reference = "correction_requested", binding
		reason = "Catalyst needs you to review the following checks before finishing."
		if fresh != nil {
			reason += "\nCatalyst could not verify the current rules and checkout. " + fresh.Error()
		}
		showLabels := !ev.Scope.RuleDecisionsOnly && !TraceActivityFrom(ctx).ContentPrivate
		if summary := ReviewSummary(groupReviews(constraints.OutstandingObligations(*s), showLabels)); summary != "" {
			reason += "\n" + summary
		}
		if ev.Scope.RuleDecisionsOnly {
			reason += "\nRecording is off for this session. It is hidden from Decisions. Correct the outstanding rules in this session before handing off."
		}
		return nil
	})
	if err != nil {
		logger.Printf("rule handoff unavailable: %v", err)
		if ev.StopHookActive {
			return false
		}
		packet := []byte("{\"decision\":\"block\",\"reason\":\"Catalyst could not save the handoff review. Completion is unverified. Retry the handoff after session storage is available.\"}\n")
		if ev.MaxLineBytes > 0 && len(packet) >= ev.MaxLineBytes {
			return false
		}
		n, writeErr := out.Write(packet)
		return writeErr == nil && n == len(packet)
	}
	if reason == "" {
		if event != "" {
			TraceRuleReview(ev.Scope, event, reference)
		}
		return false
	}
	if len(reason) > 3600 {
		reason = string([]rune(strings.ToValidUTF8(reason[:3500], ""))) + "\nOpen session details for all outstanding rules."
	}
	body, _ := json.Marshal(map[string]string{"decision": "block", "reason": reason})
	packet := append(body, '\n')
	if ev.MaxLineBytes > 0 && len(packet) >= ev.MaxLineBytes {
		err = io.ErrShortBuffer
	} else {
		var n int
		n, err = out.Write(packet)
		if err == nil && n != len(packet) {
			err = io.ErrShortWrite
		}
	}
	if err != nil {
		// A failed delivery cannot consume the single correction opportunity.
		_, rollbackErr := constraints.Update(ev.Scope, func(s *constraints.State) error {
			if s.FollowThrough.PendingRepair == reference && s.FollowThrough.Pending == "" {
				s.FollowThrough.PendingRepair = ""
				s.FollowThrough.Pending = "unverified"
			}
			return nil
		})
		logger.Printf("handoff output unavailable: %v (receipt rollback: %v)", err, rollbackErr)
		return false
	}
	TraceRuleReview(ev.Scope, event, reference)
	return true
}
