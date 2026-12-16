import { useEffect, useRef, useState } from "react";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { useApp, useScanController } from "../app-context";
import { Icon } from "../ui/icons";
import { messageOf } from "../cli/bridge";
import { pinnedRuntime } from "../cli/types";
import { markBetaWelcomeSeen, showBetaWelcome } from "../beta";
import { markOnboardingComplete, type OnboardingMode, type OnboardingStep } from "../onboarding-progress";
import type { SetupRequest, SetupState } from "../platform/types";
import { Button, PopUp } from "../ui/controls";
import { Note, SettingRow } from "../ui/layout";
import { useMenuCommand } from "../ui/menu";
import { Badge, Card, ErrorNote, Spinner, StepList, Toggle, ToolLogo, toolName } from "../ui/parts";
import type { Section } from "../ui/sections";
import { useRecheckOnFocus } from "./AgentSignIn";
import { analyticsDescription } from "./Analytics";
import { BundledAccountRow, modelChoice, useBundledModelCheck } from "./BundledAgent";
import { choiceOf, modelItems, modelName, splitChoice } from "./DefaultModel";
import type { LiveMonitorSummary } from "./Scan";
import { BrowserWait } from "./SignIn";
import { useSetupPrerequisites } from "./setup-prerequisites";
import { AdminStepBody, AdminStepFailure, adminFailureKind, adminStepDetailOf, offerable } from "./AdminStep";
import { FirstScanBody, MultiplayerBody, ReadyBody, VaultBody, secretFindings } from "./SetupAfter";
import { SetupRollbackNote } from "./SetupRollback";
import Welcome, { BetaWelcome, ModeChoice, SetupPage, SetupProgress, type Start } from "./Welcome";
import { Disclosure } from "../ui/disclosure";

export type Step = OnboardingStep;
/** Each step's place on the setup rail (SETUP_RAIL); Welcome and the beta welcome come before it. */
const RAIL: Partial<Record<Step, number>> = { admin: 0, account: 1, agents: 2, settings: 3, done: 3, scan: 4, vault: 5, multiplayer: 6, ready: 7 };
/** The steps after protection is on, which a first run walks through before setup is finished. */
const AFTER: Step[] = ["scan", "vault", "multiplayer", "ready"];
const active = (state: SetupState) => ["running", "awaiting_browser", "rolling_back"].includes(state.phase);
const idle: SetupState = { phase: "idle", message: "" };
const setupProgressDetail = (state: SetupState, adminWaiting: string) => {
  if (state.phase === "complete") return "OpenBox now checks what your agents do before it runs.";
  if (state.jev) {
    if (state.jev.received === state.jev.total) return "Verifying Jev model…";
    return `Downloading Jev model · ${Math.floor(state.jev.received / 1e6)} of ${Math.ceil(state.jev.total / 1e6)} MB`;
  }
  if (state.progress?.label === "Installing protection") return adminWaiting;
  return "You can leave this window open while setup runs.";
};
const https = (value: string) => {
  try { return new URL(value).protocol === "https:"; } catch { return false; }
};

