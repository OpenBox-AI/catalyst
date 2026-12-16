package main

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/approvalsig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
)

var handoffBindingPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// The read model shows the last observation. Commands remeasure it before use.
func visibleTrackedRules(s constraints.State) []constraints.Obligation {
	return slices.Clone(s.FollowThrough.Items)
}

func (a *app) runRuleFollowThrough(args []string) int {
	verb := args[0]
	n := 3
	if verb == "review-handoff" {
		n = 2
	}
	if len(args) != n || !sessionRefPattern.MatchString(args[1]) {
		return a.errorf("%s", sessionUsage)
	}
	r, err := resolveWritableSession("", args[1])
	if err != nil {
		return a.errorf("%v", err)
	}
	if verb == "ack-rule" {
		newReceipt := true
		_, err = constraints.Update(r.scope(), func(s *constraints.State) error {
			for _, o := range s.FollowThrough.Items {
				if o.Ref == args[2] && o.Acknowledged {
					newReceipt = false
				}
			}
			return constraints.AcknowledgeObligation(s, args[2])
		})
		if err != nil {
			return a.errorf("%v", err)
		}
		if newReceipt {
			hookflow.TraceRuleReview(r.scope(), "acknowledged", args[2])
		}
		fmt.Fprintln(a.stdout, "Rule receipt recorded. Evidence status is unchanged.")
		return exitOK
	}
	if verb == "authorize-handoff" || verb == "return-handoff" {
		if args[2] == "" || args[2] != r.state.FollowThrough.Pending {
			return a.errorf("the proposed handoff is no longer pending")
		}
		if args[2] != "unverified" {
			if err := hookflow.RefreshHandoff(context.Background(), &r.state); err != nil || args[2] != constraints.HandoffBinding(r.state) {
				return a.errorf("rules or checkout changed; request a fresh handoff review")
			}
		}
		fmt.Fprintf(a.stderr, "%s for %s\n%s\n", verb, r.state.SessionID, hookflow.HandoffGapSummary(r.state))
		// The validated session reference and remeasured binding are bounded ASCII.
		// Keep the complete, potentially multiline rule list in the terminal.
		reason := fmt.Sprintf("%s for %s (handoff %s). Review the outstanding rules in the terminal.", verb, args[1], args[2])
		if lmsGOOS == "windows" && approvalsig.SignerConfirms() && verb == "authorize-handoff" {
			e, release := confirmLastingRecords(a.stderr, verb, reason)
			defer release()
			if e != nil {
				return a.errorf("%v", e)
			}
		} else if lmsGOOS == "windows" {
			if e := confirmLasting(a.stderr, verb, reason); e != nil {
				return a.errorf("%v", e)
			}
			defer confirmedCommand()()
		} else {
			if err := confirmOutOfBand(a.stderr, reason); err != nil {
				return a.errorf("developer confirmation unavailable: %v", err)
			}
			defer confirmedCommand()()
		}
	}
	var result string
	updated, err := constraints.Update(r.scope(), func(s *constraints.State) error {
		f := &s.FollowThrough
		if verb == "return-handoff" {
			if f.Pending != args[2] {
				return errors.New("handoff changed")
			}
			if args[2] != "unverified" {
				if err := hookflow.RefreshHandoff(context.Background(), s); err != nil || constraints.HandoffBinding(*s) != args[2] {
					return errors.New("rules or checkout changed during confirmation")
				}
			}
			f.Pending = ""
			f.PendingRepair = ""
			f.Grant = nil
			f.Generation = constraints.NewUID()
			result = "Returned for correction. Outstanding rules remain open."
			return nil
		}
		// Desktop retries an existing unverified row. A stale click must not
		// reopen a returned handoff or replace a newer developer decision.
		if a.machine && verb == "review-handoff" && f.Pending != "unverified" {
			return errors.New("handoff changed or is no longer awaiting verification")
		}
		if err := hookflow.RefreshHandoff(context.Background(), s); err != nil {
			if verb != "review-handoff" {
				return err
			}
			f.Pending = "unverified"
			f.Grant = nil
			result = "Handoff remains pending. Catalyst could not verify the current rules and checkout. " + err.Error()
			return nil
		}
		binding := constraints.HandoffBinding(*s)
		if verb == "review-handoff" {
			if len(constraints.OutstandingObligations(*s)) == 0 {
				f.Pending = ""
				f.PendingRepair = ""
				result = "Tracked rules have current evidence."
				if len(f.Items) == 0 {
					result = "No applicable rules were identified."
				}
				return nil
			}
			if binding == "" {
				f.Pending = "unverified"
				result = "Handoff remains pending because the current work could not be verified."
				return nil
			}
			if f.PendingRepair == "" && f.Pending == "" {
				f.PendingRepair = binding
				result = "Correct the outstanding rules, then request handoff again.\n" + hookflow.HandoffGapSummary(*s)
				return nil
			}
			f.Pending = binding
			result = "Developer decision required for " + binding + "\n" + hookflow.HandoffGapSummary(*s)
			return nil
		}
		if f.Pending != args[2] || binding != args[2] {
			return errors.New("rules or checkout changed during confirmation")
		}
		if err := constraints.AuthorizeHandoff(s, binding); err != nil {
			return err
		}
		if err := hookflow.RefreshHandoff(context.Background(), s); err != nil {
			return err
		}
		if !constraints.ConsumeHandoff(s, binding) {
			return errors.New("handoff changed before release")
		}
		result = "Developer authorized this handoff once. Unresolved rules remain recorded."
		return nil
	})
	if err != nil {
		return a.errorf("%v", err)
	}
	if a.machine {
		a.setResult("session", viewOf(sessionRef{tool: r.tool, state: updated, mtime: updated.UpdatedAt}))
	} else {
		fmt.Fprintln(a.stdout, result)
	}
	if verb == "return-handoff" || verb == "authorize-handoff" {
		hookflow.TraceRuleReview(r.scope(), verb, args[2])
	}
	return exitOK
}
