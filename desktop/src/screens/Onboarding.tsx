import { useEffect, useRef, useState } from "react";
import { WhatIsSent } from "../ui/what-is-sent";
import { Explain } from "../ui/explain";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from "@/components/ui/select";
import { useApp } from "../app-context";
import { Icon } from "../ui/icons";
import { messageOf } from "../cli/bridge";
import { isSessionList, pinnedRuntime } from "../cli/types";
import { markBetaWelcomeSeen, showBetaWelcome } from "../beta";
import { forgetSetupFinished, markOnboardingComplete, setupFinishedAt, type OnboardingMode, type OnboardingStep } from "../onboarding-progress";
import type { SetupRequest, SetupState } from "../platform/types";
import { Button } from "../ui/controls";
import { Note, SettingRow } from "../ui/layout";
import { useMenuCommand } from "../ui/menu";
import { Card, ErrorNote, Modal, Spinner, StepList, ToolLogo, listNames, toolName } from "../ui/parts";
import type { Section } from "../ui/sections";
import { useRecheckOnFocus } from "./AgentSignIn";
import { AgentStatus, AgentTitle, BundledAccountRow, modelChoice, useBundledModelCheck } from "./BundledAgent";
import { choiceOf, modelItems } from "./DefaultModel";
import type { LiveMonitorSummary } from "./Scan";
import { BrowserWait } from "./SignIn";
import { useSetupPrerequisites } from "./setup-prerequisites";
import { AdminStepFailure, WhatChanges, adminFailureKind, adminStepDetailOf, hookOwners } from "./AdminStep";
import { SetupRollbackNote } from "./SetupRollback";
import { requestStart } from "./workspace/start-request";
import { ANALYTICS_NOTICE } from "./Analytics";
import { OpenInTerminal } from "./open-agent";
import { AgentNotSupported, useAgentSupport } from "./workspace/support";
import { SUGGESTIONS } from "./workspace/NewSession";
import { BETA_WELCOME_LEDE, BetaWelcome, SETUP_STEPS, SetupPage, SetupProgress, type Start } from "./Welcome";
import { cn } from "cn";
import { Disclosure } from "../ui/disclosure";
import { Callout } from "../ui/callout";

export type Step = OnboardingStep;
/** Setup's first screen, Choose agents, under every name an earlier build or a restored setup used for its steps. */
const CHOOSE: Step[] = ["welcome", "admin", "account", "agents", "settings"];
const active = (state: SetupState) => ["running", "awaiting_browser", "rolling_back"].includes(state.phase);
const idle: SetupState = { phase: "idle", message: "" };
const https = (value: string) => {
  try { return new URL(value).protocol === "https:"; } catch { return false; }
};

