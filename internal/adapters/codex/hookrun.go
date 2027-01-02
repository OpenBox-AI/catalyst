package codex

import (
	"context"
	"errors"
	"io"
	"log"
	"os"
	"regexp"
	"strings"
	"time"

	obgit "github.com/openbox-ai/openbox-shift-left/internal/adapters/common/git"
	"github.com/openbox-ai/openbox-shift-left/internal/safety/shellcmd"

	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/devconfig"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/hookflow"
	"github.com/openbox-ai/openbox-shift-left/internal/adapters/common/safetyhook"
	"github.com/openbox-ai/openbox-shift-left/internal/client"
	"github.com/openbox-ai/openbox-shift-left/internal/constraints"
	"github.com/openbox-ai/openbox-shift-left/internal/decision"
	"github.com/openbox-ai/openbox-shift-left/internal/lms"
	"github.com/openbox-ai/openbox-shift-left/internal/promptorigin"
	"github.com/openbox-ai/openbox-shift-left/internal/trace"
)

// sessionStartInlineWindow bounds SessionStart's own inline delivery attempt:
// Codex's SessionStart timeout is hotHookTimeoutSec (5s); this leaves 1s of
// slack for process teardown, and is comfortably under the window so more
// than one queued line can still be attempted if a backlog is waiting.
const sessionStartInlineWindow = time.Duration(hotHookTimeoutSec-1) * time.Second

// sessionStartAttemptTimeout bounds each individual attempt inside
// sessionStartInlineWindow, strictly less than it: DrainSession never starts
// an attempt it cannot finish, so an attemptTimeout equal to the whole window
// would let even a fast attempt's few milliseconds of real elapsed time push
// the NEXT line's remaining budget below the bound and defer it needlessly.
const sessionStartAttemptTimeout = sessionStartInlineWindow - time.Second

// maxStopReasonBytes bounds the one Stop message. Codex makes a Stop reason the
// agent's next prompt and shows the agent only the start and the end of one
// over about 2,500 tokens. This counts three bytes for each token, because
// paths use more tokens than prose.
const maxStopReasonBytes = 7500

// sessionEndInlineWindow bounds SessionEnd's own inline delivery attempt.
// Codex clamps SessionEnd's own hook timeout to 3s and logs that it did
// ("clamping SessionEnd hook timeout to 3s in <hooks.json>", measured on
// codex-cli 0.150.0-alpha.8); 2s leaves roughly a second
// for process start, ResolveCredentials and client.New.
const sessionEndInlineWindow = 2 * time.Second

// sessionEndAttemptTimeout is sessionEndInlineWindow's per-attempt bound, for
// the same reason sessionStartAttemptTimeout is not equal to its window.
const sessionEndAttemptTimeout = time.Second

