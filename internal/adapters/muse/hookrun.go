package muse

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
	"io"
	"log"
	"path/filepath"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/safetyhook"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/store"
)

// inlineWindow bounds SessionStart's and SessionEnd's own inline delivery
// attempt: both run under the 5s ceiling of a non-gated handler, and this
// leaves 1s for process start, credential resolution and teardown.
var inlineWindow = Engine{}.HookCeilings().Other - time.Second

// inlineAttemptTimeout bounds each attempt inside inlineWindow, strictly less
// than it: a drain never starts an attempt it cannot finish, so an equal bound
// would defer even a fast attempt needlessly.
var inlineAttemptTimeout = inlineWindow - time.Second

// nowFn pins the clock every event of one hook invocation is stamped with. A
// seam, so a test can make the run fail somewhere only a fault would.
var nowFn = time.Now

// RunHook executes one Muse hook invocation; the engine behind the unified
// `openbox hook muse <event>` subcommand.
//
// Muse fails OPEN on a hook that crashes or answers invalidly, so a gated event
// must end in a schema-valid answer or a non-zero exit, never a silent exit 0.
// Two rules follow. A payload that cannot be read answers with a refusal. And a
// panic on a gated event is not recovered here (see Engine.RunHook): it
// reaches the caller, which exits with FaultExitCode. A panic on any other event
// gates nothing, so it is logged and swallowed.
func RunHook(sub string, stdin io.Reader, stdout io.Writer, logger *log.Logger) {
	hookStart := time.Now()
	var activity hookflow.TraceActivity
	defer devconfig.Pin()()
	personal := devconfig.Standalone()
	defer func() {
		if r := recover(); r != nil {
			if _, refused := r.(hookflow.Fault); refused {
				panic(r)
			}
			activity.Emit(trace.Record{Stage: "activity.abort", Outcome: "panic"})
			if personal {
				warnHookFault(stdout, HookName(sub), "The hook could not evaluate this action.", activity)
				return
			}
			if HookName(sub).Gated() {
				panic(r)
			}
			logger.Printf("recovered: %v", r)
		}
	}()

	if hookflow.RunSubcommand(logger, provider, DefaultSpoolDir(), sub) {
		return
	}

	hook, err := ParseHookName(sub)
	if err != nil {
		logger.Printf("%v", err)
		return
	}
	if !hook.Observed() {
		// A handler for an event with no contract type. Drain stdin so Muse is
		// not left writing into a pipe nobody reads, and report nothing.
		_, _ = io.Copy(io.Discard, io.LimitReader(stdin, maxHookPayload))
		return
	}

	activity = hookflow.NewTraceActivity(provider, string(hook))

	// A standalone identity is minted on demand. With nothing installed the
	// event is logged and dropped: governance is inactive, not at fault. An
	// install whose identity cannot be resolved (dev.json present but
	// unreadable, or naming no agent) refuses every gated event, because
	// Muse reads a silent exit as an allow; other events are dropped.
	id, err := hookflow.ResolveHookIdentity()
	if err != nil {
		activity.Emit(trace.Record{Stage: "activity.abort", Outcome: "identity_error"})
		if errors.Is(err, hookflow.ErrNotInstalled) || !hook.Gated() {
			logger.Printf("no identity, dropping %s event: %v", hook, err)
			return
		}
		logger.Printf("no identity, denying %s: %v", hook, err)
		_, _ = io.Copy(io.Discard, io.LimitReader(stdin, maxHookPayload))
		if personal {
			warnHookFault(stdout, hook, "The local hook identity could not be resolved.", activity)
		} else {
			refuse(hook, stdout, logger, hookflow.UnidentifiedText(), activity)
		}
		return
	}

	ev, err := hookflow.ReadHookEvent(provider, string(hook), stdin, func(e *HookEvent) string { return e.SessionID }, activity)
	if err != nil {
		logger.Printf("dropping %s event: %v", hook, err)
		if hook.Gated() {
			if personal {
				warnHookFault(stdout, hook, "The hook could not read the action.", activity)
			} else {
				refuseUnreadable(hook, stdout, logger, activity)
			}
		}
		return
	}

	stdout, traceOut := hookflow.TraceHookOutput(provider, string(hook), stdout, hookStart, func() string { return ev.SessionID }, activity)
	defer traceOut()
	// The resource lane (optional, fails open). Muse reads context on a
	// prompt and before a model call, not after a tool call (PostToolUse is
	// async), so its questions ride on those; after a tool call the session
	// only renews what it holds. A session's end lets the lane collect what it
	// left.
	resourceEv := hookflow.ResourceEvent{Agent: "muse", Session: ev.SessionID, Cwd: ev.Cwd, Tool: ev.ToolName, Input: ev.ToolInput, Reason: ev.Reason}
	switch {
	case hook == HookUserPromptSubmit && !ev.folded(), hook == HookPreLLMCall:
		var finishResources func()
		stdout, finishResources = hookflow.WithResourceNote(stdout, string(hook), hookflow.ResourceNote(logger, resourceEv), maxStdoutBytes)
		defer finishResources()
	case hook == HookPostToolUse:
		hookflow.ResourceRenew(logger, resourceEv)
	}

	ad := New(id, DefaultSpoolDir())
	ad.Mapper.CaptureContent = devconfig.ResolveContentCapture()
	ad.Mapper.RedactContent = hookflow.ContentRedactor(devconfig.ResolveSecretDetection())
	pinnedNow := nowFn()
	ad.Mapper.Now = func() time.Time { return pinnedNow }

	lc := lifecycle{
		Dir:  lifecycleDir(DefaultSpoolDir()),
		Runs: obgit.RunStore{Dir: obgit.RunDir(obgit.DefaultSessionDir())},
		Now:  func() time.Time { return pinnedNow },
		Log:  logger,
	}
	// A subagent's event moves into its parent's session before anything reads
	// the session id: the spool, the run, the latch and the gate ledger are all
	// the parent's from here on, as a Claude Code subagent's are.
	nativeThread := ev.SessionID
	lc.foldSubagent(hook, ev, sessionLogRoot())
	if hook == HookSessionEnd {
		// The end of a subagent releases its own leases; the Vault access
		// belongs to the agent process, whose chat goes on.
		resourceEv.Subagent = ev.folded()
		hookflow.ResourceEnd(logger, resourceEv)
	}
	correlation := trace.Correlation{ToolCallID: ev.ToolUseID, TurnID: ev.TurnID, ThreadID: nativeThread}
	if ev.folded() {
		correlation.ParentID = ev.SessionID
	}
	activity = activity.ObserveScope(ev.SessionID, ev.Cwd, ev.ToolName, correlation)
	activity.RequestID = ev.RequestID
	activity.FinopsPromptEligible = hook == HookUserPromptSubmit && !ev.folded()

	// The goal memory's session: the parent's, for a folded subagent event.
	goalScope := hookflow.LiveGoalScope(provider, ev.SessionID, ev.Cwd, !ev.folded() && hook != HookSubagentStart && hook != HookSubagentStop, hookStart)
	if hook == HookUserPromptSubmit && hookflow.ReturnsStopText(goalScope, ev.Prompt) {
		ad.Mapper.CaptureContent = false
	}
	// Personal Multiplayer (local, fails open). Muse reads context at the
	// start and on a prompt, not after a tool call (PostToolUse is async), so
	// an edit is only recorded there; the developer's other live sessions in
	// this repository ride on the start and prompt answer lines.
	mpEv := hookflow.MultiplayerEvent{Scope: goalScope, Main: !ev.folded(), Tool: ev.ToolName, Input: ev.ToolInput, Cwd: ev.Cwd}
	switch {
	case (hook == HookSessionStart || hook == HookUserPromptSubmit) && !ev.folded():
		var finishMultiplayer func()
		stdout, finishMultiplayer = hookflow.WithContextNote(stdout, string(hook), hookflow.MultiplayerNote(logger, string(hook), mpEv), maxStdoutBytes)
		defer finishMultiplayer()
	case hook == HookPostToolUse:
		// Its answer is never read, so the room's messages stay in the inbox
		// for the next start or prompt instead of being marked told here.
		mpEv.NoContext = true
		_ = hookflow.MultiplayerNote(logger, string(hook), mpEv)
	case hook == HookSessionEnd && !ev.folded():
		hookflow.MultiplayerEnd(logger, mpEv)
	}
	orgGate := hookflow.NewOrgGate(provider, ev.SessionID, goalScope.Checkout, ev.Cwd, nil,
		func(dir string) string { return obgit.Git{Dir: dir}.CanonicalRemote() },
		func(dir string) string { return obgit.Git{Dir: dir}.Branch() })
	activity = activity.WithSessionContextFor(ev.Cwd)

	// The desktop app's approvals are bound to the developer's live turn.
	if !ev.folded() {
		if hook == HookSessionStart {
			hookflow.ObserveProtectionStart(provider, ev.Cwd, ev.SessionID, hookStart)
		}
		switch hook {
		case HookUserPromptSubmit:
			// A developer prompt opens a new turn: a decision the agent recorded
			// in the last one is spent or void, even when no turn id was sent.
			hookflow.ResetPersonalWarn(goalScope, activity, true)
			hookflow.RecordDesktopTurn(logger, goalScope, ev.TurnID)
		case HookSessionStart, HookSessionEnd, HookStop:
			hookflow.ResetPersonalWarn(goalScope, activity, hook == HookStop)
			hookflow.RecordDesktopTurn(logger, goalScope, "")
		}
	}
	// The seal that lets a /clear carry the goal over goes first: the next
	// session's SessionStart waits only briefly for it. Muse's SessionEnd
	// reason is "other" whatever ended the session.
	if hook == HookSessionEnd && !ev.folded() {
		hookflow.LifecycleGoalHooks(logger, string(hook), hookflow.GoalEvent{Scope: goalScope, Reason: ev.Reason, EndReasonUnknown: true}, hookStart, stdout)
	}

	if hook.ends() && !ev.folded() {
		ad.Mapper.Evidence = &EvidenceState{
			Undelivered: ad.Spool.UndeliveredCountFor(ev.SessionID),
			Discarded:   ad.Spool.DiscardedCount(),
		}
	}
	if hook == HookSessionStart || (hook == HookSubagentStart && !ev.folded()) {
		posture := effectivePosture(lc.Dir)
		ad.Mapper.Posture = &posture
	}

	// Run identity, resolved before anything is mapped or spooled, so the run
	// id this hook's event(s) are stamped with and the latch this hook consults
	// agree. A resume continues the session as a new run (continue-as-new),
	// which is what leaves it unlatched, and Muse sends no SessionStart for one:
	// the lifecycle opens the run, and spools its SessionStarted ahead of this
	// hook's own event, when the session's first event is not a SessionStart.
	// Absent, unreadable or corrupt records fall back to generation 0 with one
	// stderr line: a run-identity lookup must never block a call or drop an
	// event.
	var (
		run  RunIdentity
		tr   transition
		lock func()
	)
	if hook == HookStop {
		// Stop reports a turn, never a run boundary: it neither opens nor
		// closes a run.
		run = lc.current(ev.SessionID)
	} else {
		lock = lc.lock(ev.SessionID)
		run, tr = lc.advance(hook, ev)
		ad.Mapper.Run = &run
		if tr.Open {
			if ad.Mapper.Posture == nil {
				posture := effectivePosture(lc.Dir)
				ad.Mapper.Posture = &posture
			}
			if start, ok := ad.Mapper.openEvent(hook, ev, tr.Resumed); ok {
				if err := ad.Record(start, activity); err != nil {
					logger.Printf("spool the opening SessionStarted: %v", err)
				}
			}
		}
		lock()
	}
	ad.Mapper.Run = &run
	// The same selection client.runIDFor makes: the minted run id when one
	// exists, else the bare session id.
	runID := ev.SessionID
	if run.RunID != "" {
		runID = run.RunID
	}

	activity.Emit(trace.Record{Stage: "activity.observed", Outcome: "received", RunID: runID, RequestID: ev.RequestID})
	nudgeFlush := func() {
		hookflow.RealtimeTrigger{Spool: ad.Spool, Provider: provider}.Maybe(logger, ev.SessionID)
	}
	// Cloud mode drains the safety findings (the gate's, the tool-result
	// pass's, the scanner's) to core under this hook's delivery coordinates;
	// Personal keeps them local (nil).
	safetyDelivery := hookflow.SafetyDelivery(provider, ev.SessionID, id.DeveloperDID, runID, run.Generation)
	drainSafety := func() {
		hookflow.DrainSafetyFindings(ad.Engine, logger, nudgeFlush, provider, ev.SessionID, id.DeveloperDID, safetyDelivery)
	}
	// The team's signed locks are the safety settings' server-lock layer
	// (cloud only); the fetch gets at most a second of the hook's budget.
	safetyhook.Register(logger, hookStart.Add(time.Second))

	var afterReply hookflow.AfterReply
	defer afterReply.Run()
	warn := func(string) {}
	policy := hookflow.WarningOutputPolicy{Activity: activity, MaxBytes: maxStdoutBytes, AcceptsContext: acceptsWarningContext}
	if !personal && hook == HookPreLLMCall {
		var finish func()
		stdout, _, finish = hookflow.WithSessionWarnings(stdout, logger, string(hook), provider, nativeThread, true, policy)
		defer finish()
	}
	if personal || hook == HookPreToolUse {
		stdout = activity.ObserveDecisionOutput(stdout)
	}
	if personal {
		var finish func()
		stdout, warn, finish = hookflow.WithSessionWarnings(stdout, logger, string(hook), provider, nativeThread, warningContextHook(hook), policy)
		defer func() {
			if failure := recover(); failure != nil {
				if _, fault := failure.(hookflow.Fault); fault {
					panic(failure)
				}
				activity.Emit(trace.Record{Stage: "activity.abort", Outcome: "panic"})
				logger.Printf("OpenBox hook evaluation could not finish: %v", failure)
				warn(activity.HookFaultNotice("The hook check could not finish."))
			}
			finish()
		}()
		if hook == HookUserPromptSubmit && !ev.folded() || hook == HookPreLLMCall {
			hookflow.CollectPersonalJudgements(hookflow.WithTraceActivity(context.Background(), activity), logger, goalScope, orgGate, warn)
		}
	}

	// Storage cleanup records what a call creates outside the repository:
	// before it runs and after. It never answers the hook.
	switch hook {
	case HookPreToolUse, HookPostToolUse, HookPostToolUseFailure:
		t := hookflow.StorageTool{Provider: provider, Session: ev.SessionID, Tool: ev.ToolName, ToolUseID: ev.ToolUseID,
			Input: ev.ToolInput, Response: ev.ToolResponse, Cwd: ev.Cwd, ProjectDir: goalScope.Checkout, Failed: hook == HookPostToolUseFailure}
		if hook == HookPreToolUse {
			hookflow.StoragePreTool(logger, t)
		} else {
			hookflow.StoragePostTool(logger, t)
		}
	}

	if hook.Gated() {
		// A prompt that opens a run without a SessionStart (a resume that
		// sends none) re-tells the goal: the agent's context may not hold it.
		retell := hook == HookUserPromptSubmit && tr.Open && !ev.folded()
		runGated(ad, id, hook, ev, runID, stdout, logger, nudgeFlush, gatedGoal{scope: goalScope, start: hookStart, retell: retell, activity: activity, org: orgGate, warn: warn, personal: personal,
			delivery: safetyDelivery, drain: drainSafety, afterReply: afterReply.Add})
		return
	}

	var worktreeEffect hookflow.WorktreeEffect
	var postTool hookflow.WorktreeTool
	if hook == HookPostToolUse || hook == HookPostToolUseFailure {
		postTool = hookflow.WorktreeTool{Scope: goalScope, Thread: nativeThread, Agent: ev.SubagentID, Cwd: ev.Cwd,
			Class: hookflow.ToolClass(builtinTools[ev.ToolName]),
			Tool:  ev.ToolName, ID: ev.ToolUseID, Input: ev.ToolInput, Response: ev.ToolResponse, Capture: ad.Mapper.CaptureContent && !activity.ContentPrivate,
			Failed: hook == HookPostToolUseFailure}
		worktreeEffect = hookflow.FinishWorktreeObservation(hookflow.WithTraceActivity(context.Background(), activity), postTool, false)
	}
	// Every hook that reaches here is never gated: the observe-only path.
	if devconfig.Standalone() && !tr.Drop {
		ad.Mapper.recordLocalActivity(hook, ev, activity, true)
	}
	devEv, mapped := ad.Mapper.Map(hook, ev)
	if tr.Drop {
		mapped = false
	}
	if mapped {
		threadModelCallDuration(ad.Durations, &devEv)
		if err := ad.Record(devEv, activity); err != nil {
			logger.Printf("spool %s event: %v", hook, err)
		}
	}
	if hook == HookPostLLMCall {
		if mapped {
			traceModelCall(hook, ev, devEv)
		}
		if !tr.Drop {
			stashModelCall(ad, logger, ev)
		}
	}
	// Findings recorded so far leave with this run, ahead of the flush below.
	if hook == HookSessionStart || hook == HookSessionEnd {
		drainSafety()
	}
	switch hook {
	case HookStop:
		activity.ObserveDecisionResponse(ev.LastAssistantMessage, ad.Mapper.RedactContent, !ad.Mapper.CaptureContent)
		// The end-of-run review goes first: the turn's emission below has no
		// deadline of its own. Then the turn's pair, then the pass over the
		// session's own journal. A turn is reported only into a run that is
		// open: Stop never opens one.
		if !ev.folded() {
			hookflow.MarkMissingWorktreeResults(context.Background(), activity, goalScope, ad.Mapper.CaptureContent && !activity.ContentPrivate)
			// Storage cleanup's request to remove what the session created
			// rides the same hold (or, in Personal mode, the same advisory).
			if devconfig.GuidedRouting() {
				hookflow.StopMessage(hookflow.WithTraceActivity(context.Background(), activity), logger, stdout, hookflow.StopEvent{Scope: goalScope, Hook: string(hook),
					StopHookActive: ev.StopHookActive, LastAssistantMessage: ev.LastAssistantMessage, NoNativeAsk: true,
					CaptureContent: ad.Mapper.CaptureContent && !activity.ContentPrivate, Redact: ad.Mapper.RedactContent,
					Cleanup:  hookflow.JoinAsks(hookflow.StorageCleanupAsk(logger, provider, ev.SessionID), hookflow.ResourceTurnEnd(logger, resourceEv)),
					Personal: personal, NativeSession: nativeThread, Start: hookStart, MaxReasonBytes: maxReasonBytes, MaxLineBytes: maxStdoutBytes})
			} else if personal {
				hookflow.RuleHandoffStop(context.Background(), logger, stdout, hookflow.StopEvent{Scope: goalScope, Hook: string(hook), CaptureContent: ad.Mapper.CaptureContent && !activity.ContentPrivate, StopHookActive: ev.StopHookActive, LastAssistantMessage: ev.LastAssistantMessage, MaxLineBytes: maxStdoutBytes})
				hookflow.QueueReviewAdvisory(logger, goalScope, nativeThread)
				hookflow.QueueStorageAdvisory(logger, provider, ev.SessionID, nativeThread)
				hookflow.QueueRunawayReminder(logger, provider, nativeThread, hookflow.ResourceTurnEnd(logger, resourceEv))
			} else {
				stopGoal(stdout, logger, goalScope, ev, ad.Mapper, hookflow.JoinAsks(hookflow.StorageCleanupAsk(logger, provider, ev.SessionID), hookflow.ResourceTurnEnd(logger, resourceEv)), activity)
			}
		}
		if st, have := lc.load(ev.SessionID); have && !st.Sealed {
			emitTurn(ad, logger, ev, activity)
			nudgeFlush()
		}
		reconcileOnHook(hook, ev.SessionID, runID, hookStart, pinnedNow, logger)
	case HookSessionStart:
		// The goal and constraints are re-told (a /clear carries them over)
		// before the inline drain, which may spend most of the hook's time.
		// The session's scratch folder is told in the same line. Muse has no
		// session env file, so TMPDIR is not redirected.
		scratch := hookflow.StorageSessionStart(logger, provider, ev.SessionID, goalScope.Checkout, ev.Cwd, "")
		writeContextLine(stdout, logger, func(w io.Writer) {
			hookflow.LifecycleGoalHooks(logger, string(hook), hookflow.GoalEvent{Activity: activity, Scope: goalScope, Storage: scratch, Source: ev.Source, Reason: ev.Reason, EndReasonUnknown: true}, hookStart, w)
		})
		// The session's own WorkflowStarted event is drained inline, under this
		// session's own stripe, right after the append above, so no detached
		// flusher's debounce window can let anything else of this run overtake it.
		inlineAttempt(ad, logger, ev.SessionID, hookStart)
		// Commit stamping is shared by every coding tool: a Muse session sets
		// up its repository's hooks exactly as a Claude Code or Codex one does.
		// A cwd that is not absolute names no repository; git would resolve
		// this process's own directory instead.
		if filepath.IsAbs(ev.Cwd) && devconfig.ResolveInstallGitHook() {
			obgit.InstallAmbient(ev.Cwd, logger.Printf)
		}
	case HookSessionEnd:
		if !ev.folded() {
			hookflow.MarkMissingWorktreeResults(context.Background(), activity, goalScope, ad.Mapper.CaptureContent && !activity.ContentPrivate)
			clearTurnIndex(ad.Spool.Dir, ev.SessionID)
		}
		// Muse kills a SessionEnd hook as the session exits, whatever its
		// timeout, so an inline attempt here dies mid-delivery and leaves a
		// half-sent file the next drain can only discard. Delivery goes to the
		// detached flusher (its own session, so it outlives this process) at
		// once; the journal pass after it is best-effort.
		forceFlusher(logger, ev.SessionID)
		// Muse kills SessionEnd as the session exits: what is left of the
		// session's scratch moves to the trash in a detached child.
		if !ev.folded() {
			hookflow.StorageSessionEnd(logger, provider, ev.SessionID)
		}
		reconcileOnHook(hook, ev.SessionID, runID, hookStart, pinnedNow, logger)
	case HookPostCompact:
		// Muse is not known to take context after a compaction: the next
		// prompt re-tells the goal.
		if !ev.folded() {
			hookflow.RetellOnNextPrompt(logger, goalScope)
		}
		nudgeFlush()
	case HookSubagentStart, HookSubagentStop:
		if hook == HookSubagentStop {
			hookflow.MarkMissingSubagentWorktreeResults(context.Background(), activity, goalScope, ev.SubagentID, "", ad.Mapper.CaptureContent && !activity.ContentPrivate)
		}
		// A subagent the model started is told the goal as its own context;
		// its events are its parent's (folded), and so is its goal. Muse's
		// own observers are not told.
		if hook == HookSubagentStart && ev.folded() && !observerSubagents[ev.SubagentID] {
			writeContextLine(stdout, logger, func(w io.Writer) {
				hookflow.SubagentGoalHooks(logger, string(hook), hookflow.GoalEvent{Scope: goalScope}, w)
			})
		}
		// Muse tears a subagent's hooks down as soon as the subagent is done,
		// the same race as SessionEnd, so a subagent's SessionStarted and
		// SessionEnded go to the detached flusher too; a folded subagent's
		// events sit in its parent's spool, which is the one flushed. A gated
		// call drains its session's backlog first, so a run's WorkflowStarted
		// still reaches core ahead of anything else of it. A subagent's own
		// journal is not reconciled: the join looks for the parent's actions.
		if hook == HookSubagentStop && ev.folded() {
			if st, have := lc.load(ev.SessionID); have && !st.Sealed {
				emitTurn(ad, logger, ev, activity)
			}
		}
		forceFlusher(logger, ev.SessionID)
	default:
		nudgeFlush()
	}
	if hook == HookPostToolUse || hook == HookPostToolUseFailure {
		var paths []string
		if hook == HookPostToolUse && (ev.ToolName == "write_file" || ev.ToolName == "edit_file") {
			paths = hookflow.WrittenFileEffect(ev.ToolResponse)
		}
		worktreeEffect = hookflow.ObserveWorktreeToolResult(worktreeEffect, logger, activity, postTool, goalScope, orgGate.PerCallRules(), false, paths, len(paths) > 0, orgGate)
	}
	// A change made during the end-of-run review is recorded, and a
	// component the call wrote joins the repo's index. PostToolUse is not
	// gated, so a note Muse might not take costs nothing; it is this run's
	// one line, and findings then wait for the next tool.
	if hook == HookPostToolUse || hook == HookPostToolUseFailure && len(worktreeEffect.Findings) != 0 {
		writeContextLine(stdout, logger, func(w io.Writer) {
			local := func(out io.Writer) bool {
				return hookflow.PostToolLocal(out, logger, goalScope, string(hook), ev.Cwd, ev.ToolName, ev.ToolInput, ev.ToolUseID, worktreeEffect)
			}
			if hook != HookPostToolUse {
				local(w)
				return
			}
			// Muse's PostToolUse is async, so no answer stops the result: a
			// check at Block reaches the agent as context (no BlockDecision).
			notice := hookflow.EvaluateToolResultSafety(hookflow.WithTraceActivity(context.Background(), activity), logger, hookflow.ToolResult{Provider: provider,
				SessionRef: ev.SessionID, Tool: ev.ToolName, ToolUseID: ev.ToolUseID, Input: ev.ToolInput, Response: ev.ToolResponse, Delivery: safetyDelivery, AfterReply: afterReply.Add})
			notice.Write(w, logger, string(hook), local)
		})
	}
	if hook == HookPostToolUse || hook == HookPostToolUseFailure {
		drainSafety()
	}
	if personal && hook == HookPostToolUse {
		hookflow.CollectPersonalJudgements(hookflow.WithTraceActivity(context.Background(), activity), logger, goalScope, orgGate, warn)
	}

}