/** Choices remain in memory; native owns installation and recovery after Turn on Catalyst. */
export default function Onboarding({ discovery, onFinish, onUninstall, onOpenSettings, initialStep = "welcome", initialMode = "standalone", initialOrganization = "", initialAnalytics = true, onBackFromAgents }: {
  discovery?: ReturnType<typeof useSetupPrerequisites>;
  onFinish: (section: Section | undefined, mode: OnboardingMode) => void;
  onUninstall?: () => void;
  onOpenSettings?: () => void;
  liveMonitor?: LiveMonitorSummary;
  initialStep?: Step;
  initialMode?: Start;
  initialOrganization?: string;
  initialAnalytics?: boolean;
  onBackFromAgents?: () => void;
}) {
  const { platform } = useApp();
  // A beta build opens on the private beta's welcome, once, before Welcome.
  const [step, setStep] = useState<Step>(() => (initialStep === "welcome" && showBetaWelcome() ? "beta" : initialStep));
  const [feedback, setFeedback] = useState(false);
  // Setup asks nothing about an organization: a reconnect in organization mode keeps that mode.
  const [mode] = useState<Start>(initialMode);
  const [picked, setPicked] = useState<string[] | null>(null);
  // The agents of the setup that this page started. One that began before the window was reopened does not say.
  const [settingUp, setSettingUp] = useState<readonly string[]>([]);
  const [choice, setChoice] = useState<string | null>(null);
  // On unless turned off: being told when an agent waits on you is most of what OpenBox is for.
  const [notifications] = useState(true);
  // On unless turned off in Settings: setup says so instead of asking, and native setup keeps an earlier "off".
  const [analytics] = useState(initialAnalytics);
  const [organization, setOrganization] = useState(initialOrganization);
  const [selfHosted, setSelfHosted] = useState(false);
  const [backend, setBackend] = useState("");
  const [core, setCore] = useState("");
  const [state, setState] = useState<SetupState>(idle);
  const [error, setError] = useState<string | null>(null);
  // What the bridge said about the error above, shown under its Details.
  const [errorDetail, setErrorDetail] = useState<string | null>(null);
  // Turn on Catalyst was pressed with no agent or no model chosen: both are outlined in red.
  const [tried, setTried] = useState(false);
  const [observing, setObserving] = useState(true);
  const [actionBusy, setActionBusy] = useState(false);
  const [checkingAgents, setCheckingAgents] = useState(false);
  // The screen after Choose your agents, before anything is installed: Allow background checks, or
  // its decline. Setup's native state decides every screen after that.
  const [gate, setGate] = useState<"approval" | "declined" | null>(null);
  const [help, setHelp] = useState(false);
  // The local checks' download speed, in bytes a second, measured from the first progress seen.
  const [rate, setRate] = useState<number | null>(null);
  const jevStart = useRef<{ at: number; bytes: number } | null>(null);
  // Cancel setup asked to go back to the agents: the phase it ends in must not move setup on again.
  const cancelled = useRef(false);

  const [verifiedSetup, setVerifiedSetup] = useState<string | null>(null);
  // The furthest the progress bar has got: a stage found on the way (an administrator step) raises
  // the total, and the bar must not move backwards when it does.
  const furthest = useRef(0);
  // A first run stays on Catalyst is on until the developer moves on; a setup reopened at the agents
  // (switching who OpenBox is for) finishes as soon as protection is on.
  const firstRun = initialStep !== "agents";
  const submitting = useRef(false);
  const mounted = useRef(true);
  const finished = useRef(false);
  const busy = submitting.current || active(state) || actionBusy;
  // Reuse the shell's initial discovery. After rollback we need a fresh snapshot.
  const initial = state.phase === "rolled_back" || state.phase === "recovery_required" ? undefined : discovery;
  const independent = useSetupPrerequisites(!initial && !active(state) && state.phase !== "complete");
  const checks = initial ?? independent;
  const [settingsRequested, setSettingsRequested] = useState(false);
  useMenuCommand("settings", () => {
    if (step === "welcome" && state.phase === "idle" && !busy) setSettingsRequested(true);
  });
  useEffect(() => {
    if (!settingsRequested || observing) return;
    setSettingsRequested(false);
    if (step === "welcome" && state.phase === "idle" && !busy) onOpenSettings?.();
  }, [settingsRequested, observing, step, state.phase, busy, onOpenSettings]);
  // The beta welcome names Send Feedback only when this build can send it.
  useEffect(() => {
    if (step !== "beta") return;
    let live = true;
    platform.feedbackEnabled().then((on) => { if (live) setFeedback(on); }, () => undefined);
    return () => { live = false; };
  }, [platform, step]);

  // Listen first so reopening a webview cannot lose an in-progress transaction.
  useEffect(() => {
    mounted.current = true;
    let live = true;
    let off: (() => void) | undefined;
    let heard = false;
    void platform.onSetupState((next) => {
      heard = true;
      if (live) setState(next);
    }).then(async (unsubscribe) => {
      if (!live) return unsubscribe();
      off = unsubscribe;
      const current = await platform.setupStatus();
      if (live && !heard) setState(current);
    }).catch((e: unknown) => {
      if (live) {
        setError("Couldn’t check whether an earlier setup needs finishing.");
        setErrorDetail(messageOf(e));
        setState({ phase: "recovery_required", message: "Choose Recover setup before you start setup." });
      }
    }).finally(() => { if (live) setObserving(false); });
    return () => { live = false; mounted.current = false; off?.(); };
  }, [platform]);

  useEffect(() => {
    if (state.phase === "running") { setGate(null); forgetSetupFinished(); }
    if (cancelled.current && (state.phase === "idle" || state.phase === "rolled_back")) { cancelled.current = false; return; }
    if (state.phase !== "idle") setStep("done");
  }, [state.phase]);
  useEffect(() => {
    const jev = state.jev;
    if (!jev) { jevStart.current = null; setRate(null); return; }
    const now = performance.now();
    const start = jevStart.current;
    if (!start || jev.received < start.bytes) { jevStart.current = { at: now, bytes: jev.received }; return; }
    const seconds = (now - start.at) / 1000;
    if (seconds >= 0.5 && jev.received > start.bytes) setRate((jev.received - start.bytes) / seconds);
  }, [state.jev?.received, state.jev?.total]); // eslint-disable-line react-hooks/exhaustive-deps -- the two numbers stand for the download
  // Turning Catalyst on never starts a Security Check: the developer runs one from Protection when they choose.

  function finish(section?: Section) {
    if (finished.current) return;
    try {
      const completedMode = state.mode ?? mode;
      markOnboardingComplete(completedMode);
      finished.current = true;
      onFinish(section ?? (bundled ? "protection" : undefined), completedMode);
    } catch (e) {
      setError("Catalyst is installed, but your setup choices weren’t saved. Try again.");
      setErrorDetail(messageOf(e));
    }
  }
  useEffect(() => { if (state.phase === "complete" && !firstRun) finish(); }, [state.phase]);

  const tools = checks.doc?.tools ?? [];
  // Every signed-in agent is ticked until the developer changes the list.
  const selected = picked ?? tools.filter((t) => t.selected || (t.installed && t.sign_in === "signed_in")).map((t) => t.provider);
  const chosen = tools.filter((t) => selected.includes(t.provider));
  const agentsReady = chosen.length > 0 && chosen.length === selected.length && chosen.every((t) => t.installed && t.sign_in === "signed_in");
  const missingAgents = selected.filter((provider) => !tools.some((tool) => tool.provider === provider && tool.installed)).map(toolName);
  const signedOutAgents = chosen.filter((tool) => tool.installed && tool.sign_in !== "signed_in").map((tool) => toolName(tool.provider));
  const offered = (checks.doc?.checker_options ?? []).filter((o) => selected.includes(o.provider) && o.available);
  const items = modelItems(offered, { first: selected[0], recommend: true });
  const bundled = tools.some((t) => pinnedRuntime(t.runtime_source));
  const saved = checks.doc?.default_model;
  const savedChoice = saved ? choiceOf(saved.provider, saved.model) : "";
  // The saved model, else the recommended one (the list's first), is chosen until the developer picks another.
  const value = choice ?? (items.some((i) => i.value === savedChoice) ? savedChoice : items.find((i) => !i.disabled)?.value ?? "");
  const modelReady = items.some((i) => i.value === value && !i.disabled);
  const orgReady = mode !== "org" || (selfHosted ? https(backend.trim()) && https(core.trim()) : organization.trim() !== "");
  const blocked = checks.doc?.setup_blocked_reason;
  const selection = modelReady ? modelChoice(value, offered) : null;
  const requiresModelCheck = chosen.some((t) => t.provider === selection?.provider && pinnedRuntime(t.runtime_source));
  const choosing = CHOOSE.includes(step);
  const modelCheck = useBundledModelCheck(requiresModelCheck ? selection : null, checks.revision, choosing || step === "done", () => void checkModel());
  useRecheckOnFocus(!busy && !checkingAgents && !modelCheck.busy && choosing, checks.reload);
  const setupSelection = JSON.stringify({ selected, selection, revision: checks.revision });
  const modelConfirmed = !requiresModelCheck || (modelCheck.verified && verifiedSetup === setupSelection);
  const ready = !blocked && agentsReady && modelReady && orgReady && !checks.loading && !checks.error && !observing;
  const pendingNames = [...missingAgents, ...signedOutAgents];
  // No agent ticked, or no model chosen: Turn on Catalyst stays pressable and says what is missing.
  const choiceMissing = !checks.loading && !blocked && !checks.error && !observing
    && (selected.length === 0 || (pendingNames.length === 0 && !modelReady));
  const invalid = tried && choiceMissing;

  async function checkModel() {
    setVerifiedSetup(null);
    if (await modelCheck.check() && mounted.current) setVerifiedSetup(setupSelection);
  }

  async function install() {
    if (submitting.current || active(state) || !ready || !modelConfirmed || state.phase === "recovery_required") return;
    if (!selection) return;
    submitting.current = true;
    cancelled.current = false;
    forgetSetupFinished();
    setGate(null);
    setError(null);
    setErrorDetail(null);
    setState({ phase: "running", message: "Checking prerequisites…", mode });
    const request: SetupRequest = {
      providers: selected, mode,
      default_model: selection,
      notifications, analytics,
      ...(mode === "org" ? { organization: { backend_url: selfHosted ? backend.trim() : "https://api.openbox.ai", core_url: selfHosted ? core.trim() : "https://core.openbox.ai", organization: selfHosted ? "" : organization.trim() } } : {}),
    };
    try {
      setSettingUp(request.providers);
      const result = await platform.finishOnboarding(request);
      if (mounted.current) setState(result);
    } catch (e) {
      // A disconnected channel is not proof that native setup stopped or rolled back.
      if (mounted.current) { setError("We couldn’t tell whether setup finished."); setErrorDetail(messageOf(e)); }
      try {
        const current = await platform.setupStatus();
        if (mounted.current) setState(current);
      } catch {
        if (mounted.current) setState({ phase: "recovery_required", message: "We couldn’t tell whether setup finished. Choose Recover setup before trying again." });
      }
    } finally { submitting.current = false; }
  }

  async function nativeAction(action: () => Promise<SetupState>, then?: (next: SetupState) => void) {
    if (actionBusy) return;
    setActionBusy(true);
    setError(null);
    setErrorDetail(null);
    try {
      const next = await action();
      if (mounted.current) { setState(next); then?.(next); }
    } catch (e) { if (mounted.current) setError(messageOf(e)); }
    finally { if (mounted.current) setActionBusy(false); }
  }

  const move = (next: Step) => () => { setStep(next); setGate(null); setError(null); setErrorDetail(null); setCheckingAgents(false); setVerifiedSetup(null); };
  /** A failure setup reports: an administrator step in plain words, anything else under its title. */
  const failure = (message: string | null) => {
    const detail = message ? adminStepDetailOf(message) : null;
    return detail ? <AdminStepFailure kind={adminFailureKind(detail)} detail={detail} changed />
      : <ErrorNote title="Setup couldn’t finish" message={message} details={message === error ? errorDetail : null} />;
  };
  /** Looks for agents and models again, from the row that needs it (an agent installed or signed in meanwhile). */
  const checkAgain = (label = "Check again") => (
    <Button size="sm" variant="secondary" onClick={checks.reload} disabled={checks.loading || busy || modelCheck.busy}>{checks.loading && <Spinner />}{label}</Button>
  );
  // Uninstall is a way out, not a step: a quiet button under the page's content, never in the footer.
  const uninstall = onUninstall && !busy && !observing && state.phase !== "complete"
    ? <div className="flex justify-center"><Button size="sm" variant="tertiary" onClick={onUninstall}>Remove Catalyst…</Button></div>
    : null;
  const progress = state.progress && state.progress.total > 0 ? state.progress.done / state.progress.total : 0;
  if (state.phase === "idle") furthest.current = 0;
  else furthest.current = Math.max(furthest.current, progress);
  const agentNames = listNames(chosen.map((t) => toolName(t.provider)));
  const checkError = <><ErrorNote title={`Couldn’t check this ${platform.strings.device} is ready`} message={checks.error} /><ErrorNote title="Setup can’t continue" message={blocked ?? null} /></>;
  const plan = toolName(selection?.provider ?? selected[0] ?? "claude-code");

  const cancelRun = () => void nativeAction(platform.cancelSetup, (next) => {
    // A cancelled run that put everything back returns to the agents; hooks it left keep the failure in view.
    if (next.phase === "idle" || (next.phase === "rolled_back" && !next.admin_cleanup?.length)) { cancelled.current = true; setStep("agents"); }
  });
  /** From Choose your agents to Allow background checks: a bundled model answers a short prompt first. */
  async function toApproval() {
    setPicked(selected);
    if (!modelConfirmed) {
      setVerifiedSetup(null);
      if (!await modelCheck.check() || !mounted.current) return;
      setVerifiedSetup(setupSelection);
    }
    setError(null);
    setStep("done");
    setGate("approval");
  }

  // While the model is checked the button itself says so, with Cancel beside it: nothing else in the
  // list starts loading.
  const turnOn = (
    <span className="flex items-center gap-2">
      {modelCheck.busy && <Button variant="secondary" size="lg" onClick={modelCheck.cancel}>Cancel</Button>}
      <Button variant="primary" size="lg" disabled={(!ready && !choiceMissing) || busy || modelCheck.busy || state.phase === "recovery_required"}
        onClick={() => { if (choiceMissing) setTried(true); else void toApproval(); }}>
        {modelCheck.busy && <Spinner />}
        {modelCheck.busy ? "Checking the model…" : "Turn on Catalyst"}
      </Button>
    </span>
  );
  /** Allow background checks' Continue, and a failed setup's Try again: installs, checking a bundled model first when it hasn't answered yet. */
  const install_ = (label: string) => (
    <Button variant="primary" size="lg" disabled={!ready || busy || modelCheck.busy || state.phase === "recovery_required"} onClick={() => {
      setPicked(selected);
      void (modelConfirmed ? install() : checkModel());
    }}>
      {modelCheck.busy && <Spinner />}
      {modelCheck.busy ? "Checking the model…" : label}
    </Button>
  );

  const agentRows = rowsFor(tools);
  function rowsFor(rowTools: typeof tools) {
    return rowTools.map((t) => {
      const choose = (checked: boolean) => {
        setCheckingAgents(false);
        setPicked(checked ? [...new Set([...selected, t.provider])] : selected.filter((p) => p !== t.provider));
      };
      if (pinnedRuntime(t.runtime_source)) return <BundledAccountRow key={t.provider} tool={t} leading className={ROW} onSignedIn={() => {
        if (selected.length === 0) setPicked((current) => current?.length ? current : [t.provider]);
        checks.reload();
      }} selection={{ checked: selected.includes(t.provider), onChange: choose }} />;
      const name = toolName(t.provider);
      const signedIn = t.installed && t.sign_in === "signed_in";
      // One short line, as Catalyst's own copies read: what to do next is in it, not in a badge beside it.
      const status = !t.installed ? <AgentStatus tone="muted">Not installed on this {platform.strings.device}</AgentStatus>
        : signedIn ? <AgentStatus tone="ok">Signed in · Ready</AgentStatus>
        : <AgentStatus tone="warn">{selected.includes(t.provider) ? `Sign in to ${name}, then come back here` : t.sign_in === "signed_out" ? "Signed out" : "Can’t confirm sign-in"}</AgentStatus>;
      return <SettingRow key={t.provider} className={ROW}
        icon={<span className="flex items-center gap-3.5">
          <Checkbox aria-label={`Use with ${name}`} checked={selected.includes(t.provider)} onCheckedChange={(on) => choose(on === true)} />
          <ToolLogo provider={t.provider} />
        </span>}
        title={<AgentTitle name={name} version={t.installed ? t.runtime_version : undefined} />} description={status} />;
    });
  }

  // Running, failed or finished, setup is past Choose your agents; before Turn on Catalyst, the
  // approval screen (or its decline) is the step after it.
  const failed = state.phase === "rolled_back" || state.phase === "recovery_required";
  const running = active(state);
  const adminCancelled = state.phase === "rolled_back" && !error && (state.admin_failure?.kind === "cancelled"
    || (!state.admin_failure?.kind && !!state.error && adminStepDetailOf(state.error) !== null && adminFailureKind(adminStepDetailOf(state.error)!) === "cancelled"));
  const view = state.phase === "complete" ? "on"
    : running ? "turning"
    : state.phase === "recovery_required" ? "recovery"
    : step === "beta" ? "beta"
    : CHOOSE.includes(step) ? "agents"
    : gate === "declined" ? "declined"
    : state.phase === "rolled_back" && gate !== "approval" ? (adminCancelled ? "declined" : "failed")
    : "approval";
  const steps = state.events ?? [];
  const whatSetupDid = failed && steps.some((e) => e.event === "step") && (
    <Disclosure summary="Show what setup did"><StepList events={steps} /></Disclosure>
  );

  switch (view) {
    case "beta": return (
      <SetupPage hero title="Welcome to the private beta" lede={BETA_WELCOME_LEDE}
        actions={<Button variant="primary" size="lg" onClick={() => { markBetaWelcomeSeen(); move("welcome")(); }}>Let’s get set up</Button>}>
        <BetaWelcome feedback={feedback} />
        {uninstall}
      </SetupPage>
    );
    // Choose your agents: which agents, signed in, a model, and one button. Nothing about an
    // organization here unless a reconnect keeps organization mode: teams connect from Settings.
    case "agents": {
      const readyChosen = chosen.filter((t) => t.installed && t.sign_in === "signed_in").map((t) => t.provider);
      const hint = checks.loading ? "Looking for your agents…"
        : choiceMissing ? (invalid ? "Choose at least one agent and a model to turn on Catalyst." : "Choose at least one agent and a model.")
        : pendingNames.length ? `Finish connecting ${listNames(pendingNames)}, or deselect ${pendingNames.length === 1 ? "it" : "them"}.`
        : !orgReady ? "Enter your organization ID."
        : null;
      const unmodelled = chosen.filter((t) => !offered.some((o) => o.provider === t.provider && o.models.length));
      const placeholder = items.length ? "Choose a model" : "Tick an agent to see its models";
      return (
        <SetupPage title="Choose your agents" lede="Compatible agents are preselected. You can change this later." stage={0}
          onBack={onBackFromAgents && !busy && !observing ? onBackFromAgents : undefined}
          // What still stands between the developer and Turn on Catalyst, said quietly beside it.
          secondary={hint && !busy ? <span className="flex min-w-0 flex-wrap items-center gap-x-2 text-sm text-muted-foreground">
            {!checks.loading && <span aria-hidden="true" className={cn("size-1.5 flex-none rounded-full", invalid ? "bg-destructive" : "bg-badge-warning-fg")} />}
            <span data-slot="turn-on-reason" role={invalid ? "alert" : undefined} className={cn(invalid && "text-tint-error-foreground")}>{hint}</span>
            {readyChosen.length > 0 && pendingNames.length > 0 && <Button variant="link" size="sm" className="h-auto px-0 py-0" onClick={() => { setCheckingAgents(false); setPicked(readyChosen); }}>Continue with signed-in agents only</Button>}
          </span> : undefined}
          actions={turnOn}>
          {checkError}
          <Card className={cn("gap-0 overflow-hidden py-0", invalid && "border-destructive ring-3 ring-destructive/20 dark:ring-destructive/40")}>
            {tools.length ? agentRows : null}
            {/* The model check runs on Turn on Catalyst, whose button says so while it runs: a row here
                only when the check failed or could not confirm the model. */}
            {!modelCheck.busy && (modelCheck.failed || modelCheck.unconfirmed) && modelCheck.row}
            <div data-slot="setup-model" className="flex flex-col gap-1 bg-secondary px-4.5 py-3">
              <div className="flex items-center justify-between gap-3">
                <span className="text-sm font-semibold text-foreground">AI check</span>
                <Select value={modelReady ? value : UNCHOSEN} disabled={checks.loading || modelCheck.busy || items.length === 0} onValueChange={setChoice}>
                  <SelectTrigger size="sm" aria-label="Default model" aria-invalid={invalid && !modelReady ? true : undefined} className="min-w-0">
                    <SelectValue />
                  </SelectTrigger>
                  <SelectContent>
                    {!modelReady && <SelectItem value={UNCHOSEN} disabled>{placeholder}</SelectItem>}
                    {items.map((i) => <SelectItem key={i.value} value={i.value} disabled={i.disabled}>{i.label}</SelectItem>)}
                  </SelectContent>
                </Select>
              </div>
              <p className="text-xs text-muted-foreground">
                Uses your {plan} plan. {mode === "org" ? "Your organization sees what your agents try to do and what Catalyst decided." : `Prompts, replies and commands are saved on this ${platform.strings.device}, unencrypted.`}{" "}
                <Explain question="What is sent?" className="text-xs" wide><WhatIsSent provider={plan} organization={mode === "org"} analytics={analytics} /></Explain>
              </p>
              {/* A chosen agent with no model to offer says why here, in the Model section, not as a row of its own. */}
              {unmodelled.map((t) => (
                <div key={`model-${t.provider}`} data-slot="setup-model-gap" className="flex items-center justify-between gap-3 text-xs text-muted-foreground">
                  <span><span className="font-semibold text-foreground">{toolName(t.provider)}:</span> {t.sign_in !== "signed_in"
                    ? pinnedRuntime(t.runtime_source)
                      ? "finish the download and connect your account above."
                      : `sign in to ${toolName(t.provider)}, then choose Check again.`
                    : (checks.doc?.checker_options.find((o) => o.provider === t.provider)?.reason ?? "No models are available.")}</span>
                  {!pinnedRuntime(t.runtime_source) && checkAgain()}
                </div>
              ))}
            </div>
          </Card>
          {mode === "org" && <>
            <Card>
              <SettingRow title="Self-hosted" control={<Checkbox aria-label="Self-hosted" checked={selfHosted} onCheckedChange={(v) => setSelfHosted(v === true)} />} />
              {selfHosted ? <>
                <SettingRow title="Dashboard address" description="Your administrator has these." control={<Input aria-label="Dashboard address" placeholder="https://openbox.example.com" value={backend} onChange={(e) => setBackend(e.target.value)} />} />
                <SettingRow title="Policy server address" control={<Input aria-label="Policy server address" placeholder="https://core.openbox.example.com" value={core} onChange={(e) => setCore(e.target.value)} />} />
              </> : <SettingRow title="Organization ID" control={<Input aria-label="Organization ID" placeholder="acme" value={organization} onChange={(e) => setOrganization(e.target.value)} />} />}
            </Card>
            <Note>You’ll sign in when Catalyst turns on. These details aren’t saved yet.</Note>
          </>}
          {uninstall}
        </SetupPage>
      );
    }
    // Allow background checks: the last thing asked before setup changes anything. Continue starts
    // the install, whose administrator prompt the system shows; Decline changes nothing.
    case "approval": return (
      <SetupPage title="Allow background checks?" lede={platform.strings.adminStep.asksOnce} stage={1}
        onBack={!busy ? () => { setGate("declined"); setError(null); } : undefined} backLabel="Decline"
        actions={install_("Continue")}>
        {checkError}
        {requiresModelCheck && modelConfirmed && <Callout tone="brand" icon="check">Everything’s ready to turn on.</Callout>}
        <p className="text-secondary-foreground">
          Catalyst installs a background service and connects it to {agentNames || "the agents you choose"}. Checks continue when you close the app.
        </p>
        {requiresModelCheck && !modelConfirmed && <Card>{modelCheck.row}</Card>}
        <ErrorNote title="Setup couldn’t start" message={error} />
        <p className="text-sm"><Explain question={`What changes on this ${platform.strings.device}?`}><WhatChanges providers={chosen.map((t) => t.provider)} /></Explain></p>
        {analytics && <Note className="text-xs">{ANALYTICS_NOTICE}</Note>}
        {uninstall}
      </SetupPage>
    );
    // Permission declined: declined here, or the administrator prompt closed during setup.
    case "declined": {
      const realFailure = gate !== "declined" && state.phase === "rolled_back";
      const nothingEnabled = !realFailure || (!state.admin_failure?.may_have_applied && !state.admin_cleanup?.length);
      return (
        <SetupPage stage={1}
          // Declined on Allow background checks: turning on needs the password. The prompt closed during setup: an administrator's approval.
          title={realFailure ? "Permission declined" : "Catalyst is still not activated"}
          lede={realFailure ? "Catalyst is still not activated. Ask an administrator to approve background checks when you’re ready." : `Turning it on needs your ${platform.strings.device} password.`}
          onBack={!busy ? move("agents") : undefined} backLabel="Back to agents"
          secondary={<Button variant="link" className="px-0" aria-expanded={help} onClick={() => setHelp(!help)}>Get help</Button>}
          actions={<Button variant="primary" size="lg" disabled={busy} onClick={() => { setGate("approval"); setError(null); }}>{realFailure ? "Ask for approval again" : "Try again"}</Button>}>
          {nothingEnabled && <Callout tone="warn" icon="lock">No background checks were enabled.</Callout>}
          {realFailure && state.phase === "rolled_back" && state.admin_cleanup?.length ? <SetupRollbackNote adminCleanup={state.admin_cleanup} busy={actionBusy}
            onRemove={() => void nativeAction(platform.removeSetupAdminHooks)} /> : null}
          {realFailure && (state.admin_failure?.kind
            ? <AdminStepFailure kind={state.admin_failure.kind} detail={state.admin_failure.detail} changed={state.admin_failure.may_have_applied} />
            : failure(state.error ?? null))}
          {help && <Callout tone="neutral" icon="help" label="Get help">
            <p>{platform.strings.adminStep.cancelledBody}</p>
            <p>If this account isn’t an administrator, ask one to approve the prompt, or ask IT to deploy Catalyst for you. You can remove everything later in Settings.</p>
          </Callout>}
          {whatSetupDid}
          {uninstall}
        </SetupPage>
      );
    }
    // Preparing local checks, then Turning on Catalyst: one meter for what runs now, and the stages.
    case "turning": {
      const jev = state.jev;
      const connecting = !!state.progress && CONNECTING.has(state.progress.label);
      const admin = state.progress?.label === "Turning on checks" || state.progress?.label === "Installing protection";
      const signingIn = state.phase === "awaiting_browser";
      const rollingBack = state.phase === "rolling_back";
      const left = jev && rate && rate > 0 ? timeLeft((jev.total - jev.received) / rate) : undefined;
      // Cancel setup goes back to Choose your agents once native setup has stopped.
      const cancel = <Button variant="secondary" size="lg" disabled={actionBusy} onClick={cancelRun}>Cancel setup</Button>;
      return (
        <SetupPage stage={2}
          title={rollingBack ? "Restoring your settings" : signingIn ? `Sign in to ${mode === "org" ? "your organization" : agentNames || "your agent"} in your browser` : connecting ? "Turning on Catalyst" : "Preparing local checks"}
          lede={rollingBack ? "Putting your agents’ settings back as they were. Nothing Catalyst changed is kept."
            : signingIn ? "Come back here when you’re done."
            : connecting ? `Catalyst is connecting ${agentNames || "your agents"}.`
            : `Catalyst downloads a small AI model that checks actions on your ${platform.strings.device}. It runs locally.`}
          onBack={state.phase === "awaiting_browser" && state.browser?.url ? cancelRun : undefined} backLabel="Cancel setup" backDisabled={actionBusy}
          actions={state.phase === "awaiting_browser" && state.browser?.url
            ? <Button variant="primary" size="lg" onClick={() => void platform.openUrl(state.browser!.url!).catch((e: unknown) => setError(messageOf(e)))}>Open browser</Button>
            : rollingBack ? null : cancel}>
          {rollingBack ? <SetupProgress label="Putting your agents’ settings back">Nothing Catalyst changed is kept.</SetupProgress>
            : jev && jev.received < jev.total ? <SetupProgress label="Downloading local checks" value={jev.total ? jev.received / jev.total : 0} trailing={left ?? ""}
                action={rate ? <strong className="font-heading font-semibold text-foreground tabular-nums">{Math.max(1, Math.round(rate / 1e6))} MB/s</strong> : undefined}>
                {megabytes(jev.received, "floor")} MB of {megabytes(jev.total, "ceil")} MB
              </SetupProgress>
            : jev ? <SetupProgress label="Checking the download…" trailing="In progress" />
            : <SetupProgress label={signingIn ? "Waiting for you to sign in" : stageLabel(state.progress?.label) || "Getting ready"}
                value={furthest.current} trailing="In progress">
                {admin ? platform.strings.adminStep.waiting : "We’ll check your settings before we finish."}
              </SetupProgress>}
          {!rollingBack && <ol aria-label="Setup stages" className="flex flex-col gap-2 text-sm">
            {STAGES.map((label, index) => {
              const at = connecting ? 1 : 0;
              return <li key={label} aria-current={index === at ? "step" : undefined}
                className={cn("flex items-center gap-2.5", index === at ? "font-semibold text-foreground" : index < at ? "text-secondary-foreground" : "text-muted-foreground")}>
                <span aria-hidden="true" className={cn("size-2 flex-none rounded-full", index < at ? "bg-badge-success-fg" : index === at ? "bg-primary" : "border border-input")} />
                {label}{index < at && <span className="sr-only">(done)</span>}
              </li>;
            })}
          </ol>}
          {state.browser && state.phase === "awaiting_browser" && <BrowserWait prompt={state.browser} />}
          {!rollingBack && <Callout tone="neutral" icon="lock">{connecting ? "Stay here while Catalyst finishes." : "Catalyst will tell you before it asks for your password."}</Callout>}
          <ErrorNote title="Setup couldn’t finish" message={error} details={errorDetail} />
          {state.awaiting_admin && platform.answerAdminAccess && <AdminAccessDialog phase={state.awaiting_admin} providers={settingUp}
            onAnswer={(allow) => void platform.answerAdminAccess!(allow).catch((e: unknown) => setError(messageOf(e)))} />}
        </SetupPage>
      );
    }
    // Setup didn't finish: what it left, why, and a way to try again or go back.
    case "failed": case "recovery": return (
      <SetupPage stage={2} title={view === "recovery" ? "Setup was interrupted" : "Setup couldn’t finish"}
        lede={view === "recovery" ? "Catalyst will restore your last working settings." : "Catalyst is still not activated."}
        onBack={!busy ? move("agents") : undefined} backLabel="Back to agents"
        actions={view === "recovery"
          ? <Button variant="primary" size="lg" disabled={actionBusy} onClick={() => void nativeAction(platform.retrySetupRecovery)}>Recover setup</Button>
          : install_("Try again")}>
        {state.phase === "rolled_back" && <SetupRollbackNote adminCleanup={state.admin_cleanup ?? []} busy={actionBusy}
          onRemove={() => void nativeAction(platform.removeSetupAdminHooks)} />}
        {/* The note above names any hooks setup left; the message would say it twice. */}
        {state.message && !(state.phase === "rolled_back" && state.admin_cleanup?.length) && <Note>{state.message}</Note>}
        {state.admin_failure?.kind && !error
          ? <AdminStepFailure kind={state.admin_failure.kind} detail={state.admin_failure.detail} changed={state.admin_failure.may_have_applied} />
          : failure(error ?? state.error ?? null)}
        {view === "failed" && checkError}
        {view === "failed" && requiresModelCheck && <Card>{modelCheck.row}</Card>}
        {whatSetupDid}
        {uninstall}
      </SetupPage>
    );
    // Catalyst is on: the first chat to try, and what runs now.
    case "on": return (
      <SetupPage stage={SETUP_STEPS.length} title="Catalyst is activated" lede="It warns about risky actions and asks you when a decision is needed."
        actions={<Button variant="secondary" size="lg" onClick={() => finish()}>Go to Overview</Button>}>
        <SetupDone agents={selected} onOpen={() => finish("sessions")} onWorkspace={() => finish("sessions")} />
        <ErrorNote title="Setup couldn’t be saved" message={error} details={errorDetail} />
      </SetupPage>
    );
  }
}

