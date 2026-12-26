package claudecode

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"strings"
	"time"

	"github.com/openbox-ai/openbox-shift-left/internal/trace"

	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/safetyhook"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
)

// sessionStartInlineWindow bounds SessionStart's own inline delivery attempt:
// the CC SessionStart hook is otherHookTimeoutSec (5s); this leaves 1s of
// slack for the rest of the hook and process teardown, and is comfortably
// under the window so more than one queued line can still be attempted if a
// backlog is waiting.
const sessionStartInlineWindow = time.Duration(otherHookTimeoutSec-1) * time.Second

// sessionStartAttemptTimeout bounds each individual attempt inside
// sessionStartInlineWindow, strictly less than it: DrainSession never starts
// an attempt it cannot finish, so an attemptTimeout equal to the whole window
// would let even a fast attempt's few milliseconds of real elapsed time push
// the NEXT line's remaining budget below the bound and defer it needlessly.
const sessionStartAttemptTimeout = sessionStartInlineWindow - time.Second

// sessionEndInlineWindow bounds SessionEnd's own inline delivery attempt: the
// CC SessionEnd hook is 15s; this leaves 3s for the git-registry cleanup and
// finops rollup already done earlier in this hook, plus process teardown.
const sessionEndInlineWindow = 12 * time.Second

// sessionEndAttemptTimeout is sessionEndInlineWindow's per-attempt bound, for
// the same reason sessionStartAttemptTimeout is not equal to its window.
const sessionEndAttemptTimeout = 10 * time.Second

// maxStopReasonBytes bounds the one Stop message. Claude Code cuts a hook's
// context and messages at 10,000 characters and documents no limit for a Stop
// reason, so the reason stays under the limit that is known.
const maxStopReasonBytes = 9500

