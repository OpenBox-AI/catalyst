import Settings from "./Settings";
import { useEffect, useRef, useState } from "react";
import { STATUS_SUMMARY_ARGS, useApp, useCli, useDevice } from "../app-context";
import { coverageOf } from "../cli/coverage-types";
import { hooksStateOf, isStatus, pinnedRuntime, type StatusDoc, type StatusTool } from "../cli/types";
import BrowserSignIn from "../ui/BrowserSignIn";
import { ManagedEngineCard } from "../ui/ManagedEngine";
import { Button, PopUp } from "../ui/controls";
import { Note, Page, SettingRow, Stack } from "../ui/layout";
import { AdminCard, Badge, Card, ErrorNote, Modal, Spinner, StepList, ToolLogo, adminManualOf, adminPlanOf, adminPurposeOf, planFromResult, toolName, useAdminFlow, when, type Tone } from "../ui/parts";
import { MOVE_HOOKS_LABEL, hooksFact, hooksMoveArgs, hooksNote, toolState } from "../ui/sections";
import { Toolbar, Window, useShell } from "../ui/window";
import { BundledAccountRow, modelChoice, useBundledModelCheck } from "./BundledAgent";
import { useRecheckOnFocus } from "./AgentSignIn";
import { choiceOf, modelItems } from "./DefaultModel";
import { pausedOrUnfinished } from "./ProtectionLifecycle";
import { ProviderSession } from "./ProviderSession";
import { useSetupPrerequisites } from "./setup-prerequisites";
import Health from "./Health";
import RuleReview from "./RuleReview";
import { requestStart } from "./workspace/start-request";
import { SecurityCheck } from "./Scan";

export type ProtectionTab = "agents" | "checks" | "scan" | "diagnostics" | "review";

export interface ProtectionIndicator {
  tone: "warn" | "error";
  label: string;
  /** The reason alone, for a place whose own title already says it needs attention. */
  reason: string;
}

export function protectionIndicatorOf(status: StatusDoc | null): ProtectionIndicator | null {
  if (status?.protection_lifecycle === "paused") return { tone: "warn", label: "Catalyst is paused. Resume it in Settings.", reason: "Catalyst is paused. Resume it in Settings." };
  // The document can't tell a Resume that is running from one that stopped; the callout on the page can.
  if (status?.protection_lifecycle === "resuming") return { tone: "warn", label: "Catalyst hasn’t resumed yet. Check it in Settings.", reason: "Catalyst hasn’t resumed yet. Some agents may still run without checks." };
  if (status?.protection_lifecycle === "recovery_required") return { tone: "warn", label: "Catalyst needs your attention in Settings", reason: "Catalyst needs recovery. Some agents may run without checks." };
  if (status?.protection_lifecycle) return { tone: "warn", label: "Catalyst needs your attention in Settings", reason: "Catalyst is updating. Open Settings › General to check progress." };
  const reasons = status?.health_reasons ?? [];
  const danger = reasons.find((reason) => reason.severity === "danger");
  if (danger) return { tone: "error", label: `Checks stopped: ${danger.summary}`, reason: danger.summary };
  const attention = reasons.find((reason) => reason.severity === "attention");
  return attention ? { tone: "warn", label: `Needs attention: ${attention.summary}`, reason: attention.summary } : null;
}

const PROVIDERS = new Set(["claude-code", "codex", "muse"]);

/** An agent's badge: Checks on, Paused (Changing… while a pause is under way, Not resumed yet until a resume
 *  finishes), Needs attention while its hooks have to move, or Off. */
function stateOf(tool: StatusTool, lifecycle: string | undefined): { tone: Tone; label: string } {
  if (!tool.installed && !tool.governed) return { tone: "gray", label: "Off" };
  const state = toolState(tool, lifecycle);
  return state.label === "On" ? { tone: "ok", label: "Checks on" } : state;
}

/** The line under an agent's name: why it is off, or what it last did. */
function subOf(tool: StatusTool): string {
  if (!tool.installed && !tool.governed) return "Not installed";
  if (!tool.governed) return "Not connected";
  return factsOf(tool);
}

/** Its hooks are still in the developer's own settings, from an older install. */
const needsMove = (tool: StatusTool) => hooksStateOf(tool) === "needs_migration";