/** The first chat setup suggests: the Workspace's first idea, so the two read the same. */
const FIRST_PROMPT = SUGGESTIONS[0]!;
const asWorkspaceProvider = (provider: string) => (["claude-code", "codex", "muse"].includes(provider) ? provider : "claude-code") as "claude-code" | "codex" | "muse";

/**
 * Allow administrator access?: setup has everything it needs and waits here, so the system's password
 * prompt never appears unannounced. Continue brings the prompt up; Not now ends setup with nothing
 * changed, as declining the prompt would. Why? explains what the access is for.
 */
function AdminAccessDialog({ phase, providers, onAnswer }: { phase: "hooks" | "enrollment"; providers: readonly string[]; onAnswer: (allow: boolean) => void }) {
  const { strings } = useApp().platform;
  const { device, adminStep } = strings;
  const { locked, own } = hookOwners(providers, strings);
  const system = device === "Mac" ? "macOS" : "Windows";
  const [answered, setAnswered] = useState(false);
  const answer = (allow: boolean) => { setAnswered(true); onAnswer(allow); };
  return (
    <Modal label="Allow administrator access" title="Allow administrator access" icon="lock"
      actions={<>
        <Button variant="secondary" disabled={answered} onClick={() => answer(false)}>Not now</Button>
        <Button variant="primary" autoFocus disabled={answered} onClick={() => answer(true)}>Continue</Button>
      </>}>
      <div className="flex flex-col gap-3 text-sm text-secondary-foreground">
        <p>{phase === "enrollment"
          ? `To connect to your organization securely, Catalyst needs an administrator’s approval on this ${device}.`
          : `The local checks are ready. To finish turning on Catalyst, it needs an administrator’s approval on this ${device}.`}{" "}
          {system} asks for your password when you choose Continue.</p>
        {adminStep.laterUpdates && <p>{adminStep.laterUpdates}</p>}
        <p><Explain question="Why does Catalyst need administrator access?" wide>
          <p>{own.length > 0 && locked.length === 0
            ? "Catalyst’s background helper is installed where only an administrator can change it, so an agent can’t edit it while it works."
            : "Catalyst’s checks are installed where only an administrator can change them, so an agent can’t switch them off or edit them while it works."}
            {own.length > 0 && ` The setting in ${listNames(own)} is in your own settings, where other programs can change it.`}</p>
          <WhatChanges providers={providers} />
          <p>{system} asks for the password once. Catalyst never sees or keeps it.</p>
        </Explain></p>
      </div>
    </Modal>
  );
}