// RunHook executes the observe-only path for one Claude Code hook invocation.
// It is the single engine behind `openbox hook claude-code <event>`, which is
// the only way in: the standalone alias binary it once also served was never
// released and is gone.
//
// Claude Code fails open on a hook that exits 0 with no answer, so a gated
// event never ends that way on a fault. A payload it cannot read and a panic
// both end in a deny on stdout and a panic that reaches the caller, which exits
// with FaultExitCode (see Engine.RunHook). A panic on any other event gates
// nothing, so it is logged and swallowed.
func RunHook(sub string, stdin io.Reader, stdout io.Writer, logger *log.Logger) {
	hookStart := time.Now()
	var activity hookflow.TraceActivity
	defer devconfig.Pin()()
	personal := devconfig.Standalone()
	defer func() {
		r := recover()
		if r == nil {
			return
		}
		if _, refused := r.(hookflow.Fault); refused {
			panic(r)
		}
		if personal {
			warnHookFault(logger, stdout, HookName(sub), r, activity)
			return
		}
		activity.Emit(trace.Record{Stage: "activity.abort", Outcome: "panic"})
		if hook := HookName(sub); hook.Gated() {
			hookflow.RefuseFault(logger, stdout, faultContract(hook), r, activity)
			panic(r)
		}
		logger.Printf("recovered: %v", r)
	}()

	if hookflow.RunSubcommand(logger, provider, DefaultSpoolDir(), sub) {
		return
	}

	hook, err := ParseHookName(sub)
	if err != nil {
		logger.Printf("%v", err)
		return
	}

	activity = hookflow.NewTraceActivity(provider, string(hook))

	// A standalone identity is minted on demand. An install whose identity
	// cannot be resolved fails closed on PreToolUse (the safety check still
	// runs, locally). With nothing installed, PreToolUse runs only the safety
	// check, locally. Any other event is logged and dropped.
	id, err := hookflow.ResolveHookIdentity()
	if err != nil {
		activity.Emit(trace.Record{Stage: "activity.abort", Outcome: "identity_error"})
		if hook != HookPreToolUse {
			logger.Printf("no identity, dropping %s event: %v", hook, err)
			return
		}
		notInstalled := errors.Is(err, hookflow.ErrNotInstalled)
		if notInstalled {
			logger.Printf("no identity (nothing installed), running only the safety check on %s: %v", hook, err)
		} else {
			logger.Printf("no identity, denying %s: %v", hook, err)
		}
		in := hookflow.SafetyInput{Provider: provider, Contract: contract, Activity: activity}
		if ev, perr := hookflow.ReadHookEvent(provider, string(hook), stdin, func(e *HookEvent) string { return e.SessionID }, activity); perr == nil {
			projectDir := ev.Cwd
			if d := os.Getenv("CLAUDE_PROJECT_DIR"); d != "" {
				projectDir = d
			}
			activity = activity.ObserveScope(ev.SessionID, projectDir, ev.ToolName, trace.Correlation{ToolCallID: ev.ToolUseID, TurnID: ev.PromptID, ThreadID: ev.SessionID})
			activity.Emit(trace.Record{Stage: "activity.observed", Outcome: "received"})
			in.Activity = activity
			in.SessionRef, in.Tool, in.Input, in.Cwd, in.ProjectRoot, in.ToolUseID = ev.SessionID, ev.ToolName, ev.ToolInput, ev.Cwd, projectDir, ev.ToolUseID
			in.PermissionMode = ev.PermissionMode
			in.Contract = hookflow.WithNotice(in.Contract, hookflow.Notice{Tool: ev.ToolName})
		} else {
			// Not even the local safety check can read this call.
			if personal {
				warnHookFault(logger, stdout, hook, perr, activity)
				return
			}
			hookflow.RefuseFault(logger, stdout, contract, perr, activity)
			panic(hookflow.Fault{Cause: perr})
		}
		stdout, traceOut := hookflow.TraceHookOutput(provider, string(hook), stdout, hookStart, func() string { return in.SessionRef }, in.Activity)
		defer traceOut()
		if personal {
			warnHookFault(logger, stdout, hook, err, activity)
		} else if notInstalled {
			hookflow.GateUninstalled(logger, stdout, in)
		} else {
			hookflow.DenyUnidentified(logger, stdout, in)
		}
		return
	}

	ev, rawPayload, err := hookflow.ReadHookEventRaw(provider, string(hook), stdin, func(e *HookEvent) string { return e.SessionID }, activity)
	display := readHookDisplay(hook, rawPayload)
	if err != nil {
		if hook.Gated() {
			if personal {
				warnHookFault(logger, stdout, hook, err, activity)
				return
			}
			hookflow.RefuseFault(logger, stdout, faultContract(hook), err, activity)
			panic(hookflow.Fault{Cause: err})
		}
		logger.Printf("dropping %s event: %v", hook, err)
		return
	}

	// Structural fields only (session_id + cwd), never content (INV-2).
	// Restricted to the eleven hooks that already carry a session -> cwd
	// mapping the git trailer needs; the 21 new hook classes add nothing to
	// that map (MessageDisplay/InstructionsLoaded alone would turn this into a
	// per-message file write for information those events do not carry).
	regDir := obgit.DefaultSessionDir()
	if touchesSessionRegistry(hook) {
		if hook == HookSessionEnd {
			if err := obgit.RemoveSessionRecord(regDir, ev.SessionID); err != nil {
				logger.Printf("session registry cleanup: %v", err)
			}
		} else if err := obgit.WriteSessionRecord(regDir, ev.SessionID, ev.Cwd, provider, time.Now()); err != nil {
			logger.Printf("session registry touch: %v", err)
		}
	}

	// Run identity (only a resume opens a new run): resolved before
	// New()/Record(), so the run id this hook's event(s) are stamped with and
	// the latch this hook consults just below agree. Only
	// SessionStart(source=resume) bumps -- NOT clear: measured live against
	// installed Claude Code 2.1.263, a `/clear` mints a DIFFERENT session id
	// 46ms apart (SessionEnd reason=clear, then SessionStart source=clear on a
	// new id core has never seen), so there is no prior run for it to
	// continue; bumping it would file the new session's run under an id that
	// belongs to a DIFFERENT (fresh) session's future record. Every other hook
	// -- and every other SessionStart source -- reads the existing record.
	// Absent/unreadable/corrupt/inconsistent ⇒ generation 0 plus one stderr
	// line (INV-3): a run-identity lookup must never block a tool call or
	// drop an event.
	runStore := obgit.RunStore{Dir: obgit.RunDir(regDir)}
	var run RunIdentity
	if hook == HookSessionStart && isBumpSource(ev.Source) {
		if rec, err := runStore.Bump(ev.SessionID); err != nil {
			logger.Printf("run identity: bump failed, continuing at generation 0: %v", err)
		} else {
			run = RunIdentity{Generation: rec.Generation, RunID: rec.RunID, ContinuedFrom: rec.PreviousRunID}
		}
	} else if rec, err := runStore.Read(ev.SessionID); err != nil {
		logger.Printf("run identity: record unreadable, continuing at generation 0: %v", err)
	} else {
		run = RunIdentity{Generation: rec.Generation, RunID: rec.RunID}
	}
	// The same selection client.runIDFor makes: the minted run id when one
	// exists, else the bare session id (generation 0).
	runID := ev.SessionID
	if run.RunID != "" {
		runID = run.RunID
	}

	// The goal memory's logical session. CLAUDE_PROJECT_DIR is the directory
	// Claude Code was started in and stays fixed while the agent changes
	// directory; the event's cwd is the fallback for a harness without it.
	projectDir := ev.Cwd
	if d := os.Getenv("CLAUDE_PROJECT_DIR"); d != "" {
		projectDir = d
	}
	goalScope := hookflow.LiveGoalScope(provider, ev.SessionID, projectDir, ev.AgentID == "" && ev.AgentType == "", hookStart)
	activity = activity.ObserveScope(ev.SessionID, projectDir, ev.ToolName, trace.Correlation{ToolCallID: ev.ToolUseID, TurnID: ev.PromptID, ThreadID: ev.SessionID})
	activity.Emit(trace.Record{Stage: "activity.observed", Outcome: "received", RunID: runID})
	collectFinopsHook(hook, ev, projectDir, runID).Trace(activity)
	activity.FinopsPromptEligible = hook == HookUserPromptSubmit && ev.AgentID == "" && ev.AgentType == "" && developerTypedPrompt(ev.Source, ev.Prompt)
	stdout, traceOut := hookflow.TraceHookOutput(provider, string(hook), stdout, hookStart, func() string { return ev.SessionID }, activity)
	defer traceOut()
	// The resource lane (optional, fails open): what the session holds is
	// renewed and its questions ride on this hook's one answer line; a
	// session's end lets the lane collect what it left.
	resourceEv := hookflow.ResourceEvent{Agent: "claude", Session: ev.SessionID, Cwd: ev.Cwd, Tool: ev.ToolName, Input: ev.ToolInput, Reason: ev.Reason, Output: ev.ErrorType + ev.toolOutputText()}
	switch hook {
	case HookPostToolUse, HookPostToolUseFailure, HookUserPromptSubmit:
		var finishResources func()
		stdout, finishResources = hookflow.WithResourceNote(stdout, string(hook), hookflow.ResourceNote(logger, resourceEv), 0)
		defer finishResources()
	case HookSessionEnd:
		hookflow.ResourceEnd(logger, resourceEv)
	}
	// Personal Multiplayer (local, fails open): the session's registry
	// record stays current, and the developer's other live sessions in this
	// repository, or an edit one of them also made, ride on this hook's one
	// answer line.
	mpEv := hookflow.MultiplayerEvent{Scope: goalScope, Main: ev.AgentID == "" && ev.AgentType == "", Tool: ev.ToolName, Input: ev.ToolInput, Cwd: ev.Cwd}
	switch hook {
	case HookSessionStart, HookUserPromptSubmit, HookPostToolUse:
		var finishMultiplayer func()
		stdout, finishMultiplayer = hookflow.WithContextNote(stdout, string(hook), hookflow.MultiplayerNote(logger, string(hook), mpEv), 0)
		defer finishMultiplayer()
	case HookSessionEnd:
		hookflow.MultiplayerEnd(logger, mpEv)
	}
	hookCtx := hookflow.WithProviderToolIdentity(hookflow.WithTraceActivity(context.Background(), activity), ev.SessionID, ev.AgentID)
	activity = activity.WithSessionContextFor(projectDir)
	hookCtx = hookflow.WithTraceActivity(hookCtx, activity)
	// Storage cleanup records what a call creates outside the repository:
	// before it runs and after. It never answers the hook.
	switch hook {
	case HookPreToolUse, HookPostToolUse, HookPostToolUseFailure:
		t := hookflow.StorageTool{Provider: provider, Session: ev.SessionID, Tool: ev.ToolName, ToolUseID: ev.ToolUseID,
			Input: ev.ToolInput, Response: ev.ToolResponse, Cwd: ev.Cwd, ProjectDir: projectDir, Failed: hook == HookPostToolUseFailure}
		if hook == HookPreToolUse {
			hookflow.StoragePreTool(logger, t)
		} else {
			hookflow.StoragePostTool(logger, t)
		}
	}
	if ev.AgentID == "" && ev.AgentType == "" {
		if hook == HookSessionStart {
			hookflow.ObserveProtectionStart(provider, projectDir, ev.SessionID, hookStart)
		}
		switch hook {
		case HookUserPromptSubmit:
			// A developer prompt opens a new turn: a decision the agent recorded
			// in the last one is spent or void, even when no turn id was sent.
			hookflow.ResetPersonalWarn(goalScope, activity, true)
			hookflow.RecordDesktopTurn(logger, goalScope, ev.PromptID)
		case HookSessionStart, HookSessionEnd, HookStop:
			hookflow.ResetPersonalWarn(goalScope, activity, hook == HookStop)
			hookflow.RecordDesktopTurn(logger, goalScope, "")
		}
	}
	if hook == HookUserPromptExpansion && ev.HookEventName == string(hook) && ev.ExpansionType == "slash_command" &&
		ev.AgentID == "" && ev.AgentType == "" && developerTypedPrompt(ev.Source, ev.Prompt) {
		hookflow.ObserveGoalExpansion(logger, goalScope, ev.PromptID, ev.Prompt, ev.CommandName)
	}
	// A /clear starts the next session's SessionStart while this SessionEnd
	// may still be reading the transcript and draining the spool; the seal
	// that lets the next session carry the goal over goes first, so it lands
	// within the time that SessionStart waits for it.
	if hook == HookSessionEnd {
		hookflow.LifecycleGoalHooks(logger, string(hook), hookflow.GoalEvent{Scope: goalScope, Reason: ev.Reason}, hookStart, stdout)
	}
	// Org mode (org_constraints, on by default): authored-rule facts on
	// governed calls and acknowledgements of Core's findings. Nil when off.
	orgGate := hookflow.NewOrgGate(provider, ev.SessionID, projectDir, ev.Cwd, managedSettingsFact(),
		func(dir string) string { return obgit.Git{Dir: dir}.CanonicalRemote() },
		func(dir string) string { return obgit.Git{Dir: dir}.Branch() })

	ad := New(id, DefaultSpoolDir())
	ad.Mapper.Run = &run
	ad.Mapper.CaptureContent = ResolveContentCapture()
	ad.Mapper.RedactContent = hookflow.ContentRedactor(ResolveSecretDetection())
	pinnedNow := time.Now()
	ad.Mapper.Now = func() time.Time { return pinnedNow }
	recordHookDisplay(hook, ev, display, activity, ad.Turns, goalScope, ad.Mapper.RedactContent)
	// A prompt kept private keeps its turn's later text off the timeline:
	// marked once the prompt's own checks have run, however the hook ends.
	if hook == HookUserPromptSubmit {
		defer func() {
			if !ad.Mapper.SafetyPrivate && !activity.ContentPrivate {
				return
			}
			if err := ad.Turns.MarkPrivateTurn(ev.SessionID, ev.PromptID); err != nil {
				logger.Printf("timeline: mark private turn: %v", err)
			}
		}()
	}

	if personal && hook == HookPreToolUse {
		hookCtx = hookflow.WithPersonalApproval(hookCtx)
	}

	// A normal return records locally even when cloud mapping is ineligible.
	// Unchecked prompt/tool exits retain only structural evidence.
	localMapped := false
	localContentReady := hook != HookPreToolUse && hook != HookUserPromptSubmit
	defer func() {
		if failure := recover(); failure != nil {
			panic(failure)
		}
		if devconfig.Standalone() {
			ad.Mapper.recordLocalActivity(hook, ev, activity, localContentReady)
		} else if !localMapped {
			activity.RecordUnmappedShell()
		}
	}()

	// Before anything reads the cursor: a resumed or forked sitting inherits a
	// transcript whose earlier turns are already counted. See anchorTurnCursor.
	if hook == HookSessionStart && anchorsTurnCursor(ev.Source) {
		anchorTurnCursor(ad, logger, ev)
	}

	// The usage sent to OpenBox is read here only when ResolveFinops() is set.
	// Local FinOps capture reads the same file on its own path either way.
	if hook == HookSessionEnd && ResolveFinops() {
		if tokens, cost, err := readTranscriptUsage(ev.TranscriptPath, hookflow.CaptureIntervals()); err != nil {
			logger.Printf("finops: transcript usage skipped: %v", err)
		} else if tokens != nil || cost != nil {
			ad.Mapper.Finops = &FinopsUsage{Tokens: tokens, Cost: cost}
		}
	}

	if hook == HookSessionEnd {
		ad.Mapper.Evidence = &EvidenceState{
			Undelivered: ad.Spool.UndeliveredCountFor(ev.SessionID),
			Discarded:   ad.Spool.DiscardedCount(),
		}
	}

	if hook == HookSessionStart {
		posture := effectivePosture()
		ad.Mapper.Posture = &posture
	}

	worktreeTool := func() hookflow.WorktreeTool {
		return hookflow.WorktreeTool{Scope: goalScope, Thread: ev.SessionID, Agent: ev.AgentID, Cwd: ev.Cwd,
			Tool: ev.ToolName, ID: ev.ToolUseID, Input: ev.ToolInput, Response: ev.ToolResponse, Failed: hook == HookPostToolUseFailure,
			Capture: ad.Mapper.CaptureContent && !ad.Mapper.SafetyPrivate && !activity.ContentPrivate}
	}
	nudgeFlush := func() {
		if devconfig.Standalone() {
			return // no server to flush to: nothing is ever sent
		}
		hookflow.RealtimeTrigger{Spool: ad.Spool, Provider: provider}.Maybe(logger, ev.SessionID)
	}

	var afterReply hookflow.AfterReply
	defer afterReply.Run()
	warn := func(string) {}
	if personal || hook == HookPreToolUse {
		stdout = activity.ObserveDecisionOutput(stdout)
	}
	if personal {
		var finish func()
		stdout, warn, finish = hookflow.WithSessionWarnings(stdout, logger, string(hook), provider, ev.SessionID, warningContextHook(hook))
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
		if hook == HookUserPromptSubmit {
			hookflow.CollectPersonalJudgements(hookCtx, logger, goalScope, orgGate, warn)
		}
	}

	// Cloud mode drains the safety gate's findings to core under this hook's
	// delivery coordinates; standalone keeps them local (nil).
	safetyDelivery := hookflow.SafetyDelivery(provider, ev.SessionID, id.DeveloperDID, run.RunID, run.Generation)
	drainSafety := func() {
		hookflow.DrainSafetyFindings(ad.Engine, logger, nudgeFlush, provider, ev.SessionID, id.DeveloperDID, safetyDelivery)
	}
	// The team's signed locks are the safety settings' server-lock layer
	// (cloud only); the fetch gets at most a second of the hook's budget.
	safetyhook.Register(logger, hookStart.Add(time.Second))
	if hook == HookSessionStart && safetyDelivery != nil {
		ad.Mapper.SafetyPosture = hookflow.SafetyPosture(logger)
	}
	if hook == HookStop || hook == HookSessionEnd {
		hookflow.MarkMissingWorktreeResults(hookCtx, activity, goalScope, worktreeTool().Capture)
	} else if hook == HookSubagentStop {
		hookflow.MarkMissingSubagentWorktreeResults(hookCtx, activity, goalScope, ev.AgentID, "", worktreeTool().Capture)
	}
	if hook == HookStop || hook == HookSubagentStop {
		activity.ObserveDecisionResponse(ev.LastAssistantMessage, ad.Mapper.RedactContent, ad.Turns.PrivateTurn(ev.SessionID, ev.PromptID))
		// The end-of-run review is decided and written first: the turn's
		// usage below reads the transcript with no deadline of its own, and
		// must not keep the review from the agent. A SubagentStop never
		// holds the run; its flags are reviewed at the parent's Stop.
		// In a permission mode where an ask is relayed as a deny, the agent
		// stops while the developer's question is open, as on Codex.
		// Storage cleanup's request to remove what the session created rides
		// the same hold (or, in Personal mode, the same queued advisory).
		var cleanup *hookflow.CleanupAsk
		if hook == HookStop && devconfig.GuidedRouting() {
			hookflow.StopMessage(hookCtx, logger, stdout, hookflow.StopEvent{Scope: goalScope, Hook: string(hook),
				StopHookActive: ev.StopHookActive, LastAssistantMessage: ev.LastAssistantMessage,
				NoNativeAsk:    askFor(ev, "", "").NoNativePrompt,
				CaptureContent: ad.Mapper.CaptureContent && !activity.ContentPrivate && !ad.Mapper.SafetyPrivate, Redact: ad.Mapper.RedactContent,
				Cleanup:  hookflow.JoinAsks(hookflow.StorageCleanupAsk(logger, provider, ev.SessionID), hookflow.ResourceTurnEnd(logger, resourceEv)),
				Personal: personal, NativeSession: ev.SessionID, Start: hookStart, MaxReasonBytes: maxStopReasonBytes})
		} else if personal {
			hookflow.RuleHandoffStop(hookCtx, logger, stdout, hookflow.StopEvent{Scope: goalScope, Hook: string(hook), CaptureContent: ad.Mapper.CaptureContent && !activity.ContentPrivate && !ad.Mapper.SafetyPrivate, StopHookActive: ev.StopHookActive, LastAssistantMessage: ev.LastAssistantMessage})
			hookflow.QueueReviewAdvisory(logger, goalScope, ev.SessionID)
			if hook == HookStop {
				hookflow.QueueStorageAdvisory(logger, provider, ev.SessionID, ev.SessionID)
				hookflow.QueueRunawayReminder(logger, provider, ev.SessionID, hookflow.ResourceTurnEnd(logger, resourceEv))
			}
		} else {
			if hook == HookStop {
				cleanup = hookflow.JoinAsks(hookflow.StorageCleanupAsk(logger, provider, ev.SessionID), hookflow.ResourceTurnEnd(logger, resourceEv))
			}
			hookflow.EndOfRunReview(hookCtx, logger, stdout, hookflow.StopEvent{Scope: goalScope, Hook: string(hook),
				StopHookActive: ev.StopHookActive, LastAssistantMessage: ev.LastAssistantMessage,
				NoNativeAsk:    askFor(ev, "", "").NoNativePrompt,
				CaptureContent: ad.Mapper.CaptureContent && !activity.ContentPrivate && !ad.Mapper.SafetyPrivate, Redact: ad.Mapper.RedactContent, Cleanup: cleanup})
		}
		if ResolveFinops() {
			turnEmitter(ad, logger, hook, ev, activity)
			nudgeFlush()
		}
		return
	}

	// The two must agree: deciding to defer the observe copy here and then not
	// running the gate would drop the event.
	//
	// ConfigChange's policy_settings source is never gated (raw compare, not
	// through EnumOr): the vendor documents blocking decisions on it as
	// ignored, and gating it anyway would file an enforcement audit line
	// claiming a block that never happened.
	//
	// Enforcement is always on now (ResolveEnforce always reports true): every
	// gated hook always runs the gate below and reads the latch. There is no
	// longer an observe-only branch for these three hook classes.
	gated := hook.Gated() && (hook != HookConfigChange || ev.Source != policySettingsSource)

	if gated {
		// haltReplayTriple picks the contract and the labels a halted session
		// replays with, per hook: the same choice the gate's own escalation
		// switch below makes.
		haltReplayTriple := func() (hookflow.OutputContract, string, string) {
			var c hookflow.OutputContract = promptContract
			toolName, toolKind := promptToolKind, promptToolKind
			switch hook {
			case HookPreToolUse:
				kind, _, _, _, _ := classifyTool(ev.ToolName)
				c, toolName, toolKind = hookflow.WithNotice(contract, hookflow.Notice{Tool: ev.ToolName}), ev.ToolName, string(kind)
			case HookConfigChange:
				c, toolName, toolKind = configContract, configToolKind, configToolKind
			}
			return c, toolName, toolKind
		}
		// onHalted renders a halted run's answer to this gated call
		// (hookflow.Adapter.HaltReplayer): no server round trip, the latch is the
		// decided state. Used both for the PRE-gate check and wired onto the gate for
		// a halt this call's OWN drain step discovers: one implementation of "how a
		// halted run answers", not two.
		onHalted := ad.HaltReplayer(logger, stdout, hook, ev, ev.SessionID, nudgeFlush, haltReplayTriple, activity)

		if info, halted := hookflow.SessionHalted(runID); halted && !personal {
			// The latch answers before detectors run. Do not spool unchecked
			// prompt or tool content on a safety-enabled device.
			if hook == HookPreToolUse || hook == HookUserPromptSubmit {
				ad.Mapper.SafetyPrivate = hookflow.SafetyEnabled()
			}
			onHalted(info)
			return
		}

		// safetyDenied runs the safety check and, when it denies, records the
		// call: in cloud mode the observe event is spooled so the denied call
		// still reaches the audit trail; in standalone nothing is spooled and
		// the local findings sink is the only record.
		// Its result also marks the event: content a secret or personal-data
		// check matched is withheld from every event this call spools, and
		// the finding the call produced rides on it.
		var catalystSecurity *hookflow.RuntimeATRDecision
		safetyDenied := func(in hookflow.SafetyInput) bool {
			in.DeferCatalystVerdict = hook == HookPreToolUse
			in.Personal, in.Delivery = personal, safetyDelivery
			in.AfterReply = afterReply.Add
			r := hookflow.SafetyGate(hookCtx, logger, stdout, in)
			activity = activity.WithLocalShell(in, r, ad.Mapper.CaptureContent)
			catalystSecurity = r.CatalystSecurity
			catalystSecurity.OnATRReceipt(func(outcome map[string]any) {
				ad.Mapper.SafetyOutcome = outcome
				drainSafety()
			})
			warn(r.Warning)
			if personal && in.Tool == "" && hookflow.IsLegacyApprovalReply(in.Prompt) {
				r.Private = true
			}
			localContentReady = true
			ad.Mapper.SafetyOutcome, ad.Mapper.SafetyPrivate = r.Outcome, r.Private
			activity.ContentPrivate = r.Private
			hookCtx = hookflow.WithTraceActivity(hookCtx, activity)
			drainSafety()
			if !r.Denied {
				return false
			}
			if !devconfig.Standalone() {
				localMapped = true
				if _, err := ad.Observe(hook, ev, activity); err != nil {
					logger.Printf("spool %s event: %v", hook, err)
				}
				nudgeFlush()
			}
			return true
		}

		// Replies are consumed, and a call the safety check or a local check
		// denies is answered, here, before anything is spooled or sent to
		// core. Only a prompt the developer typed can reply: a wakeup the
		// agent scheduled, an SDK or system turn, a task notification, or
		// another session's message (a subagent's report) carries text an
		// agent may have written, so it takes the normal
		// path and never latches, suppresses, allows or overrides anything.
		if hook == HookUserPromptSubmit {
			typed := ev.AgentID == "" && ev.AgentType == "" && developerTypedPrompt(ev.Source, ev.Prompt)
			if !personal && hookflow.RouteReply(stdout, logger, hookflow.ReplyInput{Activity: activity,
				Contract: promptContract, Scope: goalScope, Evaluator: evaluator, Org: orgGate,
				RunID: runID, SessionRef: ev.SessionID, Prompt: ev.Prompt, EventID: ev.PromptID, DeveloperTyped: typed, Start: hookStart,
			}) {
				return
			}
			// The typed-prompt hold: a secret the developer pasted is held
			// before the prompt reaches the model or the goal memory.
			if typed && safetyDenied(hookflow.SafetyInput{Provider: provider, SessionRef: ev.SessionID, Contract: promptContract,
				Prompt: ev.Prompt, Cwd: ev.Cwd, ProjectRoot: projectDir}) {
				return
			}
			localContentReady = true
		}
		var review *hookflow.CatalystReview
		toolContract := hookflow.WithNotice(contract, hookflow.Notice{Tool: ev.ToolName})
		if hook == HookPreToolUse {
			// `openbox room ...`: the agent coordinating with the developer's
			// other live sessions. The hook carries it out for this session
			// and answers with the result; the command never runs.
			if reply, ok := hookflow.RoomCommand(logger, mpEv); ok {
				hookflow.ApplyRoomReply(stdout, logger, toolContract, reply)
				return
			}
			if safetyDenied(hookflow.SafetyInput{Provider: provider, SessionRef: ev.SessionID, Contract: toolContract,
				Tool: ev.ToolName, Input: ev.ToolInput, Cwd: ev.Cwd, ProjectRoot: projectDir, ToolUseID: ev.ToolUseID,
				PermissionMode: ev.PermissionMode}) {
				return
			}
			ctx, cancel := context.WithDeadline(lms.WithPrivate(hookCtx, ad.Mapper.SafetyPrivate), evaluator.Deadline(hookStart))
			review = hookflow.ReviewCatalystAttempt(ctx, stdout, logger, hookflow.PerCallInput{Contract: toolContract,
				Scope: goalScope, Cwd: ev.Cwd, Tool: ev.ToolName, Input: ev.ToolInput, ToolUseID: ev.ToolUseID,
				PermissionMode: ev.PermissionMode, RedactReason: ad.Mapper.RedactContent,
				AutonomousRules: hookflow.CatalystRulesFor(orgGate, goalScope, ev.Cwd, ev.ToolName, ev.ToolInput)}, catalystSecurity)
			cancel()
			if review == nil {
				if ad.Mapper.SafetyOutcome != nil && !devconfig.Standalone() {
					localMapped = true
					if _, err := ad.Observe(hook, ev, activity); err != nil {
						logger.Printf("spool safety outcome: %v", err)
					}
					nudgeFlush()
				}
				return
			}
			if hold := hookflow.ResourceGate(logger, resourceEv); hold != "" {
				hookflow.ResourceHold(stdout, logger, toolContract, hold, review)
				return
			}
			// The Multiplayer room: another live session on a file this call
			// changes stops it (the agent decides in auto mode; otherwise the
			// developer is asked).
			if stop := hookflow.MultiplayerGate(logger, mpEv, ev.PermissionMode); stop.Text != "" {
				hookflow.ApplyRoomStop(stdout, logger, toolContract, stop, review)
				return
			}
		}

		var spoolObserve, spoolObserveHead func()
		if devEv, ok := ad.Mapper.Map(hook, ev); ok {
			// Threaded once here (not through RecordDeferred): whichever of
			// the two closures the gate actually invokes needs the SAME
			// already-threaded event, and threading it twice would double-
			// put its duration-pairing entry.
			ad.ThreadDuration(&devEv)
			devEv = activity.Mapped(devEv)
			localMapped = true
			spoolObserve, spoolObserveHead = ad.GateSpoolers(logger, string(hook), devEv, nudgeFlush)
		}

		var (
			c      hookflow.OutputContract = promptContract
			target hookflow.EnforceTarget  = newPromptTarget(id, ad.Mapper, ev)
			record                         = recordPromptEnforcement
		)
		switch hook {
		case HookPreToolUse:
			c, target, record = toolContract, enforceTarget{id: id, mapper: ad.Mapper, ev: ev}, recordEnforcement
		case HookConfigChange:
			c, target, record = configContract, configSubject{id: id, mapper: ad.Mapper, ev: ev}, recordConfigEnforcement
		}
		gateEvaluator := evaluator
		// Claude Code sends no prompt source today (mapper.go
		// promptSources): a prompt with no source, or source "user", not
		// shaped like an injected turn and not a subagent's, is the
		// developer's, the same evidence an `ack` reply needs.
		trustedReply := hook == HookUserPromptSubmit && ev.AgentID == "" && ev.AgentType == "" &&
			developerTypedPrompt(ev.Source, ev.Prompt)
		if trustedReply {
			gateEvaluator = hookflow.PromptAlignmentEvaluator(evaluator, goalScope, ev.Prompt)
		}
		g := hookflow.EnforceGate{
			Warn:             warn,
			Contract:         c,
			Evaluator:        gateEvaluator,
			Record:           func(dec decision.Decision, res hookflow.ApplyResult) { record(logger, ev, dec, res) },
			SpoolObserve:     spoolObserve,
			SpoolObserveHead: spoolObserveHead,
			RunID:            runID,
			Queue:            ad.Engine,
			OnHalted:         onHalted,
			ForceFlush:       func() { forceFlusher(logger, ev.SessionID) },
			Start:            hookStart,
		}
		if hook == HookPreToolUse {
			g.Org = orgGate
		}
		res := g.RunReviewed(hookCtx, logger, stdout, target, review)
		if hook == HookPreToolUse {
			hookflow.BeginWorktreeObservation(hookCtx, worktreeTool(), res)
			// A commit is often made outside the session's starting
			// repository (a worktree elsewhere, a sibling repo): an allowed
			// command sets the hooks up wherever it is about to run git.
			if !res.Refused && ev.ToolName == "Bash" && ResolveInstallGitHook() {
				if command, ok := shellcmd.FromToolInput(ev.ToolInput); ok {
					obgit.InstallForCommand(command, ev.Cwd, logger.Printf)
				}
			}
		}
		if hook == HookUserPromptSubmit {
			// A tool-injected turn (a task notification, another session's
			// message) is not the developer stating intent, so it starts no
			// run. A prompt whose payload names a subagent was written by the
			// parent agent, not the developer.
			prompt := ev.Prompt
			if kind, _ := machineInjectedPrompt(ev.Source, ev.Prompt); kind != "" {
				prompt = ""
			}
			subagent := strings.TrimSpace(ev.AgentID) != "" || strings.TrimSpace(ev.AgentType) != ""
			goalEv := hookflow.GoalEvent{Scope: goalScope, Prompt: prompt, Subagent: subagent}
			if !res.Refused && !res.Emitted && !ad.Mapper.SafetyPrivate {
				goalEv.PromptID, goalEv.PlanMode = ev.PromptID, ev.PermissionMode == "plan"
				pctx, cancel := context.WithDeadline(lms.WithPrivate(hookCtx, ad.Mapper.SafetyPrivate), evaluator.Deadline(hookStart))
				// The goal memory may take this run's one stdout line (a
				// block a reset left undelivered); findings then wait for
				// the next.
				wrote, consumed := hookflow.HandleDeveloperPrompt(pctx, logger, stdout, hookflow.DeveloperPrompt{Hook: string(hook),
					Event: goalEv, Typed: !subagent && developerTypedPrompt(ev.Source, ev.Prompt), Trusted: trustedReply})
				cancel()
				if !consumed && !wrote && ResolveFindings() {
					hookflow.SurfaceFindings(provider, string(hook), stdout, logger)
				}
			} else {
				// The core gate answered it, or its text is private: the
				// goal memory does not read it, but it is still the
				// developer's next prompt, from an attended session.
				hookflow.UnreadPromptRun(logger, goalEv)
			}
		}
		return
	}

	var worktreeEffect hookflow.WorktreeEffect
	switch hook {
	case HookPostToolUse, HookPostToolUseFailure, HookPermissionDenied:
		worktreeEffect = hookflow.FinishWorktreeObservation(hookCtx, worktreeTool(), hook == HookPermissionDenied)
	}
	// Every hook class that reaches here is never gated (Stop/SubagentStop
	// already returned above, and PreToolUse/UserPromptSubmit/gated
	// ConfigChange always take the branch above): this is the observe-only
	// path, byte-identical to today regardless of enforcement.
	if _, err := ad.Observe(hook, ev, activity); err != nil {
		logger.Printf("spool %s event: %v", hook, err)
	}
	switch hook {
	case HookPostToolUse, HookPostToolUseFailure, HookPermissionDenied:
		var paths []string
		if hook == HookPostToolUse {
			switch ev.ToolName {
			case "Write", "Edit", "MultiEdit":
				paths = hookflow.WrittenFileEffect(ev.ToolResponse)
			}
		}
		worktreeEffect = hookflow.ObserveWorktreeToolResult(worktreeEffect, logger, activity, worktreeTool(), goalScope, orgGate.PerCallRules(),
			hook == HookPermissionDenied, paths, len(paths) > 0, orgGate)
	}
	// A tool result is checked for secrets and threat rules before the
	// drain, so its findings leave with this run and the session counters
	// below already see them.
	var resultNote hookflow.ToolResultNotice
	if hook == HookPostToolUse {
		resultNote = hookflow.EvaluateToolResultSafety(hookCtx, logger, hookflow.ToolResult{Provider: provider,
			SessionRef: ev.SessionID, Tool: ev.ToolName, ToolUseID: ev.ToolUseID, Input: ev.ToolInput, Response: ev.ToolResponse,
			Visibility: ResponseVisibility{}, Delivery: safetyDelivery, BlockDecision: true, AfterReply: afterReply.Add})
	}
	if hook == HookSessionStart || hook == HookSessionEnd || hook == HookPostToolUse || hook == HookPostToolUseFailure {
		drainSafety()
	}
	// The transport lane records the session's project root.
	switch hook {
	case HookSessionStart:
		hookflow.SafetySessionStart(logger, ev.SessionID, projectDir)
	case HookPostToolUse, HookPostToolUseFailure:
	}
	// Local goal memory (SessionEnd sealed it above): SessionStart carries it
	// over a /clear and re-tells it (this run's one stdout line).
	if hook == HookSessionStart {
		octx, cancel := context.WithDeadline(hookCtx, evaluator.Deadline(hookStart))
		orgContext := hookflow.OrgContext(octx, logger, evaluator, orgGate, hookflow.SessionGoalText(goalScope))
		cancel()
		// The session's scratch folder is told in the same line; TMPDIR is
		// pointed at it through the session's env file.
		scratch := hookflow.StorageSessionStart(logger, provider, ev.SessionID, projectDir, ev.Cwd, os.Getenv("CLAUDE_ENV_FILE"))
		hookflow.RunLimitSessionStart(logger, ev.SessionID, os.Getenv("CLAUDE_ENV_FILE"))
		hookflow.LifecycleGoalHooks(logger, string(hook), hookflow.GoalEvent{Activity: activity, Scope: goalScope, OrgContext: orgContext, Storage: scratch, Source: ev.Source, Reason: ev.Reason}, hookStart, stdout)
	}
	// A subagent is told the session's goal and constraints as its own
	// context (this run's one stdout line). Claude Code sends subagent hooks
	// under the parent's session id, so goalScope is the parent's session.
	if hook == HookSubagentStart {
		hookflow.SubagentGoalHooks(logger, string(hook), hookflow.GoalEvent{Scope: goalScope}, stdout)
	}
	// The session's safety ids and once grants end with it.
	if hook == HookSessionEnd {
		hookflow.SafetySessionEnd(logger, ev.SessionID)
		// What is left of the session's scratch moves to the trash in a
		// detached child, outside this hook's budget.
		hookflow.StorageSessionEnd(logger, provider, ev.SessionID)
	}
	// Local constraints' component index: SessionStart warms it for this
	// repo; a PostToolUse that wrote a component folds it in and gives the
	// agent any advisory reuse note for that call (this run's one line).
	if hook == HookSessionStart {
		hookflow.WarmIndex(logger, provider, ev.Cwd)
	}
	if hook == HookPostToolUse || hook == HookPostToolUseFailure {
		hookflow.OrgPostTool(hookCtx, logger, orgGate, ev.ToolName, ev.ToolInput, ev.ToolResponse, hook == HookPostToolUseFailure)
	}
	postWrote := (hook == HookPostToolUse || hook == HookPostToolUseFailure && len(worktreeEffect.Findings) != 0) &&
		resultNote.Write(stdout, logger, string(hook), func(w io.Writer) bool {
			return hookflow.PostToolLocal(w, logger, goalScope, string(hook), ev.Cwd, ev.ToolName, ev.ToolInput, ev.ToolUseID, worktreeEffect)
		})
	if personal && hook == HookPostToolUse {
		hookflow.CollectPersonalJudgements(hookCtx, logger, goalScope, orgGate, warn)
	}

	switch hook {
	case HookSessionStart:
		// The session's own WorkflowStarted event is drained inline, under
		// this session's own stripe, right after the append above -- so no
		// detached flusher's debounce window can let anything else of this
		// run overtake it.
		if !devconfig.Standalone() {
			inlineAttempt(ad, logger, ev.SessionID, hookStart, sessionStartInlineWindow, sessionStartAttemptTimeout)
		}
	case HookSessionEnd:
		// Handled after the finops/git-registry work below, not nudged here.
	default:
		nudgeFlush()
	}

	if (hook == HookPostToolUse && !postWrote) || hook == HookUserPromptSubmit {
		if ResolveFindings() {
			hookflow.SurfaceFindings(provider, string(hook), stdout, logger)
		}
	}

	if hook == HookSessionStart && ResolveInstallGitHook() {
		obgit.InstallAmbient(ev.Cwd, logger.Printf)
	}

	if hook == HookSessionEnd {
		// The same inline attempt, within SessionEnd's own (smaller) budget,
		// falling back to the detached flusher when the window runs out.
		if !devconfig.Standalone() {
			inlineAttempt(ad, logger, ev.SessionID, hookStart, sessionEndInlineWindow, sessionEndAttemptTimeout)
		}
	}
}