// gatedGoal is what the gated path needs of the goal memory.
type gatedGoal struct {
	warn     func(string)
	personal bool
	// delivery and drain send the gate's findings to core in cloud mode;
	// delivery is nil in Personal mode.
	delivery *store.Delivery
	drain    func()
	activity hookflow.TraceActivity
	scope    constraints.Scope
	start    time.Time
	retell   bool
	org      *hookflow.OrgGate
	// afterReply defers work until the gate has answered.
	afterReply func(func())
}

// refuseUnreadable answers a gated event whose payload could not be parsed. The
// event is unknown, so nothing can be evaluated, and a silent exit 0 would be an
// allow: the answer is the refusal the event's own contract renders.
func refuseUnreadable(hook HookName, stdout io.Writer, logger *log.Logger, activity ...hookflow.TraceActivity) {
	refuse(hook, stdout, logger, "OpenBox could not read this hook payload, so the call was not evaluated", activity...)
}

// refuse answers a gated event with a deny in the event's own contract.
func refuse(hook HookName, stdout io.Writer, logger *log.Logger, reason string, activity ...hookflow.TraceActivity) {
	hookflow.Refuse(logger, stdout, contractFor(hook), reason, activity...)
}

// runGated runs the synchronous gate for one gated event: latch check, local
// redaction, /evaluate, failure policy after the evaluation, approval hold,
// latch on a real HALT, then the closed answer of the event's own contract.
func runGated(ad *Adapter, id Identity, hook HookName, ev *HookEvent, runID string, stdout io.Writer, logger *log.Logger, nudgeFlush func(), goal gatedGoal) {
	ctx := hookflow.WithTraceActivity(context.Background(), goal.activity)
	if goal.personal && hook == HookPreToolUse {
		ctx = hookflow.WithPersonalApproval(ctx)
	}

	localMapped := false
	localContentReady := false
	defer func() {
		if failure := recover(); failure != nil {
			panic(failure)
		}
		if devconfig.Standalone() {
			ad.Mapper.recordLocalActivity(hook, ev, goal.activity, localContentReady)
		} else if !localMapped {
			goal.activity.RecordUnmappedShell()
		}
	}()
	// onHalted renders a halted run's answer to this gated call: no server round
	// trip, the latch is the decided state. Used both for the PRE-gate check and
	// wired onto the gate for a halt this call's OWN drain step discovers: one
	// implementation of "how a halted run answers", not two.
	onHalted := ad.HaltReplayer(logger, stdout, hook, ev, ev.SessionID, nudgeFlush, func() (hookflow.OutputContract, string, string) { return haltReplayTriple(hook, ev) }, goal.activity)

	if hook == HookPreToolUse {
		// Before anything can end the call: whatever the verdict, a call whose
		// hook started is one the journal join must find.
		if err := RecordGateCall(DefaultSpoolDir(), ev.SessionID, ev.ToolName, ev.ToolUseID); err != nil {
			logger.Printf("gate ledger: %v", err)
		}
		// The shell this call runs carries the tool-use id and no session id, so
		// the commit hook finds the (parent) session through this entry. It is
		// written before the verdict, so a slow gate cannot reorder it.
		if err := PutToolUse(DefaultSpoolDir(), ev.ToolUseID, ev.SessionID); err != nil {
			logger.Printf("tool-use index: %v", err)
		}
	}

	if info, halted := hookflow.SessionHalted(runID); halted && !goal.personal {
		onHalted(info)
		return
	}

	// The developer's replies to OpenBox (`ack ...`, `continue Q-n`) are
	// consumed here and reach neither the model nor core; a subagent's
	// prompt is never the developer's. Then a tool call meets the session's
	// local checks; one they deny or hold is answered here too.
	var review *hookflow.CatalystReview
	var catalystSecurity *hookflow.RuntimeATRDecision
	checkSafety := func(in hookflow.SafetyInput) bool {
		in.DeferCatalystVerdict = hook == HookPreToolUse
		in.Personal, in.Delivery = goal.personal, goal.delivery
		in.AfterReply = goal.afterReply
		in.Activity = goal.activity
		in.Contract = contractFor(hook)
		r := hookflow.SafetyGate(ctx, logger, stdout, in)
		goal.activity = goal.activity.WithLocalShell(in, r, ad.Mapper.CaptureContent)
		if goal.drain != nil {
			goal.drain()
		}
		catalystSecurity = r.CatalystSecurity
		private := r.Private || goal.personal && in.Tool == "" && hookflow.IsLegacyApprovalReply(in.Prompt)
		ad.Mapper.CaptureContent = ad.Mapper.CaptureContent && !private
		goal.activity.ContentPrivate = private
		ctx = hookflow.WithTraceActivity(ctx, goal.activity)
		goal.warn(r.Warning)
		localContentReady = true
		return r.Denied
	}

	switch {
	case hook == HookUserPromptSubmit && !ev.folded():
		if checkSafety(hookflow.SafetyInput{Provider: provider, SessionRef: ev.SessionID, Prompt: ev.Prompt, Cwd: ev.Cwd, ProjectRoot: ev.Cwd}) {
			return
		}
		// Only what the developer typed is read as a reply.
		typed, prompt := typedPrompt(ev), hookflow.TypedPrompt(ev.Prompt)
		_, _, _, driftProblem := constraints.ParseDriftReply(prompt)
		driftReply := driftProblem == "" || driftProblem == constraints.DriftTooLong
		if typed && !goal.personal && !driftReply && hookflow.LocalAck(stdout, logger, promptContract, goal.scope, prompt, goal.activity.ForEvaluation(goal.scope)) {
			return
		}
	case hook == HookPreToolUse:
		// `openbox room ...`: carried out by the hook for this session.
		if reply, ok := hookflow.RoomCommand(logger, hookflow.MultiplayerEvent{Scope: goal.scope, Tool: ev.ToolName, Input: ev.ToolInput, Cwd: ev.Cwd}); ok {
			hookflow.ApplyRoomReply(stdout, logger, contractFor(hook), reply)
			return
		}
		if checkSafety(hookflow.SafetyInput{Provider: provider, SessionRef: ev.SessionID, Tool: ev.ToolName, Input: ev.ToolInput,
			Cwd: ev.Cwd, ProjectRoot: ev.Cwd, ToolUseID: ev.ToolUseID, PermissionMode: ev.PermissionMode}) {
			return
		}
		checkCtx, cancel := context.WithDeadline(lms.WithPrivate(ctx, goal.activity.ContentPrivate), evaluator.Deadline(goal.start))
		if ev.folded() && devconfig.GuidedRouting() {
			// The event carries the parent's session. The review must still
			// see a subagent, which can neither ask nor use an answer.
			agent := ev.SubagentID
			if agent == "" {
				agent = ev.SubagentSessionID
			}
			checkCtx = hookflow.WithProviderToolIdentity(checkCtx, ev.SubagentSessionID, agent)
		}
		review = hookflow.ReviewCatalystAttempt(checkCtx, stdout, logger, hookflow.PerCallInput{Contract: contract,
			Scope: goal.scope, Cwd: ev.Cwd, Tool: ev.ToolName, Input: ev.ToolInput, ToolUseID: ev.ToolUseID,
			PermissionMode: ev.PermissionMode, RedactReason: ad.Mapper.RedactContent,
			AutonomousRules: hookflow.CatalystRulesFor(goal.org, goal.scope, ev.Cwd, ev.ToolName, ev.ToolInput)}, catalystSecurity)
		cancel()
		if review == nil {
			return
		}
		// A heavy command waits for memory the resource lane can really
		// grant; a lane that is not there lets it go on.
		if hold := hookflow.ResourceGate(logger, hookflow.ResourceEvent{Agent: "muse", Session: ev.SessionID, Cwd: ev.Cwd, Tool: ev.ToolName, Input: ev.ToolInput}); hold != "" {
			hookflow.ResourceHold(stdout, logger, contractFor(hook), hold, review)
			return
		}
		// The Multiplayer room: another live session on a file this call
		// changes stops it.
		if stop := hookflow.MultiplayerGate(logger, hookflow.MultiplayerEvent{Scope: goal.scope, Tool: ev.ToolName, Input: ev.ToolInput, Cwd: ev.Cwd}, ev.PermissionMode); stop.Text != "" {
			hookflow.ApplyRoomStop(stdout, logger, contractFor(hook), stop, review)
			return
		}
	}

	localContentReady = true

	var spoolObserve, spoolObserveHead func()
	if devEv, ok := ad.Mapper.Map(hook, ev); ok {
		// Threaded once here: whichever of the two closures the gate invokes needs
		// the SAME already-threaded event, and threading it twice would double-put
		// its duration-pairing entry.
		ad.ThreadDuration(&devEv)
		threadModelCallDuration(ad.Durations, &devEv)
		devEv = goal.activity.Mapped(devEv)
		localMapped = true
		if hook == HookPreLLMCall {
			traceModelCall(hook, ev, devEv)
		}
		spoolObserve, spoolObserveHead = ad.GateSpoolers(logger, string(hook), devEv, nudgeFlush)
	}

	var (
		target hookflow.EnforceTarget
		record func(*log.Logger, *HookEvent, decision.Decision, hookflow.ApplyResult)
	)
	switch hook {
	case HookPreToolUse:
		target, record = enforceTarget{id: id, mapper: ad.Mapper, ev: ev, private: goal.activity.ContentPrivate}, recordEnforcement
	case HookPermissionRequest:
		target, record = permissionTarget{id: id, mapper: ad.Mapper, ev: ev}, recordEnforcement
	case HookPreLLMCall:
		target, record = llmTarget{id: id, mapper: ad.Mapper, ev: ev}, recordModelCallEnforcement
	default:
		target, record = newPromptTarget(id, ad.Mapper, ev), recordPromptEnforcement
	}
	gateEvaluator := evaluator
	if hook == HookUserPromptSubmit && !ev.folded() {
		gateEvaluator = hookflow.PromptAlignmentEvaluator(evaluator, goal.scope, ev.Prompt)
	}
	g := hookflow.EnforceGate{
		Warn:      goal.warn,
		Contract:  contractFor(hook),
		Evaluator: gateEvaluator,

		Record:           func(dec decision.Decision, res hookflow.ApplyResult) { record(logger, ev, dec, res) },
		SpoolObserve:     spoolObserve,
		SpoolObserveHead: spoolObserveHead,
		// The latch is read and written under the run id: moving one without the
		// other would silently un-halt a terminated run.
		RunID:      runID,
		Queue:      ad.Engine,
		OnHalted:   onHalted,
		ForceFlush: func() { forceFlusher(logger, ev.SessionID) },
		// The local checks above spent part of the same hook budget.
		Start: goal.start,
	}
	if goal.personal && hook == HookPreToolUse {
		g.Org = goal.org
	}
	res := g.RunReviewed(ctx, logger, stdout, target, review)
	if hook == HookPreToolUse {
		thread := ev.SessionID
		if ev.folded() {
			thread = ev.SubagentSessionID
		}
		hookflow.BeginWorktreeObservation(ctx, hookflow.WorktreeTool{Scope: goal.scope, Thread: thread, Agent: ev.SubagentID, Class: hookflow.ToolClass(builtinTools[ev.ToolName]),
			Cwd: ev.Cwd, Tool: ev.ToolName, ID: ev.ToolUseID, Input: ev.ToolInput,
			Capture: ad.Mapper.CaptureContent && !goal.activity.ContentPrivate}, res)
		// An allowed command sets the commit hooks up wherever it is about
		// to run git, as the Claude Code and Codex adapters do.
		if !res.Refused && devconfig.ResolveInstallGitHook() {
			installForShellCommand(ev, logger)
		}
	}
	// A prompt the gate let through without a word joins the goal memory;
	// one the gate answered still starts the developer's next run.
	if hook == HookUserPromptSubmit && !ev.folded() {
		if !res.Refused && !res.Emitted && !goal.activity.ContentPrivate {
			promptGoal(stdout, logger, goal.scope, ev, goal.retell, goal.start, goal.activity)
		} else {
			prompt := ev.Prompt
			if goal.activity.ContentPrivate {
				prompt = ""
			}
			hookflow.UnreadPromptRun(logger, hookflow.GoalEvent{Scope: goal.scope, Prompt: prompt})
		}
	}
}