/** The model picker's value while no model is chosen. */
const UNCHOSEN = "openbox:unchosen";
/** Every agent row in setup's list: denser than a settings row. */
const ROW = "items-center gap-3.5 px-4.5 py-3";
/** The stages a running setup shows. */
const STAGES = ["Preparing local checks", "Connecting agents"] as const;
/** The native stages that connect agents, after the local checks are ready, under their current and earlier names. */
const CONNECTING = new Set(["Turning on checks", "Making sure your agents are checked", "Installing protection", "Checking your agents are protected", "Saving setup"]);
/** A native stage's name as the page shows it: an older build's names in today's words. */
const stageLabel = (label?: string) => label === "Installing protection" ? "Turning on checks"
  : label === "Checking your agents are protected" ? "Making sure your agents are checked" : label;
const megabytes = (bytes: number, round: "floor" | "ceil") => Math[round](bytes / 1e6).toLocaleString("en-US");
/** "About 15s left", "About 3 min left". */
const timeLeft = (seconds: number) => seconds < 60 ? `About ${Math.max(1, Math.ceil(seconds))}s left` : `About ${Math.ceil(seconds / 60)} min left`;


/** Catalyst is on: the first chat to try, and what runs now. Nothing starts or moves on from here by
 *  itself: no Security Check, no tour. */