// isBumpSource reports whether SessionStart's source enum opens a new run
// generation: ONLY resume does. clear joins
// startup, compact and fork as non-bumping -- a `/clear` was measured live
// (Claude Code 2.1.263) to mint a brand-new session id, ~46ms after the
// SessionEnd that sealed the old one, so the SessionStart it fires next has
// no prior run under ITS id to continue; `--resume` is the one source that
// reuses the id, which is the only case where "continue the run this id
// already has" is a coherent question. EnumOr guards against an
// unrecognized value reading as a bump.
func isBumpSource(source string) bool {
	return hookflow.EnumOr(source, sourceValues) == "resume"
}

// anchorsTurnCursor reports whether a SessionStart opens onto a transcript that
// already holds turns this runtime has counted. `resume` reopens the SAME file
// the previous sitting wrote; `fork` opens a fresh session id over a COPY of the
// parent's history. Both start reading at a point where the prose above the
// cursor is old news. `startup` has no history, `compact` keeps its cursor, and
// `clear` mints a fresh id whose transcript is empty.
func anchorsTurnCursor(source string) bool {
	switch hookflow.EnumOr(source, sourceValues) {
	case "resume", "fork":
		return true
	}
	return false
}

// anchorTurnCursor pins the main-thread turn cursor to the current end of the
// transcript, so the first turn of a resumed or forked sitting reports only what
// that sitting actually spent.
//
// Without it: SessionEnd clears the cursor (Engine.Record -> Turns.ClearSession),
// so a later resume reads from offset 0 and readTurnUsage -- which sums a single
// window from the cursor to EOF -- attributes EVERY earlier turn's tokens to the
// first Stop after the resume. That has always been the behaviour; it stayed
// invisible because the over-counted pair reused activity id `<session>:turn:0`
// and the control plane discarded it as a duplicate of the previous run's first
// turn. Run identity gives the continued run its own run_id, which is part of
// that dedupe key, so the duplicate would now be stored and the whole prior
// sitting billed a second time. `fork` never had the accidental protection --
// a fresh session id collides with nothing -- so it has been over-counting
// outright, and this closes that too.
//
// Best-effort by design (INV-3): a transcript that cannot be stat'ed leaves the
// cursor alone and costs one stderr line. Over-reporting a turn is the failure
// this prevents; failing to start a session would be worse.
func anchorTurnCursor(ad *Adapter, logger *log.Logger, ev *HookEvent) {
	if ev.TranscriptPath == "" {
		return
	}
	fi, err := os.Stat(ev.TranscriptPath)
	if err != nil {
		logger.Printf("finops: turn cursor not anchored for source=%s: %v", ev.Source, err)
		return
	}
	// The main-thread cursor, which is the one Stop reads; a sidechain carries
	// its own agent id and its own file.
	if err := ad.Turns.Write(ev.SessionID, "", hookflow.TurnPos{Offset: fi.Size(), Index: 0}); err != nil {
		logger.Printf("finops: turn cursor not anchored for source=%s: %v", ev.Source, err)
	}
}