/** What an agent last did, in one line: when it was seen, its goal checks. Unknowns are left out. */
function factsOf(tool: StatusTool): string {
  const coverage = coverageOf(tool.coverage);
  const mode = coverage?.goal.mode;
  return [
    hooksFact(tool),
    coverage?.hooks.observed_at && `Last seen ${when(coverage.hooks.observed_at)}`,
    coverage?.goal.state === "observed" && mode && mode !== "inactive" && `Goal checks: ${mode === "notify" ? "Warn" : mode === "block" ? "Block" : "Off"}`,
  ].filter(Boolean).join(" · ");
}

/** What Catalyst cannot check for a connected agent. It has a line of its own that wraps, so it is never cut off. */
function AgentLimit({ tool }: { tool: StatusTool }) {
  if (!tool.governed || coverageOf(tool.coverage)?.outcomes.state !== "unreported") return null;
  return <span className="block"><span className="sr-only">{toolName(tool.provider)}: </span>Catalyst can’t see what this agent’s actions returned</span>;
}

/** Protecting an agent runs init, which may need an administrator or a browser sign-in. */
function Agents({ status, standalone, onTabChange }: { status: StatusDoc; standalone: boolean; onTabChange: (tab: ProtectionTab) => void }) {
  const shell = useShell();
  const { documents, platform } = useApp();
  const cli = useCli();
  const reload = () => documents.reloadArgs(STATUS_SUMMARY_ARGS);
  const newlyInstalling = useRef<string | null>(null);
  const installed = () => {
    const provider = newlyInstalling.current;
    newlyInstalling.current = null;
    if (!provider) return reload();
    void documents.load(STATUS_SUMMARY_ARGS, isStatus).then(status => {
      if (status?.tools.some(t => t.provider === provider && t.governed && t.installed)) {
        platform.track("agent_protected", { provider });
      }
    }).catch(() => undefined);
  };
  const admin = useAdminFlow(installed, () => { newlyInstalling.current = null; });
  const [active, setActive] = useState<string | null>(null);
  const busy = cli.busy || admin.busy;
  const [sessionTool, setSessionTool] = useState<string | null>(null);
  const [modelTool, setModelTool] = useState<string | null>(null);
  const dialogTrigger = useRef<HTMLButtonElement | null>(null);
  const sessions = platform.bundledSessions;

  function closeDialog(close: () => void) {
    close();
    window.requestAnimationFrame(() => dialogTrigger.current?.focus());
  }

  /** Open in Workspace: agents run there, with this agent chosen; the developer picks the project. */
  function openSession(provider: string) {
    if (shell.connectCodingTools) {
      shell.connectCodingTools();
      return;
    }
    if (provider === "claude-code" || provider === "codex" || provider === "muse") requestStart({ provider, text: "" });
    shell.navigate("sessions");
  }


  /** Runs `init` (or the command status names to move the agent's hooks), then any administrator step it stages. */
  async function protect(provider: string, args = ["init", "--provider", provider, ...(standalone ? ["--standalone"] : [])]) {
    if (shell.connectCodingTools) {
      shell.connectCodingTools();
      return;
    }
    setActive(provider);
    const out = await cli.run(args);
    if (!out || out.kind !== "result" || !out.ok) return;
    newlyInstalling.current = status.tools.some(t => t.provider === provider && !t.governed) ? provider : null;
    const plan = adminPlanOf(out.events) ?? planFromResult(out.body);
    if (plan) admin.request(plan, adminManualOf(out.events), adminPurposeOf(out.events));
    else installed();
  }

  const reasons = status.health_reasons ?? [];
  const bundled = status.tools.filter((t) => pinnedRuntime(t.runtime_source));
  const external = status.tools.filter((t) => !pinnedRuntime(t.runtime_source));
  const protectButton = (t: StatusTool) => (
    <Button size="sm" variant="secondary" data-tour="protection-protect" disabled={busy} onClick={() => void protect(t.provider)}>
      {cli.busy && active === t.provider && <Spinner />}
      Set up
    </Button>
  );
  // Shown until the move is done: status reports the agent this way until its hooks are administrator-owned.
  const moveButton = (t: StatusTool) => (
    <Button size="sm" variant="primary" disabled={busy} onClick={() => void protect(t.provider, hooksMoveArgs(status, t.provider, standalone))}>
      {cli.busy && active === t.provider && <Spinner />}
      {MOVE_HOOKS_LABEL}
    </Button>
  );
  /** Where a protected agent's hooks are, when that asks something of the developer or differs from the usual. */
  const hooksLine = (t: StatusTool) => (hooksStateOf(t) === "managed" ? null : hooksNote(t, platform.strings.device));
  const shown = external.filter((t) => t.installed || t.governed || t.selected);
  const lifecycle = status.protection_lifecycle;
  // Verify asks for a fresh action from an agent whose checks run now; a paused one has none to show.
  const canVerify = (t: StatusTool) => t.governed && !!sessions && !lifecycle;
  function agentRow(t: StatusTool) {
    const state = stateOf(t, lifecycle);
    const sub = subOf(t);
    const note = t.governed ? hooksLine(t) : null;
    return (
      <SettingRow
        key={t.provider}
        className="items-center"
        icon={<ToolLogo provider={t.provider} />}
        title={toolName(t.provider)}
        description={
          <>
            <span className="block truncate" title={sub}>{sub}</span>
            <AgentLimit tool={t} />
            {note && <span className="block">{note}</span>}
          </>
        }
        control={
          <>
            <Badge tone={state.tone}>{state.label}</Badge>
            {needsMove(t) && moveButton(t)}
            {t.installed && !t.governed && protectButton(t)}
            {t.selected && <Button size="sm" variant="secondary" onClick={() => shell.openSettings(t.provider)}>Settings</Button>}
          </>
        }
      />
    );
  }

  return (
    <BrowserSignIn cli={cli}>
      <Stack gap="lg">
        <ManagedEngineCard />
        {reasons.length > 0 && (
          <Card title="Needs attention" label="Needs attention">
            {reasons.map((reason) => (
              <SettingRow
                key={reason.code}
                className="items-center"
                title={reason.summary}
                control={!PROVIDERS.has(reason.subject) && <Button size="sm" variant="secondary" onClick={() => onTabChange("diagnostics")}>Open diagnostics</Button>}
              />
            ))}
          </Card>
        )}
        <Card title="Agents" label="Agents">
          {bundled.map((t) => {
            const state = stateOf(t, lifecycle);
            return <BundledAccountRow key={t.provider} tool={t} onSignedIn={reload} onDownloaded={reload}
              meta={<Badge tone={state.tone}>{state.label}</Badge>}
              extra={<div className="mt-2 flex flex-wrap gap-2">
                {t.governed && <Note className="basis-full">{subOf(t)}<AgentLimit tool={t} /></Note>}
                {hooksLine(t) && <Note className="basis-full">{hooksLine(t)}</Note>}
                {!t.governed && t.sign_in === "signed_in" && protectButton(t)}
                {canVerify(t) && <Button size="sm" variant="secondary" onClick={(e) => {
                  dialogTrigger.current = e.currentTarget;
                  setSessionTool(t.provider);
                }}>Verify</Button>}
                {t.sign_in === "signed_in" && <Button size="sm" variant="secondary" onClick={(e) => {
                  dialogTrigger.current = e.currentTarget;
                  setModelTool(t.provider);
                }}>Check model</Button>}
                {t.governed && <Button size="sm" variant="secondary" onClick={() => openSession(t.provider)}>Open in Workspace</Button>}
                {needsMove(t) && moveButton(t)}
                {t.selected && <Button size="sm" variant="secondary" onClick={() => shell.openSettings(t.provider)}>Settings</Button>}
              </div>}
            />;
          })}
          {shown.map(agentRow)}
          {bundled.length === 0 && shown.length === 0 && <SettingRow title={`No agents found on this ${platform.strings.device} yet`} />}
        </Card>
        {active && <StepList events={cli.events} />}
        <ErrorNote message={cli.error} />
        <AdminCard flow={admin} />
      </Stack>
      {modelTool && <BundledModelDialog key={modelTool} provider={modelTool} onClose={() => closeDialog(() => setModelTool(null))} />}
      {sessionTool && sessions && <ProviderSession key={sessionTool} provider={sessionTool} sessions={sessions} onClose={(verified) => {
        if (verified) reload();
        closeDialog(() => setSessionTool(null));
      }} />}
    </BrowserSignIn>
  );
}