function SetupDone({ agents, onOpen, onWorkspace }: { agents: string[]; onOpen: () => void; onWorkspace: () => void }) {
  const names = listNames(agents.map(toolName));
  const first = toolName(agents[0] ?? "claude-code");
  return <>
    <section aria-labelledby="setup-next-step" className="flex flex-col gap-4 rounded-2xl border bg-card p-6 shadow-sm">
      <div className="flex flex-col gap-1">
        <span className="text-xs font-semibold text-primary">Next step</span>
        <h2 id="setup-next-step" className="text-xl font-semibold text-foreground">See your first action</h2>
        <p className="text-secondary-foreground">Open {first} in the Workspace, choose your project and send this prompt. Nothing runs until you send it.</p>
      </div>
      <div className="flex items-start gap-3 rounded-xl bg-secondary px-4 py-3.5">
        <span className="mt-0.5 text-muted-foreground"><Icon name="chat" size={18} /></span>
        <div className="min-w-0 flex-1">
          <div className="text-xs text-muted-foreground">{first}</div>
          <div className="font-medium text-foreground">{FIRST_PROMPT}</div>
        </div>
      </div>
      {/* Whether the first action has arrived, directly under the way to send it. */}
      <div className="flex flex-col items-start">
        <OpenAgent provider={agents[0] ?? "claude-code"} onOpen={onOpen} />
        <FirstAction agents={agents} onWorkspace={onWorkspace} />
      </div>
    </section>
    <section aria-labelledby="setup-running" className="flex flex-col">
      <h2 id="setup-running" className="mb-1 text-xs font-semibold text-muted-foreground">What’s running</h2>
      <ul className="flex flex-col">
        <li className="flex items-start gap-3 border-t py-3">
          <span className="mt-0.5 flex-none text-badge-success-fg"><Icon name="check" size={18} /></span>
          <div className="min-w-0 flex-1">
            <div className="text-sm font-semibold text-foreground">Checks are on for {names}.</div>
            <div className="text-xs text-muted-foreground">Agents can’t change protected files. If an agent tries to send private data out, Catalyst asks you first.</div>
          </div>
        </li>
      </ul>
    </section>
  </>;
}

