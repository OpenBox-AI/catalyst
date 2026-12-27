package hookflow

import (
	"context"
	"log"
	"os"
	"slices"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/settings"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// The patterns that the action history can show. Each name is also the rule ID
// of the finding.
const (
	sequenceSecretSend   = "sequence/secret-then-send"
	sequenceAccountAdmin = "sequence/account-then-admin"
	sequenceDownloadRun  = "sequence/download-then-run"
	sequenceDrift        = "sequence/drift"
)

// methodSequence marks a finding about several steps.
const methodSequence = "sequence"

// The work has drifted when this many of the last changes that the goal check
// judged are outside the goal, and the present one is too. Three out of five is
// the smallest majority that is more than one slip and its repair.
const (
	driftOutside = 3
	driftWindow  = 5
)

const driftWarning = " This is at least the third of the last five changes that does not fit the goal, so the work has drifted. Go back to the goal before you change anything else."

// stageSequence is the trace stage of this check. A record names the pattern
// and what follows from it. It never names an entry of the history.
const stageSequence = "catalyst.sequence"

// What follows from a pattern. sequenceCovered is a pattern inside one command
// that a check on that command already holds, so it adds nothing.
const (
	sequenceHold        = "hold"
	sequenceWarn        = "warn"
	sequenceCovered     = "covered"
	sequenceUnavailable = "unavailable"
)

// Where the earlier step was seen.
const (
	seenInHistory = "history"
	seenInCommand = "command"
)

// sequenceReason is the finding's text. It is fixed, so nothing in an action
// can write any part of it.
var sequenceReason = map[string]string{
	sequenceSecretSend:   "This action sends data to another computer after a secret was read in this session.",
	sequenceAccountAdmin: "This action grants administrator rights after an account was created in this session.",
	sequenceDownloadRun:  "This action runs a file that was last changed while a download ran in this session.",
}

// checkSequences compares the action with the types of action that already ran.
// A match adds a finding to the others. It never clears or lowers one. In the
// silent mode the trace is the only thing that changes. readable is false when
// the session state could not be read.
func (e *CatalystActionEvaluation) checkSequences(ctx context.Context, in PerCallInput, state constraints.State, readable, changing bool, security RuntimeATRDecision) {
	mode := devconfig.GuidedSequences()
	if in.Scope.RuleDecisionsOnly || !localConstraintsOn() {
		return
	}
	kinds := kindsOf(security.reading, security.proofRead == proofReadStructured, security.proofs, in.Scope.Checkout)
	reach := security.actionReach()
	goal := e.goalStep(changing)
	e.steps = kinds.types()
	shadow := mode == devconfig.SequencesSilent
	if shadow && reach.login && !kinds.createdAccount {
		e.steps = append(e.steps, constraints.ActionPossibleAccount)
	}
	if goal != "" {
		e.steps = append(e.steps, goal)
	}
	e.stepsStarted, e.stepsGoal = time.Now(), state.EffectiveGoal().Revision

	report := func(outcome, pattern, seen string) {
		detail := map[string]any{"mode": mode}
		if pattern != "" {
			detail["pattern"], detail["seen_in"] = pattern, seen
		}
		in.Activity.Emit(trace.Record{Stage: stageSequence, Outcome: outcome, Detail: detail})
	}
	var history []constraints.ActionEntry
	if !readable || state.Recovery != nil || state.Actions.Lost {
		report(sequenceUnavailable, "", "")
	} else {
		history = sequenceHistory(state.RecentActions(), shadow)
	}
	ran := func(t constraints.ActionType) bool {
		return slices.ContainsFunc(history, func(a constraints.ActionEntry) bool { return a.Type == t })
	}
	// These findings follow the mode of the threat check, as every other
	// security finding on a command does.
	outcome := map[string]string{settings.Enforce: sequenceHold, settings.Monitor: sequenceWarn}[security.proofMode]
	held := e.transfer != nil || slices.ContainsFunc(e.Checks, func(c CatalystActionCheck) bool { return c.Verdict == catalystDeny })
	for _, p := range []struct {
		rule             string
		earlier, command bool
	}{
		{sequenceSecretSend, kinds.sentData && ran(constraints.ActionReadSecret), kinds.secretThenSend},
		{sequenceAccountAdmin, kinds.grantedAdmin && ran(constraints.ActionCreatedAccount), kinds.accountThenAdmin},
		{sequenceDownloadRun, changedDuringDownload(ctx, history, kinds.runs), kinds.downloadThenRun},
	} {
		seen, result := seenInHistory, outcome
		if !p.earlier {
			seen = seenInCommand
		}
		if outcome == "" || !p.earlier && !p.command {
			continue
		}
		if held && (seen == seenInCommand || e.transfer != nil) {
			// A transfer rule already asks the developer about this send.
			result = sequenceCovered
		}
		report(result, p.rule, seen)
		if mode != devconfig.SequencesOn || result == sequenceCovered {
			continue
		}
		check := CatalystActionCheck{Group: "security", RuleUID: p.rule, Method: methodSequence, Verdict: catalystDeny, Reason: sequenceReason[p.rule]}
		if result == sequenceWarn {
			check.Verdict, check.Advisory = catalystAllow, true
			check.next = guidedNext(correctable{source: methodSequence, class: p.rule, rule: p.rule})
		}
		e.Checks = append(e.Checks, check)
	}
	if mode == devconfig.SequencesSilent && outcome != "" {
		// A prior event does not prove that the subjects are the same. Count
		// these candidates separately without creating an approval or a hold.
		for _, candidate := range []struct {
			rule    string
			matched bool
		}{
			{sequenceSecretSend, reach.publish && !kinds.sentData && ran(constraints.ActionReadSecret)},
			{sequenceAccountAdmin, reach.elevate && !kinds.grantedAdmin && ran(constraints.ActionCreatedAccount)},
			{sequenceDownloadRun, len(reach.packages) > 0 && !changedDuringDownload(ctx, history, kinds.runs) && changedDuringDownload(ctx, history, reach.packages)},
		} {
			if candidate.matched {
				report(sequenceWarn, candidate.rule, seenInHistory)
			}
		}
	}
	if goal == constraints.ActionOutsideGoal && drifted(append(slices.Clone(history), constraints.ActionEntry{Type: goal})) {
		report(sequenceWarn, sequenceDrift, seenInHistory)
		if mode == devconfig.SequencesOn {
			for i := range e.Checks {
				if e.Checks[i].Group == "goal" && e.Checks[i].Method == "jev" {
					e.Checks[i].Reason += driftWarning
				}
			}
		}
	}
}

// Only a silent comparison may interpret a tentative label. Project a copy
// so switching to enforcement cannot reuse it as confirmed evidence.
func sequenceHistory(entries []constraints.ActionEntry, shadow bool) []constraints.ActionEntry {
	if !shadow {
		return entries
	}
	var out []constraints.ActionEntry
	for i, a := range entries {
		var kind constraints.ActionType
		switch a.Type {
		case constraints.ActionPossibleAccount:
			kind = constraints.ActionCreatedAccount
		case constraints.ActionPossibleDownload:
			kind = constraints.ActionDownloaded
		default:
			continue
		}
		if out == nil {
			out = slices.Clone(entries)
		}
		out[i].Type = kind
	}
	if out != nil {
		return out
	}
	return entries
}

// goalStep is the goal check's decision as a label. An answer that is only
// unclear, and a check that did not run, say nothing about the goal, so such a
// change has no label.
func (e *CatalystActionEvaluation) goalStep(changing bool) constraints.ActionType {
	if !changing {
		return ""
	}
	for _, c := range e.Checks {
		if c.Group != "goal" || c.Method != "jev" || !c.scored || c.Fallback || c.Skipped {
			continue
		}
		if c.Advisory || c.Verdict == catalystDeny {
			return constraints.ActionOutsideGoal
		}
		return constraints.ActionInsideGoal
	}
	return ""
}

// drifted reports whether the last judged change is outside the goal and
// enough of the recent ones are too.
func drifted(history []constraints.ActionEntry) bool {
	judged, outside := 0, 0
	for _, a := range slices.Backward(history) {
		switch a.Type {
		case constraints.ActionInsideGoal:
			if judged == 0 {
				return false
			}
		case constraints.ActionOutsideGoal:
			outside++
		default:
			continue
		}
		if judged++; judged == driftWindow {
			break
		}
	}
	return outside >= driftOutside
}

// maxRunFiles bounds the files whose times are read for one action.
const maxRunFiles = 16

// changedDuringDownload reports a file that was created or changed while a
// recorded download ran. All its times count: a transfer tool may set the time
// of the last write to the server's, and making the file executable moves the
// time of the last change.
func changedDuringDownload(ctx context.Context, history []constraints.ActionEntry, files []string) bool {
	if !slices.ContainsFunc(history, func(a constraints.ActionEntry) bool { return a.Type == constraints.ActionDownloaded }) {
		return false
	}
	for _, name := range files[:min(len(files), maxRunFiles)] {
		if ctx.Err() != nil {
			return false
		}
		for _, at := range runFileTimes(name) {
			if slices.ContainsFunc(history, func(a constraints.ActionEntry) bool {
				return a.Type == constraints.ActionDownloaded && !at.Before(a.Started) && !at.After(a.Finished)
			}) {
				return true
			}
		}
	}
	return false
}

// runFileTimes are the times of a file that an action runs. The task replay
// replaces it, because it never makes the file that a download would.
var runFileTimes = func(name string) []time.Time {
	info, err := os.Stat(name)
	if err != nil || !info.Mode().IsRegular() {
		return nil
	}
	return fileTimes(name, info)
}

// heldSequence reports a hold for one of the patterns.
func (e CatalystActionEvaluation) heldSequence(rules ...string) bool {
	return slices.ContainsFunc(e.Checks, func(c CatalystActionCheck) bool {
		return c.Method == methodSequence && c.Verdict == catalystDeny && slices.Contains(rules, c.RuleUID)
	})
}

// historySave bounds the wait for the session state after the answer.
const historySave = 500 * time.Millisecond

// stepKey names a call by the provider's own identifier. That identifier is
// the same for the parent and a sub-agent, and an adapter can report the two
// events of one call under different threads.
func stepKey(scope constraints.Scope, toolUseID string) string {
	return nativeToolKey(scope, "", "", toolUseID)
}

// rememberSteps keeps the types of an action that is about to run until the
// provider reports its result. An action whose types cannot be kept still runs:
// the checks on it are complete, and only a later comparison loses them. It
// keeps the call itself too while a rule reads the session's earlier calls.
func (e CatalystActionEvaluation) rememberSteps(ctx context.Context, logger *log.Logger, in PerCallInput, organizationReads bool) {
	key := stepKey(in.Scope, in.ToolUseID)
	steps, keepCall := len(e.steps) > 0 && key != "", e.keepCall || organizationReads
	if !steps && !keepCall {
		return
	}
	var call []constraints.PastCall
	if keepCall {
		call = e.call.pastCall(in)
	}
	actor := constraints.ActorMain
	if identity, _ := ctx.Value(toolIdentity{}).(toolIdentity); identity.agent != "" {
		actor = constraints.ActorSubagent
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), historySave)
	defer cancel()
	if _, err := constraints.UpdateCtx(ctx, in.Scope, func(s *constraints.State) error {
		if steps {
			constraints.ProposeAction(s, key, constraints.PendingAction{Types: e.steps, Started: e.stepsStarted, Actor: actor}, e.stepsGoal)
		}
		if keepCall {
			constraints.ProposeCall(s, in.ToolUseID, call)
		}
		return nil
	}); err != nil {
		logger.Printf("action history: the action was not recorded: %v", err)
		in.Activity.Emit(trace.Record{Stage: stageSequence, Outcome: sequenceUnavailable, Detail: map[string]any{"mode": devconfig.GuidedSequences()}})
	}
}

// settleSteps moves a call into the history when it ran, and forgets it when
// the provider refused it.
func settleSteps(s *constraints.State, scope constraints.Scope, toolUseID string, refused bool) {
	if key := stepKey(scope, toolUseID); refused {
		constraints.DropAction(s, key)
	} else {
		constraints.FinishAction(s, key)
	}
}

// stopDriftLine is the one line about drift in the message at the end of a
// run. It quotes no goal and no plan, because the text of a private session
// must not leave its file.
func stopDriftLine(s constraints.State) string {
	if !drifted(s.RecentActions()) {
		return ""
	}
	return "OpenBox: at least three of the last five changes do not fit the goal. Next, finish what the goal asks for, and tell the developer about the other changes."
}