function BundledModelDialog({ provider, onClose }: { provider: string; onClose: () => void }) {
  const checks = useSetupPrerequisites(true, true);
  const [choice, setChoice] = useState("");
  const options = (checks.doc?.checker_options ?? []).filter((o) => o.provider === provider && o.available);
  const items = modelItems(options, { first: provider });
  const saved = checks.doc?.default_model;
  const savedChoice = saved?.provider === provider ? choiceOf(saved.provider, saved.model) : "";
  const value = choice || (items.some((item) => item.value === savedChoice) ? savedChoice : "");
  const selection = items.some((item) => item.value === value && !item.disabled) ? modelChoice(value, options) : null;
  const check = useBundledModelCheck(selection, checks.revision);
  useRecheckOnFocus(!check.busy, checks.reload);
  const title = `Check ${toolName(provider)}’s model`;

  return <Modal label={title} title={title} actions={<Button variant="secondary" onClick={onClose}>Close</Button>}>
    <SettingRow title="Model" control={<PopUp label="Model on your plan" value={value || "openbox:unchosen"}
      items={[{ value: "openbox:unchosen", label: "Choose a model", disabled: true }, ...items]}
      disabled={checks.loading || check.busy || items.length === 0} onChange={setChoice} />} />
    <ErrorNote title="Couldn’t list models" message={checks.error ?? null} />
    {!checks.loading && items.length === 0 && <Note>{checks.doc?.checker_options.find((o) => o.provider === provider)?.reason ?? "No models are available."}</Note>}
    {check.row}
  </Modal>;
}

