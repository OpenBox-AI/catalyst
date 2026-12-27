package muse

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/promptorigin"
)

// The session's local goal and constraints, as Muse's hooks allow (probed
// on Muse 1.4.15, testdata/probe-1.4.15/README.md):
//   - additionalContext on SessionStart, UserPromptSubmit and SubagentStart
//     is accepted and lands in the model's request, so the goal block is
//     re-told there;
//   - Stop {"decision":"block","reason"} continues the run with the reason
//     as context, so the end-of-run review is sent there;
//   - PreToolUse and PostCompact could not be probed without a model, so no
//     context is written on them: the PreToolUse contract is
//     hookflow.ContextFree (a drift reminder holds the call once instead),
//     and a compaction re-tells on the next prompt.
// Every line written stays under Muse's 16 KiB output cap.

// observerSubagents are Muse's own reminder observers (its reminder roster
// on 1.4.15). They watch the main agent and change nothing, so they are not
// told the goal.
var observerSubagents = map[string]bool{"skill-reminder": true, "goal-reminder": true, "verify-reminder": true}

// goalScopeOf is the goal memory's session for ev: its (parent's, once
// folded) session id in the session's working directory. It is zero when
// the session cannot be identified.
func goalScopeOf(ev *HookEvent) constraints.Scope {
	s, _ := hookflow.GoalScopeFor(provider, ev.SessionID, ev.Cwd)
	return s
}

// writeContextLine runs write into a buffer and passes the one line it
// wrote, if any, to stdout cut to Muse's caps. It reports whether a line was
// written.
func writeContextLine(stdout io.Writer, logger *log.Logger, write func(io.Writer)) bool {
	var buf bytes.Buffer
	write(&buf)
	written := bytes.TrimSpace(buf.Bytes())
	if len(written) == 0 {
		return false
	}
	line := capContextLine(written)
	if line == nil {
		logger.Printf("goal memory: dropped a context line that could not be bounded")
		return false
	}
	if _, err := stdout.Write(append(line, '\n')); err != nil {
		logger.Printf("goal memory: write context: %v", err)
	}
	return true
}

// capContextLine bounds a context line: systemMessage to Muse's 1000
// characters and additionalContext, cut at a line end, until the whole
// line is under the 16 KiB output cap. It returns nil for a line it cannot
// read or bound.
func capContextLine(line []byte) []byte {
	var m map[string]any
	if err := json.Unmarshal(line, &m); err != nil || m == nil {
		return nil
	}
	if s, ok := m["systemMessage"].(string); ok {
		m["systemMessage"] = hookflow.TruncateBytes(s, maxSystemMessageBytes)
	}
	hso, _ := m["hookSpecificOutput"].(map[string]any)
	for {
		out, err := marshal(m)
		if err != nil {
			return nil
		}
		if len(out)+1 < maxStdoutBytes {
			return out
		}
		ctx, _ := hso["additionalContext"].(string)
		if ctx == "" {
			return nil
		}
		cut := hookflow.TruncateBytes(ctx, len(ctx)*3/4)
		if i := strings.LastIndexByte(cut, '\n'); i > 0 {
			cut = cut[:i]
		}
		hso["additionalContext"] = cut
	}
}

// promptGoal is the goal memory's part of a prompt the gate let through: a
// re-tell when one is owed (retell: a resume or a session OpenBox first sees
// at this prompt), then the prompt starts its run and is queued for
// extraction (PromptGoalHooks). A natural-language answer to an open drift
// question is resolved first and keeps the run, and a bare continuation starts
// the run without new intent.
func promptGoal(stdout io.Writer, logger *log.Logger, scope constraints.Scope, ev *HookEvent, retell bool, hookStart time.Time, activity hookflow.TraceActivity) {
	if retell {
		hookflow.RetellOnNextPrompt(logger, scope)
	}
	writeContextLine(stdout, logger, func(w io.Writer) {
		// The prompt's activity traces a chat answer it records.
		ctx, cancel := context.WithDeadline(hookflow.WithTraceActivity(context.Background(), activity), evaluator.Deadline(hookStart))
		defer cancel()
		typed := typedPrompt(ev)
		hookflow.HandleDeveloperPrompt(ctx, logger, w, hookflow.DeveloperPrompt{Hook: string(HookUserPromptSubmit),
			Event: hookflow.GoalEvent{Scope: scope, Prompt: ev.Prompt, PromptID: ev.TurnID}, Typed: typed, Trusted: typed})
	})
}