// RunHook executes the path for one Codex hook invocation; the engine behind
// the unified `openbox hook codex <event>` subcommand.
//
// Codex fails open on a hook that exits 0 with no answer or exits non-zero
// other than 2, so a gated event never ends that way on a fault. A payload it
// cannot read and a panic both end in a deny on stdout, the reason on stderr,
// and a panic that reaches the caller, which exits with FaultExitCode (see
// Engine.RunHook). A fault on any other event gates nothing, so it is logged
// and swallowed.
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

	id, err := hookflow.ResolveHookIdentity()
	notInstalled := errors.Is(err, hookflow.ErrNotInstalled)
	ev, raw, parseErr := hookflow.ReadHookPayload[HookEvent](stdin)
	recordSession := true
	if parseErr == nil {
		var start *forkStart
		recordSession, start = hookRecording(hook, ev, !notInstalled, logger)
		if start != nil && err == nil {
			hookflow.LiveGoalScope(provider, ev.SessionID, start.Cwd, ev.AgentID == "" || ev.AgentID == ev.SessionID, start.At)
			start.record(id, ev.SessionID, logger)
		}
	}
	if recordSession {
		activity = hookflow.NewTraceActivity(provider, string(hook))
	} else {
		// Excluded input stays private during the initial security pass as well.
		activity.ContentPrivate = true
		// Each CLI hook is a separate process. Its nested gate and client
		// diagnostics also use the default trace writer. Safety findings have
		// their own journal and still go through the normal checks below.
		defer trace.SetDefault(nil)()
	}

	// A standalone identity is minted on demand. An install whose identity
	// cannot be resolved fails closed on PreToolUse and PermissionRequest
	// (the safety check still runs on a tool call, locally). With nothing
	// installed, PreToolUse runs only the safety check, locally. Any other
	// event is logged and dropped.
	if err != nil {
		activity.Emit(trace.Record{Stage: "activity.abort", Outcome: "identity_error"})
		if (notInstalled && hook != HookPreToolUse) || (hook != HookPreToolUse && hook != HookPermissionRequest) {
			logger.Printf("no identity, dropping %s event: %v", hook, err)
			return
		}
		if notInstalled {
			logger.Printf("no identity (nothing installed), running only the safety check on %s: %v", hook, err)
		} else {
			logger.Printf("no identity, denying %s: %v", hook, err)
		}
	}

	sessionID := ""
	if ev != nil {
		sessionID = ev.SessionID
	}
	if recordSession {
		hookflow.TraceParsedHookIn(provider, string(hook), sessionID, raw, parseErr, ev, activity)
		if parseErr != nil {
			activity.Emit(trace.Record{Stage: "activity.abort", Outcome: "parse_error"})
			if err == nil && !hook.Gated() {
				logger.Printf("dropping %s event: %v", hook, parseErr)
				return
			}
		} else {
			activity = activity.ObserveScope(ev.SessionID, ev.Cwd, ev.ToolName, trace.Correlation{ToolCallID: ev.ToolUseID, TurnID: ev.TurnID, ThreadID: ev.SessionID})
			activity.Emit(trace.Record{Stage: "activity.observed", Outcome: "received"})
		}
		var traceOut func()
		stdout, traceOut = hookflow.TraceHookOutput(provider, string(hook), stdout, hookStart, func() string { return sessionID }, activity)
		defer traceOut()
		// Only a gated event reaches here with a payload it cannot read: not
		// even the local safety check can evaluate the call.
		if parseErr != nil {
			if personal {
				warnHookFault(logger, stdout, hook, parseErr, activity)
				return
			}
			hookflow.RefuseFault(logger, stdout, faultContract(hook), parseErr, activity)
			panic(hookflow.Fault{Cause: parseErr})
		}
	}
	if err != nil {
		in := hookflow.SafetyInput{Provider: provider, Contract: contract, Activity: activity}
		if hook == HookPermissionRequest {
			in.Contract = permissionContract
		}
		if parseErr == nil {
			in.SessionRef, in.Cwd, in.ProjectRoot = ev.SessionID, ev.Cwd, ev.Cwd
			if hook == HookPreToolUse {
				in.Tool, in.Input, in.ToolUseID, in.PermissionMode = ev.ToolName, ev.ToolInput, ev.ToolUseID, ev.PermissionMode
			}
			in.Contract = hookflow.WithNotice(in.Contract, hookflow.Notice{Tool: ev.ToolName})
		}
		if personal {
			warnHookFault(logger, stdout, hook, err, activity)
		} else if notInstalled {
			hookflow.GateUninstalled(logger, stdout, in)
		} else {
			hookflow.DenyUnidentified(logger, stdout, in)
		}
		return
	}

	var goalScope constraints.Scope
	if recordSession {
		goalScope = hookflow.LiveGoalScope(provider, ev.SessionID, ev.Cwd, ev.AgentID == "" || ev.AgentID == ev.SessionID, hookStart)
		capture := collectFinopsHook(hook, ev)
		activity.FinopsPromptEligible = hook == HookUserPromptSubmit && developerTypedPrompt(ev)
		capture.Trace(activity)
		if hook == HookSessionStart {
			hookflow.ObserveProtectionStart(provider, ev.Cwd, ev.SessionID, hookStart)
		}
		activity = activity.WithSessionContextFor(ev.Cwd)
	}
	hookCtx := hookflow.WithProviderToolIdentity(hookflow.WithTraceActivity(context.Background(), activity), ev.SessionID, ev.AgentID)
	// The resource lane (optional, fails open): what the session holds is
	// renewed and its questions ride on this hook's one answer line; a
	// session's end lets the lane collect what it left (first: Codex clamps
	// SessionEnd to 3 s).
	resourceEv := hookflow.ResourceEvent{Agent: "codex", Session: ev.SessionID, Cwd: ev.Cwd, Tool: ev.ToolName, Input: ev.ToolInput, Reason: ev.Reason}
	switch hook {
	case HookPostToolUse, HookUserPromptSubmit:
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
	mpEv := hookflow.MultiplayerEvent{Scope: goalScope, Main: ev.AgentID == "" || ev.AgentID == ev.SessionID, Tool: ev.ToolName, Input: ev.ToolInput, Cwd: ev.Cwd}
	switch hook {
	case HookSessionStart, HookUserPromptSubmit, HookPostToolUse:
		var finishMultiplayer func()
		stdout, finishMultiplayer = hookflow.WithContextNote(stdout, string(hook), hookflow.MultiplayerNote(logger, string(hook), mpEv), 0)
		defer finishMultiplayer()
	case HookSessionEnd:
		hookflow.MultiplayerEnd(logger, mpEv)
	}
	// Storage cleanup records what a call creates outside the repository:
	// before it runs and after. It never answers the hook.
	if recordSession && (hook == HookPreToolUse || hook == HookPostToolUse) {
		t := hookflow.StorageTool{Provider: provider, Session: ev.SessionID, Tool: ev.ToolName, ToolUseID: ev.ToolUseID,
			Input: ev.ToolInput, Response: ev.ToolResponse, Cwd: ev.Cwd, ProjectDir: ev.Cwd}
		if hook == HookPreToolUse {
			hookflow.StoragePreTool(logger, t)
		} else {
			hookflow.StoragePostTool(logger, t)
		}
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
	// A /clear starts the next session's SessionStart while this SessionEnd
	// may still be reading the transcript and draining the spool; the seal
	// that lets the next session carry the goal over goes first, so it lands
	// within the time that SessionStart waits for it.
	if hook == HookSessionEnd {
		hookflow.LifecycleGoalHooks(logger, string(hook), hookflow.GoalEvent{Scope: goalScope, Reason: ev.Reason, EndReasonUnknown: true}, hookStart, stdout)
	}
	// Org mode (org_constraints, on by default). Codex reports no managed
	// settings state and no tool outcome.
	orgGate := hookflow.NewOrgGate(provider, ev.SessionID, ev.Cwd, ev.Cwd, nil,
		func(dir string) string { return obgit.Git{Dir: dir}.CanonicalRemote() },
		func(dir string) string { return obgit.Git{Dir: dir}.Branch() })
	if orgGate != nil {
		orgGate.ToolOutcomeUnknown = true
	}
	ruleScope := goalScope
	if !recordSession {
		ruleScope, _ = hookflow.SourceScopeFor(provider, ev.SessionID, ev.Cwd)
		if orgGate != nil {
			ruleScope = orgGate.Scope
		}
		ruleScope.RuleDecisionsOnly = true
	}

	ad := New(id, DefaultSpoolDir())
	ad.Mapper.CaptureContent = recordSession && ResolveContentCapture() &&
		!(hook == HookUserPromptSubmit && hookflow.ReturnsStopText(goalScope, ev.Prompt))
	ad.Mapper.RedactContent = hookflow.ContentRedactor(ResolveSecretDetection())
	ad.Mapper.ThreadID = os.Getenv(obgit.EnvCodexThreadID)
	pinnedNow := time.Now()
	ad.Mapper.Now = func() time.Time { return pinnedNow }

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
		if recordSession && devconfig.Standalone() {
			ad.Mapper.recordLocalActivity(hook, ev, activity, localContentReady)
		} else if recordSession && !localMapped {
			activity.RecordUnmappedShell()
		}
	}()

	// The usage sent to OpenBox is read here only when ResolveFinops() is set.
	// Local FinOps capture reads the same file on its own path either way.
	if recordSession && hook == HookSessionEnd && ResolveFinops() {
		if tokens, model, err := readRolloutUsage(ev.TranscriptPath, hookflow.CaptureIntervals()); err != nil {
			logger.Printf("finops: rollout usage skipped: %v", err)
		} else if tokens != nil {
			ad.Mapper.Finops = &FinopsUsage{Tokens: tokens, Model: model}
		}
	}

	// Read the turn cursor BEFORE anything spools a SessionEnded event: the
	// engine's own SessionEnded handler calls Turns.ClearSession, so by the time
	// the rollup decision is made below the cursor is already gone. Capturing it
	// here is the difference between "this session emitted turns" and "the cursor
	// happens to be empty right now".
	sessionHadTurns := recordSession && hook == HookSessionEnd && turnsEmitted(ad, ev.SessionID)

	if recordSession && hook == HookSessionEnd {
		ad.Mapper.Evidence = &EvidenceState{
			Undelivered: ad.Spool.UndeliveredCountFor(ev.SessionID),
			Discarded:   ad.Spool.DiscardedCount(),
		}
	}

	if recordSession && hook == HookSessionStart {
		posture := effectivePosture()
		ad.Mapper.Posture = &posture
	}

	worktreeTool := func() hookflow.WorktreeTool {
		return hookflow.WorktreeTool{Scope: goalScope, Thread: ev.SessionID, Agent: ev.AgentID, Turn: ev.TurnID, Cwd: ev.Cwd,
			Tool: ev.ToolName, ID: ev.ToolUseID, Input: ev.ToolInput, Response: ev.ToolResponse,
			Capture: ad.Mapper.CaptureContent && !ad.Mapper.SafetyPrivate && !activity.ContentPrivate}
	}
	nudgeFlush := func() {
		if devconfig.Standalone() {
			return // no server to flush to: nothing is ever sent
		}
		hookflow.RealtimeTrigger{Spool: ad.Spool, Provider: provider}.Maybe(logger, ev.SessionID)
	}

	// Stop and SubagentStop are turn boundaries, not signals and not gated calls,
	// so they short-circuit before the gate. A Stop writes one thing: when the
	// run had flagged changes, `decision:"block"` once with the end-of-run
	// review as its reason, so the agent gets one chance to re-check those
	// changes against the goal and constraints before it hands back to the
	// developer (decided 2026-11-12, reversing the earlier "never block a
	// Stop" stance). stop_hook_active and the session's own review mark keep
	// it to one hold per prompt. A clean run's Stop and every SubagentStop
	// write nothing. The review is written before the turn's usage is read,
	// which has no deadline of its own.
	if hook == HookStop {
		hookflow.MarkMissingTurnWorktreeResults(hookCtx, activity, goalScope, ev.AgentID, ev.TurnID, worktreeTool().Capture)
	} else if hook == HookSessionEnd {
		hookflow.MarkMissingWorktreeResults(hookCtx, activity, goalScope, worktreeTool().Capture)
	} else if hook == HookSubagentStop {
		hookflow.MarkMissingSubagentWorktreeResults(hookCtx, activity, goalScope, ev.AgentID, ev.TurnID, worktreeTool().Capture)
	}
	if hook == HookStop || hook == HookSubagentStop {
		if ruleScope.RuleDecisionsOnly {
			// Authored rules use the excluded session's private envelope.
			// Never create a normal goal session in order to review them.
			hookflow.RuleHandoffStop(hookCtx, logger, stdout, hookflow.StopEvent{Scope: ruleScope, Hook: string(hook), StopHookActive: ev.StopHookActive, LastAssistantMessage: ev.LastAssistantMessage})
			return
		}
		activity.ObserveDecisionResponse(ev.LastAssistantMessage, ad.Mapper.RedactContent, !ad.Mapper.CaptureContent)
		if hook == HookStop {
			hookflow.MarkMissingGoalToolResults(hookCtx, logger, goalScope, activity)
		}
		// Storage cleanup's request to remove what the session created rides
		// the same hold (or, in Personal mode, the same queued advisory).
		storageStop := recordSession && hook == HookStop
		var cleanup *hookflow.CleanupAsk
		if hook == HookStop && devconfig.GuidedRouting() {
			if storageStop {
				cleanup = hookflow.JoinAsks(hookflow.StorageCleanupAsk(logger, provider, ev.SessionID), hookflow.ResourceTurnEnd(logger, resourceEv))
			}
			hookflow.StopMessage(hookCtx, logger, stdout, hookflow.StopEvent{Scope: goalScope, Hook: string(hook),
				StopHookActive: ev.StopHookActive, LastAssistantMessage: ev.LastAssistantMessage, NoNativeAsk: true,
				CaptureContent: ad.Mapper.CaptureContent && !activity.ContentPrivate && !ad.Mapper.SafetyPrivate, Redact: ad.Mapper.RedactContent, Cleanup: cleanup,
				Personal: personal, NativeSession: ev.SessionID, Start: hookStart, MaxReasonBytes: maxStopReasonBytes})
		} else if personal {
			hookflow.RuleHandoffStop(hookCtx, logger, stdout, hookflow.StopEvent{Scope: goalScope, Hook: string(hook), CaptureContent: ad.Mapper.CaptureContent && !activity.ContentPrivate && !ad.Mapper.SafetyPrivate, StopHookActive: ev.StopHookActive, LastAssistantMessage: ev.LastAssistantMessage})
			hookflow.QueueReviewAdvisory(logger, goalScope, ev.SessionID)
			if storageStop {
				hookflow.QueueStorageAdvisory(logger, provider, ev.SessionID, ev.SessionID)
				hookflow.QueueRunawayReminder(logger, provider, ev.SessionID, hookflow.ResourceTurnEnd(logger, resourceEv))
			}
		} else {
			if storageStop {
				cleanup = hookflow.JoinAsks(hookflow.StorageCleanupAsk(logger, provider, ev.SessionID), hookflow.ResourceTurnEnd(logger, resourceEv))
			}
			hookflow.EndOfRunReview(hookCtx, logger, stdout, hookflow.StopEvent{Scope: goalScope, Hook: string(hook),
				StopHookActive: ev.StopHookActive, LastAssistantMessage: ev.LastAssistantMessage, NoNativeAsk: true,
				CaptureContent: ad.Mapper.CaptureContent && !activity.ContentPrivate && !ad.Mapper.SafetyPrivate, Redact: ad.Mapper.RedactContent, Cleanup: cleanup})
		}
		if recordSession && ResolveFinops() {
			turnEmitter(ad, logger, hook, ev, activity)
			nudgeFlush()
		}
		return
	}

	// The two must agree: deciding to defer the observe copy here and then not
	// running the gate would drop the event.
	//
	// Enforcement is always on now (ResolveEnforce always reports true): every
	// gated hook always runs the gate below and reads the latch. There is no
	// longer an observe-only branch for these three hook classes.
	//
	// hook.Gated() (installer.go) is the one source of truth for this set,
	// shared with the installer's own raised-ceiling install: an independent
	// boolean expression here could drift from what got installed.
	gated := hook.Gated()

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
	// delivery coordinates (Codex: the run is the session); standalone keeps
	// them local (nil).
	safetyDelivery := hookflow.SafetyDelivery(provider, ev.SessionID, id.DeveloperDID, ev.SessionID, 0)
	drainSafety := func() {
		hookflow.DrainSafetyFindings(ad.Engine, logger, nudgeFlush, provider, ev.SessionID, id.DeveloperDID, safetyDelivery)
	}
	// The team's signed locks are the safety settings' server-lock layer
	// (cloud only); the fetch gets at most a second of the hook's budget.
	safetyhook.Register(logger, hookStart.Add(time.Second))
	if hook == HookSessionStart && safetyDelivery != nil {
		ad.Mapper.SafetyPosture = hookflow.SafetyPosture(logger)
	}

	if hook == HookPreToolUse {
		// Before any rule reads the session's earlier calls.
		hookflow.MarkFailedCalls(hookCtx, logger, ruleScope, func() []string { return failedCalls(ev.TranscriptPath) })
	}

	if gated {
		// The latch is keyed by session id because the gate below sets no RunID,
		// so EnforceGate.runID falls through to t.SessionID(). Reader and writer
		// must move together: adding a RunID to the gate literal without changing
		// this call would write the latch under one key and read it under another,
		// silently un-halting a terminated session.
		//
		// onHalted renders a halted run's answer to this gated call
		// (hookflow.Adapter.HaltReplayer): no server round trip, the latch is the
		// decided state. Used both for the PRE-gate check and wired onto the gate for
		// a halt this call's OWN drain step discovers: one implementation of "how a
		// halted run answers", not two.
		onHalted := ad.HaltReplayer(logger, stdout, hook, ev, ev.SessionID, nudgeFlush, func() (hookflow.OutputContract, string, string) { return haltReplayTriple(hook, ev) }, activity)
		if !recordSession {
			onHalted = func(info hookflow.SessionHaltInfo) hookflow.ApplyResult {
				c, name, kind := haltReplayTriple(hook, ev)
				dec, res := hookflow.SessionHaltReplay(logger, stdout, info, false, nil, name, c)
				hookflow.RecordEnforcement(logger, ev.SessionID, kind, dec, res)
				return res
			}
		}

		if info, halted := hookflow.SessionHalted(ev.SessionID); halted && !personal {
			// The latch answers before the safety check runs: content it never
			// checked is not spooled on a device with safety on.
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
			activity.ContentPrivate = r.Private || !recordSession
			hookCtx = hookflow.WithTraceActivity(hookCtx, activity)
			drainSafety()
			if !r.Denied {
				return false
			}
			if recordSession && !devconfig.Standalone() {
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
		// core.
		if hook == HookUserPromptSubmit {
			typed := developerTypedPrompt(ev)
			replyScope := goalScope
			if ruleScope.RuleDecisionsOnly {
				if _, _, isRuleAnswer := hookflow.ParseAskReply(hookflow.TypedPrompt(ev.Prompt)); typed && isRuleAnswer {
					replyScope = ruleScope
				}
			}
			if !personal && hookflow.RouteReply(stdout, logger, hookflow.ReplyInput{Activity: activity,
				Contract: promptContract, Scope: replyScope, Evaluator: evaluator, Org: orgGate,
				RunID:      ev.SessionID, // Codex: the wire run_id is the session id
				SessionRef: ev.SessionID, Prompt: ev.Prompt, EventID: ev.TurnID, DeveloperTyped: typed, Start: hookStart,
			}) {
				return
			}
			// The typed-prompt hold: a secret the developer pasted is held
			// before the prompt reaches the model or the goal memory.
			if typed && safetyDenied(hookflow.SafetyInput{Provider: provider, SessionRef: ev.SessionID, Contract: promptContract,
				Prompt: ev.Prompt, Cwd: ev.Cwd, ProjectRoot: ev.Cwd}) {
				return
			}
			localContentReady = true
		}
		var review *hookflow.CatalystReview
		toolContract := hookflow.WithNotice(contract, hookflow.Notice{Tool: ev.ToolName})
		if hook == HookPreToolUse {
			// `openbox room ...`: carried out by the hook for this session.
			if reply, ok := hookflow.RoomCommand(logger, mpEv); ok {
				hookflow.ApplyRoomReply(stdout, logger, toolContract, reply)
				return
			}
			if safetyDenied(hookflow.SafetyInput{Provider: provider, SessionRef: ev.SessionID, Contract: toolContract,
				Tool: ev.ToolName, Input: ev.ToolInput, Cwd: ev.Cwd, ProjectRoot: ev.Cwd, ToolUseID: ev.ToolUseID,
				PermissionMode: ev.PermissionMode}) {
				return
			}
			ctx, cancel := context.WithDeadline(lms.WithPrivate(hookCtx, ad.Mapper.SafetyPrivate), evaluator.Deadline(hookStart))
			review = hookflow.ReviewCatalystAttempt(ctx, stdout, logger, hookflow.PerCallInput{Contract: toolContract,
				Scope: ruleScope, Cwd: ev.Cwd, Tool: ev.ToolName, Input: ev.ToolInput, ToolUseID: ev.ToolUseID,
				ReminderTurnID: ev.TurnID, PermissionMode: ev.PermissionMode, RedactReason: ad.Mapper.RedactContent, AnswerElsewhere: answerInRecordedSession,
				AutonomousRules: hookflow.CatalystRulesFor(orgGate, ruleScope, ev.Cwd, ev.ToolName, ev.ToolInput)}, catalystSecurity)
			cancel()
			if review == nil {
				if recordSession && ad.Mapper.SafetyOutcome != nil && !devconfig.Standalone() {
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
			// changes stops it.
			if stop := hookflow.MultiplayerGate(logger, mpEv, ev.PermissionMode); stop.Text != "" {
				hookflow.ApplyRoomStop(stdout, logger, toolContract, stop, review)
				return
			}
		}

		var spoolObserve, spoolObserveHead func()
		if recordSession {
			// Threaded once here (not through RecordDeferred): whichever of
			// the two closures the gate actually invokes needs the SAME
			// already-threaded event, and threading it twice would double-
			// put its duration-pairing entry.
			if devEv, ok := ad.Mapper.Map(hook, ev); ok {
				ad.ThreadDuration(&devEv)
				devEv = activity.Mapped(devEv)
				localMapped = true
				spoolObserve, spoolObserveHead = ad.GateSpoolers(logger, string(hook), devEv, nudgeFlush)
			}
		}

		var (
			c      hookflow.OutputContract = promptContract
			target hookflow.EnforceTarget  = newPromptTarget(id, ad.Mapper, ev)
			record                         = recordPromptEnforcement
		)
		switch hook {
		case HookPreToolUse:
			c, target, record = toolContract, enforceTarget{id: id, mapper: ad.Mapper, ev: ev}, recordEnforcement
		case HookPermissionRequest:
			c, target, record = hookflow.WithNotice(permissionContract, hookflow.Notice{Tool: ev.ToolName}), permissionTarget{id: id, mapper: ad.Mapper, ev: ev}, recordPermissionEnforcement
		}
		gateEvaluator := evaluator
		if hook == HookUserPromptSubmit && developerTypedPrompt(ev) {
			gateEvaluator = hookflow.PromptAlignmentEvaluator(evaluator, goalScope, ev.Prompt)
		}
		g := hookflow.EnforceGate{
			Warn:      warn,
			Contract:  c,
			Evaluator: gateEvaluator,
			Record: func(dec decision.Decision, res hookflow.ApplyResult) {
				if recordSession || res.Refused || res.Redacted || res.Warned || dec.Evaluation.WouldBlock() {
					record(logger, ev, dec, res)
				}
			},
			SpoolObserve:     spoolObserve,
			SpoolObserveHead: spoolObserveHead,
			// RunID deliberately unset: see the latch-key note above.
			Queue:      ad.Engine,
			OnHalted:   onHalted,
			ForceFlush: func() { forceFlusher(logger, ev.SessionID) },
			Start:      hookStart,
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
		// A gate that already wrote owns stdout; appending findings after it
		// would put a second JSON document on the same stream. The goal
		// memory may take the line too (a block a reset left undelivered);
		// findings then wait for the next prompt.
		if recordSession && hook == HookUserPromptSubmit {
			// A prompt whose payload names a subagent was written by the
			// parent agent, not the developer.
			subagent := !developerTypedPrompt(ev)
			goalEv := hookflow.GoalEvent{Scope: goalScope, Prompt: ev.Prompt, Subagent: subagent}
			if !res.Refused && !res.Emitted && !ad.Mapper.SafetyPrivate {
				goalEv.PromptID = ev.TurnID
				// Main-session prompts use the same origin check as typed
				// acknowledgements; TurnID binds redelivery.
				pctx, cancel := context.WithDeadline(lms.WithPrivate(hookCtx, ad.Mapper.SafetyPrivate), evaluator.Deadline(hookStart))
				wrote, consumed := hookflow.HandleDeveloperPrompt(pctx, logger, stdout, hookflow.DeveloperPrompt{Hook: string(hook),
					Event: goalEv, Typed: !subagent, Trusted: !subagent})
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
	var postTool hookflow.WorktreeTool
	if hook == HookPostToolUse {
		// The paired result proves a tool ran. Its generic response does
		// not say whether any requested file mutation succeeded.
		postTool = worktreeTool()
		postTool.InProgress = hookflow.CodexShellStillRunning(ev.ToolResponse)
		worktreeEffect = hookflow.FinishWorktreeObservation(hookCtx, postTool, false)
	}
	// Every hook class that reaches here is never gated (Stop/SubagentStop
	// already returned above, and PreToolUse/UserPromptSubmit/PermissionRequest
	// always take the branch above): this is the observe-only path,
	// byte-identical to today regardless of enforcement.
	if recordSession {
		if _, err := ad.Observe(hook, ev, activity); err != nil {
			logger.Printf("spool %s event: %v", hook, err)
		}
	}
	if hook == HookPostToolUse {
		worktreeEffect = hookflow.ObserveWorktreeToolResult(worktreeEffect, logger, activity, postTool, ruleScope, orgGate.PerCallRules(), false, nil, false, orgGate)
	}
	// A tool result is checked for secrets and threat rules before the
	// drain, so its findings leave with this run and the session counters
	// below already see them. Codex declares no response visibility: every
	// string of a tool_response is taken to reach the model.
	var resultNote hookflow.ToolResultNotice
	if hook == HookPostToolUse {
		resultNote = hookflow.EvaluateToolResultSafety(hookCtx, logger, hookflow.ToolResult{Provider: provider,
			SessionRef: ev.SessionID, Tool: ev.ToolName, ToolUseID: ev.ToolUseID, Input: ev.ToolInput, Response: ev.ToolResponse,
			Delivery: safetyDelivery, BlockDecision: true, AfterReply: afterReply.Add})
	}
	if hook == HookSessionStart || hook == HookSessionEnd || hook == HookPostToolUse {
		drainSafety()
	}
	// The transport lane records the session's project root.
	if hook == HookSessionStart {
		hookflow.SafetySessionStart(logger, ev.SessionID, ev.Cwd)
	}
	// Local goal memory (SessionEnd sealed it above): SessionStart carries it
	// over a /clear and re-tells it (this run's one stdout line).
	if hook == HookSessionStart {
		// Codex's SessionEnd reason is only "other", so a /clear cannot
		// tell a cleared session from one that exited (EndReasonUnknown).
		octx, cancel := context.WithDeadline(hookCtx, evaluator.Deadline(hookStart))
		orgContext := hookflow.OrgContext(octx, logger, evaluator, orgGate, hookflow.SessionGoalText(goalScope))
		cancel()
		// The session's scratch folder is told in the same line. Codex has
		// no session env file, so TMPDIR is not redirected.
		var scratch string
		if recordSession {
			scratch = hookflow.StorageSessionStart(logger, provider, ev.SessionID, ev.Cwd, ev.Cwd, "")
		}
		hookflow.LifecycleGoalHooks(logger, string(hook), hookflow.GoalEvent{Activity: activity, Scope: goalScope, OrgContext: orgContext, Storage: scratch, Source: ev.Source, Reason: ev.Reason, EndReasonUnknown: true}, hookStart, stdout)
	}
	// A subagent is told the session's goal and constraints as its own
	// context (this run's one stdout line). Codex documents that subagent
	// hooks use the parent session id, so goalScope is the parent's session.
	if hook == HookSubagentStart {
		hookflow.SubagentGoalHooks(logger, string(hook), hookflow.GoalEvent{Scope: goalScope}, stdout)
	}
	// The session's safety ids and once grants end with it.
	if hook == HookSessionEnd {
		hookflow.SafetySessionEnd(logger, ev.SessionID)
		// Codex clamps SessionEnd to 3 s: what is left of the session's
		// scratch moves to the trash in a detached child.
		if recordSession {
			hookflow.StorageSessionEnd(logger, provider, ev.SessionID)
		}
	}
	// Local constraints' component index: SessionStart warms it for this
	// repo; a PostToolUse that wrote a component folds it in and gives the
	// agent any advisory reuse note for that call (this run's one line).
	if recordSession && hook == HookSessionStart {
		hookflow.WarmIndex(logger, provider, ev.Cwd)
	}
	if hook == HookPostToolUse {
		hookflow.OrgPostTool(hookCtx, logger, orgGate, ev.ToolName, ev.ToolInput, ev.ToolResponse, false)
	}
	postWrote := hook == HookPostToolUse &&
		resultNote.Write(stdout, logger, string(hook), func(w io.Writer) bool {
			return hookflow.PostToolLocal(w, logger, goalScope, string(hook), ev.Cwd, ev.ToolName, ev.ToolInput, ev.ToolUseID, worktreeEffect)
		})
	if personal && hook == HookPostToolUse {
		hookflow.CollectPersonalJudgements(hookCtx, logger, goalScope, orgGate, warn)
	}

	if !recordSession {
		return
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
		// Handled after the finops rollup below, not nudged here.
	default:
		nudgeFlush()
	}

	// Never a blocking field (INV-3); categories/counts only (INV-2); PostToolUse
	// is stat-guarded.
	if (hook == HookPostToolUse && !postWrote) || hook == HookUserPromptSubmit {
		if ResolveFindings() {
			hookflow.SurfaceFindings(provider, string(hook), stdout, logger)
		}
	}

	if hook == HookSessionStart && ResolveInstallGitHook() {
		obgit.InstallAmbient(ev.Cwd, logger.Printf)
	}

	if hook == HookSessionEnd {
		mapRollup := ad.Mapper.MapUsageRollup
		local := devconfig.Standalone()
		if local {
			mapRollup = ad.Mapper.mapUsageRollup
		}
		// The session rollup fires ONLY when no turn
		// pair was emitted for this session. Per-turn is the primary record; the
		// rollup survives for sessions where Stop never fired at all -- a crash, a
		// kill, or a surface that does not run the hook. Those are not rare (the
		// 3 s SessionEnd ceiling and the vendor's idle rule both produce them), so
		// dropping the rollup outright would lose real data, while keeping both
		// unconditionally would ship the same tokens twice under two activity ids.
		if sessionHadTurns {
			logger.Printf("finops: per-turn pairs were emitted; skipping the session rollup to avoid double-counting")
		} else if started, completed, ok := mapRollup(ev); ok {
			for _, usageEv := range []client.DevEvent{started, completed} {
				if local {
					activity.Local(usageEv, !ad.Mapper.SafetyPrivate)
					continue
				}
				if err := ad.Record(usageEv, activity); err != nil {
					logger.Printf("finops: spool %s event: %v", usageEv.EventType, err)
					break
				}
			}
		}
	}

	if hook == HookSessionEnd {
		// The same inline attempt, within SessionEnd's own (smaller) budget,
		// falling back to the detached flusher when the window runs out.
		if !devconfig.Standalone() {
			inlineAttempt(ad, logger, ev.SessionID, hookStart, sessionEndInlineWindow, sessionEndAttemptTimeout)
		}
	}
}

// developerTypedPrompt reports whether a UserPromptSubmit came from the
// developer. This is the strongest signal Codex's payload carries, and it is
// weaker than Claude Code's prompt source. The UserPromptSubmit input
// (codex-rs/hooks/src/events/user_prompt_submit.rs at rust-v0.166.0) is
// session_id, turn_id, transcript_path, cwd, hook_event_name, model,
// permission_mode and prompt, plus agent_id and agent_type, which upstream
// fills only from the optional subagent context. There is no prompt source,
// so the only provenance is "inside a subagent or not": a prompt with either
// subagent field set was written by the parent agent and never replies or is
// held as typed. A prompt shaped like one a tool delivers (a task
// notification, another session's message, reminders with nothing typed
// after them: promptorigin.Classify) is not typed either, whatever text it
// carries, and neither is the Codex app's own request for task suggestions
// (generatedSuggestionRequest). Every other prompt is treated as the
// developer's. When Codex adds a source field, this is the place to require
// it.
func developerTypedPrompt(ev *HookEvent) bool {
	return strings.TrimSpace(ev.AgentID) == "" && strings.TrimSpace(ev.AgentType) == "" &&
		promptorigin.Classify(ev.Prompt) == "" && !generatedSuggestionRequest(ev)
}

// suggestionRequestOpening is how the Codex app opens its request for task
// suggestions, which it submits as a prompt in a session with no transcript.
// The should and should-not guidance in it is written for the model, so it
// states no developer goal or rule and cannot answer a held action.
var suggestionRequestOpening = regexp.MustCompile(`\A# Overview\s+Generate \d+ to \d+ (?:\w+ )?suggestions for what this user can do with Codex\b`)

func generatedSuggestionRequest(ev *HookEvent) bool {
	return ev.TranscriptPath == "" && suggestionRequestOpening.MatchString(strings.TrimSpace(ev.Prompt))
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