/**
 * Protection, one page: Manage agents in the toolbar, the agents and their checks, Security Check, and a way
 * into Rule review and Diagnostics (`doctor`) at the end. `tab` names the part a link asked for: Rule review,
 * Diagnostics and the built-in checks' settings open as pages of their own with Back to Protection; Security Check scrolls into view.
 */
export default function Protection({ status, tab, onTabChange, standalone }: {
  status: StatusDoc;
  tab: ProtectionTab;
  onTabChange: (tab: ProtectionTab) => void;
  standalone: boolean;
}) {
  const shell = useShell();
  const device = useDevice();
  const scanRef = useRef<HTMLElement>(null);
  useEffect(() => {
    if (tab === "scan") scanRef.current?.scrollIntoView?.({ block: "start" });
  }, [tab]);
  const back = () => onTabChange("agents");

  if (tab === "diagnostics") {
    return <Window toolbar={<Toolbar title="Diagnostics" page="protection" onBack={back} />}><Health /></Window>;
  }
  if (tab === "review") {
    return <Window toolbar={<Toolbar title="Rule review" page="protection" onBack={back} />}><RuleReview /></Window>;
  }
  if (tab === "checks") {
    // The built-in checks' own settings: the same pane and save bar as Settings.
    return (
      <Window toolbar={<Toolbar title="Built-in checks" page="protection" onBack={back} />}>
        <Page>
          <Note>Most warn you, for example about downloaded scripts. Change them in Settings › Safety checks.</Note>
        </Page>
        <Settings section="safety" />
      </Window>
    );
  }
  // Manage agents opens the agent Settings names first: the selected agent's, else the first protected one's.
  const manage = status.tools.find((t) => t.selected) ?? status.tools.find((t) => t.governed);
  return (
    <Window toolbar={
      <Toolbar title="Agents" page="protection">
        <Button size="sm" variant="secondary" onClick={() => shell.openSettings(manage?.provider)}>Manage agents</Button>
      </Toolbar>
    }>
      <Page gap="lg">
        {status.protection_lifecycle && !pausedOrUnfinished(status.protection_lifecycle) && (
          <Card title="Catalyst is updating">
            <SettingRow title="Wait for it to finish, or open Settings › General to check progress." />
          </Card>
        )}
        {/* The product tour's Protection steps point at these three parts (they were tabs). */}
        <div data-tour="protection-tabs-agents" className="flex flex-col gap-6">
          <Agents status={status} standalone={standalone} onTabChange={onTabChange} />
        </div>
        <section ref={scanRef} aria-label="Security Check results" data-tour="protection-tabs-scan" className="flex scroll-mt-4 flex-col gap-4">
          <SecurityCheck />
        </section>
        <Card title="Rule review" label="Rule review">
          <SettingRow className="items-center" title="Compare recent decisions with Jev"
            description="See where Jev disagreed, and mark a rule wrong if it stopped something it shouldn’t have."
            control={<Button size="sm" variant="secondary" onClick={() => onTabChange("review")}>Open rule review</Button>} />
        </Card>
        <div data-tour="protection-tabs-diagnostics">
        <Card title="Diagnostics" label="Diagnostics">
          <SettingRow className="items-center" title="Check Catalyst itself"
            description={`Runs Catalyst’s own checks on this ${device} and says how to fix what fails.`}
            control={<Button size="sm" variant="secondary" onClick={() => onTabChange("diagnostics")}>Open diagnostics</Button>} />
        </Card>
        </div>
      </Page>
    </Window>
  );
}