/** Open {agent}: the Workspace, with that agent chosen and the first prompt written. Agents run in
 *  the Workspace, not in a Terminal window; the developer picks the project there and sends. */
function OpenAgent({ provider, onOpen }: { provider: string; onOpen: () => void }) {
  const support = useAgentSupport();
  const { platform } = useApp();
  const open = (agent: string) => { requestStart({ provider: asWorkspaceProvider(agent), text: FIRST_PROMPT }); onOpen(); };
  // A build that can't run live Workspace chats opens the agent itself, and this screen waits for its first action.
  if (support.liveUnavailable && platform.bundledSessions) return <OpenInTerminal provider={provider} />;
  // Checked before you go: an agent the Workspace can't run says so here, with what to use instead.
  const blocked = support.blocked(provider);
  if (blocked) return <AgentNotSupported support={blocked} others={support.others(provider)} checking={support.checking} onUse={open} onCheck={support.check} />;
  return <div><Button variant="primary" size="lg" disabled={support.checking} onClick={() => open(provider)}>{support.checking && <Spinner />}Open {toolName(provider)}</Button></div>;
}

/** How long setup waits for a first action before it says what to do next. */
export const FIRST_ACTION_WAIT_MS = 60_000;
/** How often setup looks for that first action. */
export const FIRST_ACTION_POLL_MS = 3_000;

