package hookflow

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"slices"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

var claimFirstChange = claimRunReminders

// Reminders need an identified local write. Goal and enforcement checks
// also consider remote actions and commands with unknown effects.
func reminderFileChange(in PerCallInput, changes []constraints.FileChange) bool {
	if text, ok := safety.TypedShellText(in.Tool, in.Input); ok {
		typed, _ := json.Marshal(map[string]string{"command": text})
		changes = constraints.Normalise("Bash", typed, in.Cwd, nil)
	}
	return slices.ContainsFunc(changes, func(c constraints.FileChange) bool {
		return c.Coverage == constraints.CoverageFull || c.Coverage == constraints.CoveragePathOnly
	})
}

// A provider without native turn IDs uses the developer run. Existing unscoped
// receipts continue to count for the rest of the run in which they were saved.
func reminderReceipt(nativeTurn, uid string) string {
	if nativeTurn == "" {
		return uid
	}
	return "turn:" + constraints.TextHash(nativeTurn+"\x00"+uid)
}

func reminderWasTold(told []string, nativeTurn, uid string) bool {
	return slices.Contains(told, uid) || slices.Contains(told, reminderReceipt(nativeTurn, uid))
}

// The session store serializes competing hook processes. A prompt that
// started a different turn while this action was being evaluated owns its
// own first-change reminder.
func claimRunReminders(ctx context.Context, scope constraints.Scope, turn time.Time, nativeTurn string, due []constraints.RuleReminder) ([]constraints.RuleReminder, error) {
	if turn.IsZero() {
		return nil, nil
	}
	var claimed []constraints.RuleReminder
	_, err := constraints.UpdateCtx(ctx, scope, func(s *constraints.State) error {
		if s.Recovery != nil || !turn.Equal(s.Run.StartedAt) {
			return nil
		}
		for _, r := range due {
			if !reminderWasTold(s.Run.RemindersTold, nativeTurn, r.UID) {
				s.Run.RemindersTold = append(s.Run.RemindersTold, reminderReceipt(nativeTurn, r.UID))
				claimed = append(claimed, r)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return claimed, nil
}

func writeReminderHold(stdout io.Writer, logger *log.Logger, in PerCallInput, rs []constraints.RuleReminder, turn time.Time) {
	uids := make([]string, 0, len(rs))
	var reason strings.Builder
	reason.WriteString("DENY — Reminder: ")
	for i, r := range rs {
		uids = append(uids, r.UID)
		if i > 0 {
			reason.WriteString("\nReminder: ")
		}
		reason.WriteString(r.Label + ": " + strings.Join(strings.Fields(r.Text), " "))
	}
	reason.WriteString("\nDo what the reminder asks, then retry the same action.")
	if len(rs) > 0 && rs[0].Ref != "" {
		reason.WriteString("\nInspect tracked rules with openbox session show. Only mark a final handoff, never a request for input, with " + HandoffMarker + ".")
	}
	delivered := func(written bool) {
		if written {
			_, err := constraints.Update(in.Scope, func(s *constraints.State) error {
				for _, r := range rs {
					constraints.DeliverObligation(s, r.Ref)
				}
				return nil
			})
			if err != nil {
				logger.Printf("rule delivery receipt unavailable: %v", err)
			}
			trace.Emit(in.Activity.Record(trace.Record{Provider: in.Scope.Provider, SessionID: in.Scope.SessionID, Stage: trace.StageCatalystReminder, Outcome: "held_for_reminder", Detail: map[string]any{"rules": uids, "moment": "first_change"}}))
			return
		}
		// A broken native output is owed again in this turn only.
		if _, err := constraints.Update(in.Scope, func(s *constraints.State) error {
			if s.Run.StartedAt.Equal(turn) {
				for _, uid := range uids {
					s.Run.RemindersTold = slices.DeleteFunc(s.Run.RemindersTold, func(receipt string) bool { return receipt == reminderReceipt(in.ReminderTurnID, uid) })
				}
			}
			return nil
		}); err != nil {
			logger.Printf("could not release undelivered reminder: %v", err)
		}
	}
	// Omitting governance activity here keeps a reminder out of denial and
	// approval counts. Its own stage carries identifiers only.
	handled, written := localDenyWritten(stdout, logger, in.Contract, in.Scope.SessionID, reason.String(), "reminder", nil)
	if !handled || !written {
		delivered(false)
		panic(Fault{Cause: errors.New("could not deliver the first-change reminder")})
	}
	if b, ok := stdout.(*sessionWarningOutput); ok {
		b.required = true
	}
	afterProviderWrite(stdout, delivered)
}

// Record only complete instructions after the outer native response is written.
func recordReminderDelivery(out io.Writer, logger *log.Logger, scope constraints.Scope, full []constraints.RuleReminder) {
	if !slices.ContainsFunc(full, func(r constraints.RuleReminder) bool { return r.Ref != "" }) {
		return
	}
	afterProviderWrite(out, func(ok bool) {
		buffered, _ := out.(*sessionWarningOutput)
		if !ok || buffered != nil && buffered.contextTrimmed {
			return
		}
		current, err := constraints.Load(scope)
		if err != nil {
			return
		}
		var due []string
		for _, r := range full {
			if slices.ContainsFunc(current.FollowThrough.Items, func(o constraints.Obligation) bool { return o.Ref == r.Ref && !o.Delivered }) {
				due = append(due, r.Ref)
			}
		}
		if len(due) == 0 {
			return
		}
		_, err = constraints.Update(scope, func(s *constraints.State) error {
			for _, ref := range due {
				constraints.DeliverObligation(s, ref)
			}
			return nil
		})
		if err != nil {
			logger.Printf("rule delivery receipt unavailable: %v", err)
		}
	})
}

func discardEarlyGuidance(s *constraints.State) {
	if s.Run.StartedAt.IsZero() {
		return
	}
	s.Run.PromptContextLost = true
	s.Run.RemindersTold = slices.DeleteFunc(s.Run.RemindersTold, func(ref string) bool { return strings.HasPrefix(ref, "early:") })
}

// A prompt receipt identifies the complete definition and owner. It cannot
// satisfy an approval or create a completion obligation on a read-only turn.
func earlyReceipt(turn, ref string) string {
	return "early:" + constraints.TextHash(turn+"\x00"+ref)
}

// Queue the fingerprint and all delivery receipts in one transaction after
// the provider write. A partial write must leave all of them owed.
func recordEarlyGuidance(out io.Writer, logger *log.Logger, ev GoalEvent, started time.Time, full []constraints.RuleReminder, fingerprint string) bool {
	turn := ""
	if ev.Scope.Provider == lms.Codex {
		turn = ev.PromptID
	}
	var receipts []string
	for _, r := range full {
		if r.Moment == "first_change" && r.Ref != "" {
			receipts = append(receipts, earlyReceipt(turn, r.Ref))
		}
	}
	if len(receipts) == 0 || started.IsZero() {
		return false
	}
	afterProviderWrite(out, func(ok bool) {
		buffered, _ := out.(*sessionWarningOutput)
		if !ok || buffered != nil && buffered.contextTrimmed {
			return
		}
		if _, err := constraints.Update(ev.Scope, func(s *constraints.State) error {
			if !s.Run.StartedAt.Equal(started) || s.Recovery != nil || s.Run.PromptContextLost {
				return nil
			}
			s.RetoldRuleFingerprint = fingerprint
			for _, r := range full {
				if r.Ref != "" {
					constraints.DeliverObligation(s, r.Ref)
				}
			}
			for _, receipt := range receipts {
				if !slices.Contains(s.Run.RemindersTold, receipt) {
					s.Run.RemindersTold = append(s.Run.RemindersTold, receipt)
				}
			}
			return nil
		}); err != nil {
			logger.Printf("could not record early rule guidance: %v", err)
		}
	})
	return true
}