/** Choices remain in memory; native owns installation and recovery after Protect My Agents. */
export default function Onboarding({ discovery, onFinish, onUninstall, onOpenSettings, initialStep = "welcome", initialMode = "standalone", initialOrganization = "", initialAnalytics = false, onBackFromAgents }: {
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
  const [mode, setMode] = useState<Start>(initialMode);
  const [picked, setPicked] = useState<string[] | null>(null);
  const [choice, setChoice] = useState<string | null>(null);
  // On unless turned off: being told when an agent waits on you is most of what OpenBox is for.
  const [notifications, setNotifications] = useState(true);
  const [analytics, setAnalytics] = useState(initialAnalytics);
  const [organization, setOrganization] = useState(initialOrganization);
  const [selfHosted, setSelfHosted] = useState(false);
  const [backend, setBackend] = useState("");
  const [core, setCore] = useState("");
  const [state, setState] = useState<SetupState>(idle);
  const [error, setError] = useState<string | null>(null);
  const [observing, setObserving] = useState(true);
  const [actionBusy, setActionBusy] = useState(false);
  const [checkingAgents, setCheckingAgents] = useState(false);
  const [agentInstruction, setAgentInstruction] = useState(false);
  const [verifiedSetup, setVerifiedSetup] = useState<string | null>(null);
  const [selectionConfirmed, setSelectionConfirmed] = useState(false);
  // What the Vault and Multiplayer steps did, for the closing page.
  const [vaultAdded, setVaultAdded] = useState<string[]>([]);
  const [multiplayer, setMultiplayer] = useState(true);
  // The furthest the progress bar has got: a stage found on the way (an administrator step) raises
  // the total, and the bar must not move backwards when it does.
  const furthest = useRef(0);
  const scan = useScanController();
  // A first run walks through the scan, the Vault and Multiplayer; a setup reopened at the agents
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
        setError(`Couldn't check setup recovery: ${messageOf(e)}`);
        setState({ phase: "recovery_required", message: "Check recovery before starting setup." });
      }
    }).finally(() => { if (live) setObserving(false); });
    return () => { live = false; mounted.current = false; off?.(); };
  }, [platform]);

  useEffect(() => {
    if (state.phase === "complete" && firstRun) setStep((current) => AFTER.includes(current) ? current : "scan");
    else if (state.phase !== "idle") setStep("done");
  }, [state.phase, firstRun]);

  function finish(section?: Section) {
    if (finished.current) return;
    try {
      const completedMode = state.mode ?? mode;
      markOnboardingComplete(completedMode);
      finished.current = true;
      onFinish(section ?? (bundled ? "protection" : undefined), completedMode);
    } catch (e) {
      setError(`Installation finished, but setup could not be saved: ${messageOf(e)}`);
    }
  }
  useEffect(() => { if (state.phase === "complete" && !firstRun) finish(); }, [state.phase]);

  const tools = checks.doc?.tools ?? [];
  const selected = picked ?? tools.filter((t) => t.selected).map((t) => t.provider);
  const chosen = tools.filter((t) => selected.includes(t.provider));
  const agentsReady = chosen.length > 0 && chosen.length === selected.length && chosen.every((t) => t.installed && t.sign_in === "signed_in");
  const missingAgents = selected.filter((provider) => !tools.some((tool) => tool.provider === provider && tool.installed)).map(toolName);
  const signedOutAgents = chosen.filter((tool) => tool.installed && tool.sign_in !== "signed_in").map((tool) => toolName(tool.provider));
  const agentBlockers = [
    missingAgents.length ? `Download ${missingAgents.join(", ")}.` : "",
    signedOutAgents.length ? `Sign in to ${signedOutAgents.join(", ")}.` : "",
    "Then choose Continue to check again.",
  ].filter(Boolean).join(" ");
  const offered = (checks.doc?.checker_options ?? []).filter((o) => selected.includes(o.provider) && o.available);
  const items = modelItems(offered, { first: selected[0] });
  const bundled = tools.some((t) => pinnedRuntime(t.runtime_source));
  const canLeaveAgents = agentsReady || (!!platform.agentDownloads && chosen.some((t) => pinnedRuntime(t.runtime_source) && !t.installed));
  const saved = checks.doc?.default_model;
  const savedChoice = saved ? choiceOf(saved.provider, saved.model) : "";
  const value = choice ?? (items.some((i) => i.value === savedChoice) ? savedChoice : "");
  const modelReady = items.some((i) => i.value === value && !i.disabled);
  const orgReady = mode !== "org" || (selfHosted ? https(backend.trim()) && https(core.trim()) : organization.trim() !== "");
  const blocked = checks.doc?.setup_blocked_reason;
  const selection = modelReady ? modelChoice(value, offered) : null;
  const requiresModelCheck = chosen.some((t) => t.provider === selection?.provider && pinnedRuntime(t.runtime_source));
  const modelCheck = useBundledModelCheck(requiresModelCheck ? selection : null, checks.revision, step === "settings" || step === "done", () => void checkModel());
  useRecheckOnFocus(!busy && !checkingAgents && !modelCheck.busy && (step === "admin" || step === "agents" || step === "settings"), checks.reload);
  const setupSelection = JSON.stringify({ selected, selection, revision: checks.revision });
  const modelConfirmed = !requiresModelCheck || (modelCheck.verified && verifiedSetup === setupSelection);
  const ready = !blocked && agentsReady && modelReady && orgReady && !checks.loading && !checks.error && !observing;

  useEffect(() => {
    if (!checkingAgents || checks.loading) return;
    setCheckingAgents(false);
    if (step !== "agents" || checks.error || blocked) return;
    if (canLeaveAgents) {
      setStep("settings");
    } else {
      setAgentInstruction(true);
    }
  }, [checkingAgents, checks.loading, checks.error, blocked, step, canLeaveAgents, mode]);

  function continueFromAgents() {
    setError(null);
    if (canLeaveAgents && !checks.error) {
      setStep("settings");
      return;
    }
    setAgentInstruction(false);
    setCheckingAgents(true);
    checks.reload();
  }

  async function checkModel() {
    setVerifiedSetup(null);
    if (await modelCheck.check() && mounted.current) setVerifiedSetup(setupSelection);
  }

  async function install() {
    if (submitting.current || active(state) || !ready || !modelConfirmed || state.phase === "recovery_required") return;
    if (!selection) return;
    submitting.current = true;
    setError(null);
    setState({ phase: "running", message: "Checking prerequisites…", mode });
    const request: SetupRequest = {
      providers: selected, mode,
      default_model: selection,
      notifications, analytics,
      ...(mode === "org" ? { organization: { backend_url: selfHosted ? backend.trim() : "https://api.openbox.ai", core_url: selfHosted ? core.trim() : "https://core.openbox.ai", organization: selfHosted ? "" : organization.trim() } } : {}),
    };
    try {
      const result = await platform.finishOnboarding(request);
      if (mounted.current) setState(result);
    } catch (e) {
      // A disconnected channel is not proof that native setup stopped or rolled back.
      if (mounted.current) setError(`Couldn't receive the setup result: ${messageOf(e)}`);
      try {
        const current = await platform.setupStatus();
        if (mounted.current) setState(current);
      } catch {
        if (mounted.current) setState({ phase: "recovery_required", message: "Setup's state could not be confirmed. Check recovery before trying again." });
      }
    } finally { submitting.current = false; }
  }

  async function nativeAction(action: () => Promise<SetupState>) {
    if (actionBusy) return;
    setActionBusy(true);
    setError(null);
    try {
      const next = await action();
      if (mounted.current) setState(next);
    } catch (e) { if (mounted.current) setError(messageOf(e)); }
    finally { if (mounted.current) setActionBusy(false); }
  }

  const move = (next: Step) => () => { setStep(next); setError(null); setCheckingAgents(false); setAgentInstruction(false); setVerifiedSetup(null); };
  const rail = (failed = false) => RAIL[step] === undefined ? undefined : { at: RAIL[step]!, failed };
  /** A failure setup reports: an administrator step in plain words, anything else under its title. */
  const failure = (message: string | null) => {
    const detail = message ? adminStepDetailOf(message) : null;
    return detail ? <AdminStepFailure kind={adminFailureKind(detail)} detail={detail} changed />
      : <ErrorNote title="Setup couldn’t finish" message={message} />;
  };
  /** Looks for agents and models again, from the row that needs it (an agent installed or signed in meanwhile). */
  const checkAgain = (label = "Check Again") => (
    <Button size="sm" variant="secondary" onClick={checks.reload} disabled={checks.loading || busy || modelCheck.busy}>{checks.loading && <Spinner />}{label}</Button>
  );
  // Uninstall is a way out, not a step: a quiet button under the page's content, never in the footer.
  const uninstall = onUninstall && !busy && !observing && state.phase !== "complete"
    ? <div className="flex justify-center"><Button size="sm" variant="tertiary" onClick={onUninstall}>Uninstall OpenBox…</Button></div>
    : null;
  const progress = state.progress && state.progress.total > 0 ? state.progress.done / state.progress.total : 0;
  if (state.phase === "idle") furthest.current = 0;
  else furthest.current = Math.max(furthest.current, progress);
  const checkError = <><ErrorNote title="Couldn't check prerequisites" message={checks.error} /><ErrorNote title="Setup cannot continue" message={blocked ?? null} /></>;
  const modelPicker = (
    <Card>
      <SettingRow className="items-center" title="Model" description="Extracts goals and rules from prompts, classifies new rules, and handles FinOps and Work Receipts." control={
        <PopUp label="Default model" value={modelReady ? value : "openbox:unchosen"}
          items={[...(!modelReady ? [{ value: "openbox:unchosen", label: items.length ? "Choose a Model" : "No Models Found", disabled: true }] : []), ...items]}
          disabled={checks.loading || modelCheck.busy || items.length === 0} onChange={setChoice} />
      } />
      {chosen.filter((t) => !offered.some((o) => o.provider === t.provider && o.models.length)).map((t) => (
        <SettingRow key={t.provider} className="items-center" title={toolName(t.provider)} description={t.sign_in !== "signed_in"
          ? pinnedRuntime(t.runtime_source)
            ? "Return to Agents to finish the download and connect your account."
            : `Sign in using ${toolName(t.provider)} itself, then choose Check Again.`
          : (checks.doc?.checker_options.find((o) => o.provider === t.provider)?.reason ?? "No models are available.")}
          control={pinnedRuntime(t.runtime_source) ? undefined : checkAgain()} />
      ))}
      {modelCheck.row}
    </Card>
  );

  const protect = (
    <Button variant="primary" disabled={!ready || busy || modelCheck.busy || state.phase === "recovery_required"} onClick={() => void (modelConfirmed ? install() : checkModel())}>
      {modelCheck.busy && <Spinner />}
      {modelCheck.busy ? "Verifying Model…" : requiresModelCheck && modelConfirmed ? "Confirm" : "Protect My Agents"}
    </Button>
  );

  const agentRows = (rowTools: typeof tools, choosing: boolean) => rowTools.map((t) => {
    const choose = (checked: boolean) => {
      setCheckingAgents(false);
      setAgentInstruction(false);
      setPicked(checked ? [...new Set([...selected, t.provider])] : selected.filter((p) => p !== t.provider));
    };
    if (pinnedRuntime(t.runtime_source)) return <BundledAccountRow key={t.provider} tool={t} onSignedIn={() => {
      if (selected.length === 0) setPicked((current) => current?.length ? current : [t.provider]);
      checks.reload();
    }} selection={choosing ? { checked: selected.includes(t.provider), onChange: choose } : undefined} />;
    return <SettingRow key={t.provider} className="items-center" icon={<ToolLogo provider={t.provider} />} title={toolName(t.provider)}
      description={!t.installed ? `Not installed on this ${platform.strings.device}. Install ${toolName(t.provider)}, then choose Check Again.` : selected.includes(t.provider) && t.sign_in !== "signed_in" ? `Sign in using ${toolName(t.provider)} itself, then choose Continue.` : undefined}
      control={!t.installed ? checkAgain() : <>
        <Badge tone={t.sign_in === "signed_in" ? "ok" : "warn"}>{t.sign_in === "signed_in" ? "Signed in" : t.sign_in === "signed_out" ? "Needs sign-in" : "Not verified"}</Badge>
        {choosing && <Checkbox aria-label={`Protect ${toolName(t.provider)}`} checked={selected.includes(t.provider)}
          onCheckedChange={(on) => choose(on === true)} />}
      </>} />;
  });
  const orgFields = <>
          <Card>
            <SettingRow title="Self-hosted" control={<Checkbox aria-label="Self-hosted" checked={selfHosted} onCheckedChange={(v) => setSelfHosted(v === true)} />} />
            {selfHosted ? <>
              <SettingRow title="Control plane URL" control={<Input aria-label="Control plane URL" placeholder="https://openbox.example.com" value={backend} onChange={(e) => setBackend(e.target.value)} />} />
              <SettingRow title="Data plane URL" control={<Input aria-label="Data plane URL" placeholder="https://core.openbox.example.com" value={core} onChange={(e) => setCore(e.target.value)} />} />
            </> : <SettingRow title="Organization" control={<Input aria-label="Organization" placeholder="acme" value={organization} onChange={(e) => setOrganization(e.target.value)} />} />}
          </Card>
          <Note>You’ll sign in when OpenBox turns on protection. These details aren’t saved yet.</Note>
  </>;
  const findingsCount = scan.status === "complete" && scan.report ? scan.report.findings.length : null;
  const secretsCount = secretFindings(scan.report).length;

  switch (step) {
    case "beta": return (
      <SetupPage title="Welcome to the OpenBox private beta"
        actions={<Button variant="primary" onClick={() => { markBetaWelcomeSeen(); move("welcome")(); }}>Let’s Get Set Up</Button>}>
        <BetaWelcome feedback={feedback} />
        {uninstall}
      </SetupPage>
    );
    case "welcome": return (
      <SetupPage title="Set up OpenBox Catalyst" actions={<Button variant="primary" className="openbox-pulse" onClick={move("admin")}>Get Started</Button>}>
        <Note className="text-center">Catalyst checks what your coding agents do before it runs. You’ll choose and connect your agents before installing protection.</Note>
        <Welcome /><ErrorNote title="Couldn't check prerequisites" message={checks.error} />
        {uninstall}
      </SetupPage>
    );
    case "admin": return (
      <SetupPage title="Choose the agents to protect" rail={rail()}
        lede="During installation, OpenBox puts its engine in a system folder your agents can’t edit."
        onBack={move("welcome")}
        actions={<Button variant="primary" disabled={busy || selected.length === 0 || checks.loading || !!blocked || observing}
          onClick={() => { setPicked(selected); setSelectionConfirmed(true); move("account")(); }}>Continue</Button>}>
        {checkError}
        <AdminStepBody tools={tools} selected={selected} busy={busy} onRecheck={checks.reload} checking={checks.loading} onSelect={(provider, on) => {
          setPicked(on ? [...new Set([...selected, provider])] : selected.filter((p) => p !== provider));
        }} />
        <Note className="flex items-center gap-2"><Icon name="lock" size={16} />{platform.strings.adminStep.asksOnce}</Note>
        {uninstall}
      </SetupPage>
    );
    case "account": return (
      <SetupPage title="Who is OpenBox for?" rail={rail()} onBack={move("admin")}
        actions={<Button variant="primary" disabled={!orgReady} onClick={move("agents")}>Continue</Button>}>
        <ModeChoice mode={mode} onMode={setMode} />
        {mode === "org" && orgFields}
      </SetupPage>
    );
    case "agents": {
      // After the selection step the agents are chosen; this step only connects them.
      const choosing = !selectionConfirmed;
      const shown = choosing ? tools : tools.filter((t) => selected.includes(t.provider));
      return (
        <SetupPage title={choosing ? "Which agents should OpenBox protect?" : "Connect your agents"} rail={rail()}
          onBack={onBackFromAgents ? (busy || observing ? undefined : onBackFromAgents) : move("account")}
          actions={<Button variant="primary" disabled={chosen.length === 0 || checks.loading || !!blocked || (choosing && !orgReady)}
            onClick={continueFromAgents}>
            {checkingAgents && <Spinner />}
            {checkingAgents ? "Checking Agents…" : "Continue"}
          </Button>}>
          {choosing && <ModeChoice mode={mode} onMode={setMode} />}
          {choosing && mode === "org" && orgFields}
          {checkError}
          {agentInstruction && !agentsReady && <ErrorNote title="Finish connecting your agents" message={agentBlockers} />}
          <Card>{agentRows(shown, choosing)}</Card>
          <Note>{bundled ? "Download and connect each agent before turning on protection." : "An agent needs to be signed in so OpenBox can tell its sessions apart. Sign-in takes place in the agent’s own app or terminal."}</Note>
          {blocked && uninstall}
        </SetupPage>
      );
    }
    case "settings": return (
      <SetupPage title="Turn on protection" rail={rail()} onBack={move("agents")} actions={protect}>
        {checkError}{modelPicker}
        <Card>
          <SettingRow className="items-center" title={mode === "org" ? "Notify me when an agent needs me" : "Notify me about connection health"} description={`${mode === "org" ? "OpenBox tells you when an agent is waiting for your decision." : "Catalyst policy warnings are sent to your coding harness."} ${platform.strings.notificationsSystem}`}
            control={<Toggle label="Notifications" on={notifications} onChange={setNotifications} />} />
          <SettingRow className="items-center" title="Share app analytics" description={analyticsDescription}
            control={<Toggle label="App analytics" on={analytics} onChange={setAnalytics} />} />
        </Card>
        <Note>{requiresModelCheck && !modelConfirmed ? "Protect My Agents verifies the provider model first. Confirm then applies your choices." : selectionConfirmed ? platform.strings.adminStep.asksOnce : "OpenBox verifies and saves these when it sets up. Notification permission is asked for then."}</Note>
      </SetupPage>
    );
    case "done": {
      const running = active(state);
      const failed = state.phase === "rolled_back" || state.phase === "recovery_required";
      const steps = state.events ?? [];
      return (
      // The left button is the way out of what runs now: Cancel Setup while it runs, Back before it.
      <SetupPage rail={rail(failed)}
        title={state.phase === "complete" ? "Your agents are protected" : running ? (state.phase === "rolling_back" ? "Restoring your settings" : "Protecting your agents") : state.phase === "recovery_required" ? "Setup needs recovery" : "Ready to protect your agents"}
        lede={state.phase === "idle" ? (requiresModelCheck
          ? "Protect My Agents verifies the provider model first. Confirm then applies your choices."
          : bundled
            ? "Protect My Agents installs OpenBox and applies your choices. Then run a fresh session from Protection to verify the hooks."
            : "Protect My Agents installs OpenBox and applies the choices below. Your agents haven’t been changed by this setup.")
          : running && state.phase !== "rolling_back" ? "We’re installing OpenBox and adding its checks to each agent you chose." : undefined}
        // While setup runs, Back and Continue stay where they are, unavailable; Cancel Setup is in the progress card.
        onBack={running
          ? () => undefined
          : !busy && state.phase !== "complete" && state.phase !== "recovery_required" ? move("settings") : undefined}
        backDisabled={running}
        actions={state.phase === "awaiting_browser" && state.browser?.url
          ? <Button variant="primary" onClick={() => void platform.openUrl(state.browser!.url!).catch((e: unknown) => setError(messageOf(e)))}>Open Browser</Button>
          : state.phase === "recovery_required"
            ? <Button variant="primary" disabled={actionBusy} onClick={() => void nativeAction(platform.retrySetupRecovery)}>Retry Recovery</Button>
            : state.phase === "complete"
              ? <Button variant="primary" onClick={firstRun ? move("scan") : () => finish()}>Continue</Button>
              : running ? <Button variant="primary" disabled>Continue</Button> : protect}>
        {/* One bar for the whole run: what runs now and how far it has got. A rollback can't be
            counted in stages, so its bar moves without a percentage. */}
        {(running || state.phase === "complete") && (state.phase === "rolling_back"
          ? <SetupProgress label="Putting your agents’ settings back as they were">Nothing OpenBox changed is kept.</SetupProgress>
          : <SetupProgress label={state.phase === "complete" ? "Done" : state.phase === "awaiting_browser" ? "Waiting for you to sign in" : state.progress?.label || "Getting ready"}
              value={state.phase === "complete" ? 1 : furthest.current}
              action={running && <Button variant="tertiary" size="sm" disabled={actionBusy} onClick={() => void nativeAction(platform.cancelSetup)}>Cancel Setup</Button>}>
              {setupProgressDetail(state, platform.strings.adminStep.waiting)}
            </SetupProgress>)}
        {state.browser && state.phase === "awaiting_browser" && <BrowserWait prompt={state.browser} />}
        {state.phase === "rolled_back" && <SetupRollbackNote adminCleanup={state.admin_cleanup ?? []} busy={actionBusy}
          onRemove={() => void nativeAction(platform.removeSetupAdminHooks)} />}
        {/* The note above names any hooks setup left; the message would say it twice. */}
        {failed && state.message && !(state.phase === "rolled_back" && state.admin_cleanup?.length) && <Note>{state.message}</Note>}
        {failed && state.admin_failure?.kind && !error
          ? <AdminStepFailure kind={state.admin_failure.kind} detail={state.admin_failure.detail} changed={state.admin_failure.may_have_applied} />
          : failure(error ?? state.error ?? null)}
        {!running && state.phase !== "complete" && checkError}
        {/* What ran, step by step, only when something went wrong and someone wants to know where. */}
        {failed && steps.some((e) => e.event === "step") && (
          <Disclosure summary="Show what setup did"><StepList events={steps} /></Disclosure>
        )}
        {!running && state.phase !== "complete" && state.phase !== "recovery_required" && <Card>
          <SettingRow title="Agents" description={chosen.map((t) => toolName(t.provider)).join(", ") || "Choose at least one agent."} />
          <SettingRow title="Default model" description={modelReady ? modelName(splitChoice(value)![1]) : "Choose an available model."} />
          {modelCheck.row}
          <SettingRow title="For" description={mode === "org" ? "My organization" : "Just me"} />
          <SettingRow title="Notifications" description={notifications ? "On" : "Off"} />
          <SettingRow title="App analytics" description={analytics ? "Share" : "Don’t share"} />
        </Card>}
        {failed && uninstall}
      </SetupPage>
      );
    }
    // Every step from here has Back and Continue only. Vault and Multiplayer are optional: what they
    // offer is done on the page, and Continue moves on whether or not it was.
    case "scan": return (
      <SetupPage title={scan.status === "complete" ? (findingsCount ? `Scan finished: ${findingsCount} ${findingsCount === 1 ? "thing" : "things"} to look at` : "Scan finished") : "Running your first scan"} rail={rail()}
        actions={<Button variant="primary" onClick={move("vault")}>Continue</Button>}>
        <FirstScanBody />
      </SetupPage>
    );
    case "vault": return (
      <SetupPage title="Keep keys out of your agents’ reach" rail={rail()} onBack={move("scan")}
        lede={platform.strings.vault.unavailable ?? (secretsCount
          ? `The first scan found ${secretsCount} ${secretsCount === 1 ? "key" : "keys"} in plain files. Add ${secretsCount === 1 ? "it" : "them"} to the Vault, or add new ones. Agents can still use them, but only with your OK.`
          : "Put API keys in the Vault instead of in files. Agents can still use them, but only with your OK.")}
        actions={<Button variant="primary" onClick={move("multiplayer")}>Continue</Button>}>
        <VaultBody mode={mode} added={vaultAdded} onAdded={(name) => setVaultAdded((list) => [...new Set([...list, name])])} />
      </SetupPage>
    );
    case "multiplayer": return (
      <SetupPage title="Run agents side by side" rail={rail()} onBack={move("vault")}
        lede="Useful when you have more than one agent session open in the same project."
        actions={<Button variant="primary" onClick={move("ready")}>Continue</Button>}>
        <MultiplayerBody mode={mode} on={multiplayer} onChange={setMultiplayer} />
      </SetupPage>
    );
    case "ready": return (
      <SetupPage title="You’re protected" rail={rail()} onBack={move("multiplayer")}
        lede="OpenBox now checks what your agents do before it runs. You’ll hear from it when something needs you."
        actions={<Button variant="primary" onClick={() => finish()}>Open OpenBox</Button>}>
        <ReadyBody agents={selected} missing={tools.filter((t) => !offerable(t)).map((t) => t.provider)} findings={findingsCount}
          vault={vaultAdded} multiplayer={multiplayer} onReview={() => finish("protection")} />
        <ErrorNote message={error} />
      </SetupPage>
    );
  }
}