/** "We can see Claude Code" once a chosen agent acts after setup finished; history from before says
 *  nothing about the checks just turned on. After a minute without an action, what to do, with the Workspace a button away. Reads the session list every few seconds until then. */
function FirstAction({ agents, onWorkspace }: { agents: string[]; onWorkspace: () => void }) {
  const { documents } = useApp();
  const [since] = useState(setupFinishedAt);
  const [seen, setSeen] = useState<string | null>(null);
  const [late, setLate] = useState(false);
  const key = agents.join(",");
  useEffect(() => {
    if (seen) return;
    let stopped = false;
    const look = () => {
      documents.load(["session", "list", "--all"], isSessionList).then(
        (list) => { const tool = list?.sessions.find((s) => agents.includes(s.tool) && Date.parse(s.updated_at) > since)?.tool; if (tool && !stopped) setSeen(tool); },
        () => undefined, // A failed read is tried again on the next tick.
      );
    };
    look();
    const timer = window.setInterval(look, FIRST_ACTION_POLL_MS);
    return () => { stopped = true; window.clearInterval(timer); };
    // eslint-disable-next-line react-hooks/exhaustive-deps -- `key` stands for the agents
  }, [seen, key, since, documents]);
  useEffect(() => {
    const timer = window.setTimeout(() => setLate(true), FIRST_ACTION_WAIT_MS);
    return () => window.clearTimeout(timer);
  }, []);
  const name = toolName(seen ?? agents[0] ?? "claude-code");
  if (seen) return <Note role="status" className="mt-2"><span className="font-semibold text-foreground">We can see {name}.</span> Its first action reached Catalyst and was checked.</Note>;
  if (late) return <>
    <Note role="status" className="mt-2">Nothing yet. Send a message in {name}, or open the Workspace.</Note>
    <Button variant="primary" className="mt-2" onClick={onWorkspace}>Open Workspace</Button>
  </>;
  return <Note role="status" className="mt-2">Waiting for {name}’s first action…</Note>;
}