// touchesSessionRegistry reports whether hook writes the session -> cwd
// registry the git trailer reads: the existing eleven only. CwdChanged is
// deliberately NOT here -- it is the one new hook that could carry cwd
// information, but whether the common `cwd` field on that payload is pre- or
// post-change is undocumented, and a registry keyed on the wrong one is worse
// than one not touched.
func touchesSessionRegistry(hook HookName) bool {
	switch hook {
	case HookSessionStart, HookUserPromptSubmit, HookPreToolUse, HookPostToolUse,
		HookPostToolUseFailure, HookSessionEnd, HookStop, HookSubagentStop,
		HookSubagentStart, HookPermissionDenied, HookStopFailure:
		return true
	}
	return false
}

// turnEmitter is emitTurn; a test seam for a slow transcript.
var turnEmitter = emitTurn

// emitTurn reads the transcript from the cursor's offset, taking this side of
// the sidechain partition only, spools both halves of the pair, and advances the
// cursor last: a crash then over-reports into the control plane's dedupe rather
// than losing a turn.
func emitTurn(ad *Adapter, logger *log.Logger, hook HookName, ev *HookEvent, activity ...hookflow.TraceActivity) {
	agentID := ev.AgentID
	sidechain := hook == HookSubagentStop
	if sidechain && agentID == "" {
		logger.Printf("finops: SubagentStop without agent_id, skipping turn (would share the main-thread cursor)")
		return
	}

	pos := ad.Turns.Read(ev.SessionID, agentID)
	window, next, err := readTurnUsage(ev.TranscriptPath, pos, sidechain, hookflow.CaptureIntervals())
	if err != nil {
		logger.Printf("finops: turn usage skipped: %v", err)
		return
	}
	if !window.HasUsage {
		if next != pos {
			if err := ad.Turns.Write(ev.SessionID, agentID, next); err != nil {
				logger.Printf("finops: turn cursor write failed: %v", err)
			}
		}
		return
	}

	mapTurn := ad.Mapper.MapTurn
	local := devconfig.Standalone()
	if local {
		mapTurn = ad.Mapper.mapTurn
	}
	started, completed, ok := mapTurn(ev, window, pos.Index)
	if !ok {
		return
	}
	for _, turnEv := range []client.DevEvent{started, completed} {
		if local {
			for _, origin := range activity {
				origin.Local(turnEv, !ad.Mapper.SafetyPrivate)
			}
			continue
		}
		if err := ad.Record(turnEv, activity...); err != nil {
			logger.Printf("finops: spool %s event: %v", turnEv.EventType, err)
			return
		}
	}

	next.Index = pos.Index + 1
	if err := ad.Turns.Write(ev.SessionID, agentID, next); err != nil {
		logger.Printf("finops: turn cursor write failed (window may be re-read): %v", err)
	}
}