// inlineAttempt drains this session's newest events within the inline window
// (hookflow.Engine.InlineAttempt), falling back to the detached flusher.
func inlineAttempt(ad *Adapter, logger *log.Logger, sessionID string, hookStart time.Time) {
	ad.InlineAttempt(logger, sessionID, hookStart, inlineWindow, inlineAttemptTimeout, func() { forceFlusher(logger, sessionID) })
}

// forceFlusher spawns the detached flusher regardless of the realtime_flush
// toggle (hookflow.ForceFlusher).
func forceFlusher(logger *log.Logger, sessionID string) {
	hookflow.ForceFlusher(logger, DefaultSpoolDir(), provider, sessionID)
}

// installForShellCommand installs the commit hooks for a shell tool call. Muse
// runs a command in its tool_input.workdir when it names one, else in cwd.
func installForShellCommand(ev *HookEvent, logger *log.Logger) {
	if c, known := builtinTools[ev.ToolName]; !known || c.Kind != client.ToolShell {
		return
	}
	command, ok := shellcmd.FromToolInput(ev.ToolInput)
	if !ok {
		return
	}
	var in struct {
		Workdir string `json:"workdir"`
	}
	dir := ev.Cwd
	if json.Unmarshal(ev.ToolInput, &in) == nil && filepath.IsAbs(in.Workdir) {
		dir = in.Workdir
	}
	obgit.InstallForCommand(command, dir, logger.Printf)
}

// Model and prompt blocks have a closed native shape. Additional context
// belongs on the next model-facing hook that proceeds.
func acceptsWarningContext(raw []byte) bool {
	if len(raw) == 0 {
		return true
	}
	var out struct {
		Decision string `json:"decision"`
	}
	return json.Unmarshal(raw, &out) == nil && out.Decision != "block"
}

// Tool warnings wait for a model hook. Muse versions with a context-free
// PreToolUse contract still deliver them on PreLLMCall before inference.
func warningContextHook(hook HookName) bool {
	switch hook {
	case HookSessionStart, HookUserPromptSubmit, HookPreLLMCall:
		return true
	}
	return false
}

func warnHookFault(stdout io.Writer, hook HookName, reason string, activity hookflow.TraceActivity) {
	if activity.InvocationID == "" && !activity.ContentPrivate {
		activity = hookflow.NewTraceActivity(provider, string(hook))
	}
	note := activity.HookFaultNotice(reason)
	if warningContextHook(hook) {
		hookflow.WriteWarning(stdout, string(hook), note)
	}
}