// toolGoal runs the session's local checks on a tool call before the core
// gate: the local gate (constraints, drift, reuse) and then every constraint
// that applies (PerCallGate). Both share the hook's deadline with the core
// gate, and both are bound to the developer's live turn for the desktop
// app's Allow once. Neither has a way to tell the agent anything on a call
// that goes on, so their notes are logged and dropped; the end-of-run review
// still names the flagged changes. It reports whether an answer was
// written and, for a call it let through, settle: what the checks flagged
// for the review is kept only if the core gate's answer lets the call go on.
func toolGoal(baseCtx context.Context, stdout io.Writer, logger *log.Logger, scope constraints.Scope, ev *HookEvent, hookStart time.Time, org *hookflow.OrgGate, warn func(string)) (handled bool, settle func(hookflow.ApplyResult), validate func(context.Context, json.RawMessage) bool, alreadyWarned func(string) bool) {
	settle = func(hookflow.ApplyResult) {}
	if scope.SessionID == "" {
		return false, settle, nil, nil
	}
	thread := ev.SessionID
	if ev.folded() {
		thread = ev.SubagentSessionID
	}
	baseCtx = hookflow.WithProviderToolIdentity(baseCtx, thread, ev.SubagentID)
	turn := func(ctx context.Context) context.Context {
		if ev.folded() {
			return ctx
		}
		return hookflow.WithDesktopTurn(ctx, ev.TurnID)
	}
	ctx, cancel := context.WithDeadline(baseCtx, evaluator.Deadline(hookStart))
	local := hookflow.LocalGate(turn(ctx), stdout, logger, contract, scope, ev.Cwd, ev.ToolName, ev.ToolInput, ev.ToolUseID)
	cancel()
	if local.Handled {
		return true, settle, nil, nil
	}
	ctx, cancel = context.WithDeadline(baseCtx, evaluator.Deadline(hookStart))
	pc := hookflow.PerCallGate(turn(ctx), stdout, logger, hookflow.PerCallInput{Contract: contract, Scope: scope, Cwd: ev.Cwd,
		Tool: ev.ToolName, Input: ev.ToolInput, ToolUseID: ev.ToolUseID, CheckReads: devconfig.ResolveCheckReads(), NoNativeAsk: true,
		Rules: org.PerCallRules(), CurrentRules: org.PerCallRules, AutonomousRules: org.AutonomousRulesFor(ev.ToolName, ev.ToolInput),
		AlignmentPolicy: local.AlignmentPolicy, AlignmentNote: local.Notification, GoalWarned: local.GoalWarned, GoalApproval: local.GoalApproval, Reservation: local})
	cancel()
	if pc.Handled {
		// The call does not go on: nothing it flagged is reviewed.
		local.SettleBeforeDispatch(logger, pc)
		return true, settle, nil, nil
	}
	advisory := devconfig.Standalone()
	note := hookflow.JoinNotes(local.Notification, pc.Notification)
	if advisory && warn != nil {
		warn(note)
	} else if note != "" {
		logger.Printf("local constraints: a note for the agent was dropped (Muse takes no context on PreToolUse): %d bytes", len(note))
	}
	return false, func(res hookflow.ApplyResult) {
		if advisory && note != "" {
			res.WriteState = "complete"
		}
		local.SettleResponse(logger, res, "")
		pc.SettleResponse(logger, res, "")
	}, hookflow.ValidateGoalProceed(local, pc), pc.WarnedAboutCurrentRule
}

// stopGoal sends the end-of-run review on the main session's Stop, under
// Muse's output cap. A subagent's flagged changes are in its parent's run and
// reviewed at the parent's Stop.
func stopGoal(stdout io.Writer, logger *log.Logger, scope constraints.Scope, ev *HookEvent, m Mapper, cleanup *hookflow.CleanupAsk, activity ...hookflow.TraceActivity) {
	ctx := context.Background()
	if len(activity) > 0 {
		ctx = hookflow.WithTraceActivity(ctx, activity[0])
	}
	hookflow.EndOfRunReview(ctx, logger, stdout, hookflow.StopEvent{Scope: scope, Hook: string(HookStop),
		StopHookActive: ev.StopHookActive, LastAssistantMessage: ev.LastAssistantMessage, NoNativeAsk: true,
		CaptureContent: m.CaptureContent, Redact: m.RedactContent, MaxLineBytes: maxStdoutBytes, Cleanup: cleanup})
}

// typedPrompt reports a prompt the developer typed in the main session. It
// uses the same origin check as Claude Code's and Codex's: a prompt shaped
// like one a tool delivers (a task notification, another session's message,
// reminders with nothing typed after them) is not typed, whatever it says, so
// it neither answers a held action nor states intent.
func typedPrompt(ev *HookEvent) bool {
	return !ev.folded() && ev.SubagentID == "" && promptorigin.Classify(ev.Prompt) == ""
}