// inlineAttempt drains this session's newest events within window
// (hookflow.Engine.InlineAttempt), falling back to the detached flusher.
func inlineAttempt(ad *Adapter, logger *log.Logger, sessionID string, hookStart time.Time, window, attemptTimeout time.Duration) {
	ad.InlineAttempt(logger, sessionID, hookStart, window, attemptTimeout, func() { forceFlusher(logger, sessionID) })
}

// forceFlusher spawns the detached flusher regardless of the realtime_flush
// toggle (hookflow.ForceFlusher).
func forceFlusher(logger *log.Logger, sessionID string) {
	hookflow.ForceFlusher(logger, DefaultSpoolDir(), provider, sessionID)
}

func warningContextHook(hook HookName) bool {
	switch hook {
	case HookUserPromptSubmit, HookPreToolUse, HookPostToolUse:
		return true
	}
	return false
}

func warnHookFault(logger *log.Logger, stdout io.Writer, hook HookName, cause any, activity hookflow.TraceActivity) {
	if activity.InvocationID == "" && !activity.ContentPrivate {
		activity = hookflow.NewTraceActivity(provider, string(hook))
	}
	logger.Printf("OpenBox hook evaluation could not finish: %v", cause)
	note := activity.HookFaultNotice("The hook could not evaluate this action.")
	if warningContextHook(hook) {
		res := hookflow.WriteWarning(stdout, string(hook), note)
		if res.Warned {
			activity.AppliedGovernance("warn", "hook_failure", res)
		}
	}
}
