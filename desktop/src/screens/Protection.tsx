import { useRef, useState } from "react";
import { STATUS_SUMMARY_ARGS, useApp, useCli } from "../app-context";
import { coverageOf } from "../cli/coverage-types";
import { hooksStateOf, isStatus, pinnedRuntime, type StatusDoc, type StatusTool } from "../cli/types";
import { messageOf } from "../cli/bridge";
import BrowserSignIn from "../ui/BrowserSignIn";
import { ManagedEngineCard } from "../ui/ManagedEngine";
import { Button, PopUp } from "../ui/controls";
import { Note, Page, SettingRow } from "../ui/layout";
import { AdminCard, Badge, Card, ErrorNote, Modal, Spinner, StepList, ToolLogo, adminManualOf, adminPlanOf, adminPurposeOf, planFromResult, toolName, useAdminFlow, when, type Tone } from "../ui/parts";
import { MOVE_HOOKS_LABEL, hooksFact, hooksMoveArgs, hooksNote, toolState } from "../ui/sections";
import { Toolbar, Window, useShell } from "../ui/window";
import { BundledAccountRow, modelChoice, useBundledModelCheck } from "./BundledAgent";
import { useRecheckOnFocus } from "./AgentSignIn";
import { choiceOf, modelItems } from "./DefaultModel";
import { ProviderSession } from "./ProviderSession";
import { useSetupPrerequisites } from "./setup-prerequisites";
import Health from "./Health";
import { ScanButton, ScanPane } from "./Scan";

export type ProtectionTab = "agents" | "scan" | "diagnostics";

export interface ProtectionIndicator {
  tone: "warn" | "error";
  label: string;
}

export function protectionIndicatorOf(status: StatusDoc | null): ProtectionIndicator | null {
  if (status?.protection_lifecycle === "paused") return { tone: "warn", label: "OpenBox is paused. Resume it in Settings." };
  if (status?.protection_lifecycle) return { tone: "warn", label: "OpenBox protection needs review in Settings" };
  const reasons = status?.health_reasons ?? [];
  const danger = reasons.find((reason) => reason.severity === "danger");
  if (danger) return { tone: "error", label: `Protection failure: ${danger.summary}` };
  const attention = reasons.find((reason) => reason.severity === "attention");
  return attention ? { tone: "warn", label: `Protection needs attention: ${attention.summary}` } : null;
}

const TABS: [ProtectionTab, string][] = [
  ["agents", "Agents"],
  ["scan", "Scan"],
  ["diagnostics", "Diagnostics"],
];
const PROVIDERS = new Set(["claude-code", "codex", "muse"]);

function stateOf(tool: StatusTool): { tone: Tone; label: string } {
  if (!tool.installed) return { tone: "warn", label: "Not Installed" };
  return toolState(tool);
}

const AGENT_GROUPS = ["Protected", "Not Protected"] as const;
type AgentGroup = typeof AGENT_GROUPS[number];

/** A protected agent whose hooks still have to move to administrator-owned settings stays Protected,
 *  badged Needs Attention: its hooks run meanwhile. */
function groupOf(tool: StatusTool): AgentGroup {
  return !tool.installed || !tool.governed ? "Not Protected" : "Protected";
}

/** Its hooks are still in the developer's own settings, from an older install. */
const needsMove = (tool: StatusTool) => hooksStateOf(tool) === "needs_migration";

/** What an agent last did, in one line: where its hooks are, when it was seen, its goal checks, what it
 *  cannot report. Unknowns are left out. */
function factsOf(tool: StatusTool): string {
  const coverage = coverageOf(tool.coverage);
  const mode = coverage?.goal.mode;
  return [
    hooksFact(tool),
    coverage?.hooks.observed_at && `Last seen ${when(coverage.hooks.observed_at)}`,
    coverage?.goal.state === "observed" && mode && mode !== "inactive" && `Goal checks: ${mode === "notify" ? "Warn" : mode === "block" ? "Block" : "Off"}`,
    coverage?.outcomes.state === "unreported" && "Doesn't report tool results",
  ].filter(Boolean).join(" · ");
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
  const [sessionError, setSessionError] = useState<string | null>(null);
  const [launching, setLaunching] = useState<string | null>(null);
  const dialogTrigger = useRef<HTMLButtonElement | null>(null);
  const sessions = platform.bundledSessions;

  function closeDialog(close: () => void) {
    close();
    window.requestAnimationFrame(() => dialogTrigger.current?.focus());
  }

  async function openSession(provider: string) {
    if (!sessions || launching) return;
    if (shell.connectCodingTools) {
      shell.connectCodingTools();
      return;
    }
    setLaunching(provider);
    setSessionError(null);
    try {
      const workspace = await platform.chooseFolder(`Open a ${toolName(provider)} workspace`);
      if (workspace) await sessions.launch(provider, workspace);
    } catch (e) {
      setSessionError(messageOf(e));
    } finally {
      setLaunching(null);
    }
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
      Protect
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
  function agentRow(t: StatusTool, group: AgentGroup) {
    const state = stateOf(t);
    const facts = t.governed ? factsOf(t) : "";
    const note = hooksLine(t);
    return (
      <SettingRow
        key={t.provider}
        className="items-center"
        icon={<ToolLogo provider={t.provider} />}
        title={toolName(t.provider)}
        description={(facts || note) && (
          <>
            {facts && <span className="block truncate" title={facts}>{facts}</span>}
            {note && <span className="block">{note}</span>}
          </>
        )}
        control={
          <>
            {(t.governed || t.selected) && state.label !== group && <Badge tone={state.tone} dot>{state.label}</Badge>}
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
      <Page gap="lg">
        <ManagedEngineCard />
        {reasons.length > 0 && (
          <Card title="Needs Attention" label="Needs Attention">
            {reasons.map((reason) => (
              <SettingRow
                key={reason.code}
                className="items-center"
                title={reason.summary}
                control={!PROVIDERS.has(reason.subject) && <Button size="sm" variant="secondary" onClick={() => onTabChange("diagnostics")}>Open Diagnostics</Button>}
              />
            ))}
          </Card>
        )}
        {bundled.length > 0 && <Card title="Managed Agents" label="Managed Agents">
          {bundled.map((t) => {
            const state = stateOf(t);
            return <BundledAccountRow key={t.provider} tool={t} onSignedIn={reload} onDownloaded={reload}
              meta={<>
                {t.governed && state.label !== "Protected" && <Badge tone={state.tone} dot>{state.label}</Badge>}
              </>}
              extra={<div className="mt-2 flex flex-wrap gap-2">
                {hooksLine(t) && <Note className="basis-full">{hooksLine(t)}</Note>}
                {!t.governed && t.sign_in === "signed_in" && protectButton(t)}
                {t.sign_in === "signed_in" && <Button size="sm" variant="secondary" onClick={(e) => {
                  dialogTrigger.current = e.currentTarget;
                  setModelTool(t.provider);
                }}>Verify Model</Button>}
                {t.governed && sessions && <Button size="sm" variant="secondary" onClick={(e) => {
                  dialogTrigger.current = e.currentTarget;
                  setSessionTool(t.provider);
                }}>Verify Protection</Button>}
                {t.governed && sessions && <Button size="sm" variant="secondary" disabled={!!launching}
                  onClick={() => void openSession(t.provider)}>{launching === t.provider && <Spinner />} Open Session…</Button>}
                {needsMove(t) && moveButton(t)}
                {t.selected && <Button size="sm" variant="secondary" onClick={() => shell.openSettings(t.provider)}>Settings</Button>}
              </div>}
            />;
          })}
        </Card>}
        {AGENT_GROUPS.map((group) => {
          const tools = shown.filter((tool) => groupOf(tool) === group);
          if (tools.length === 0 && (group !== "Protected" || bundled.length > 0)) return null;
          return (
            <Card key={group} title={group} label={group}>
              {tools.length === 0 && <SettingRow title="No agents protected yet" />}
              {tools.map((tool) => agentRow(tool, group))}
            </Card>
          );
        })}
        {active && <StepList events={cli.events} />}
        <ErrorNote message={cli.error ?? sessionError} />
        <AdminCard flow={admin} />
      </Page>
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
  const title = `Verify ${toolName(provider)} model`;

  return <Modal label={title} title={title} actions={<Button variant="secondary" onClick={onClose}>Close</Button>}>
    <SettingRow title="Model" control={<PopUp label="Subscription model" value={value || "openbox:unchosen"}
      items={[{ value: "openbox:unchosen", label: "Choose a Model", disabled: true }, ...items]}
      disabled={checks.loading || check.busy || items.length === 0} onChange={setChoice} />} />
    <ErrorNote title="Couldn’t list models" message={checks.error ?? null} />
    {!checks.loading && items.length === 0 && <Note>{checks.doc?.checker_options.find((o) => o.provider === provider)?.reason ?? "No models are available."}</Note>}
    {check.row}
  </Modal>;
}

/**
 * Protection: Agents (each agent's protection, and what needs attention), Scan (this Mac's agent
 * settings, with Scan This Mac in the toolbar) and Diagnostics (`doctor`), as underline tabs.
 */
export default function Protection({ status, tab, onTabChange, standalone }: {
  status: StatusDoc;
  tab: ProtectionTab;
  onTabChange: (tab: ProtectionTab) => void;
  standalone: boolean;
}) {
  let content;
  if (tab === "scan") content = <ScanPane />;
  else if (status.protection_lifecycle) content = (
    <Page>
      <Card title={status.protection_lifecycle === "paused" ? "OpenBox is paused" : "OpenBox protection is changing"}>
        <SettingRow title={status.protection_lifecycle === "paused" ? "Coding agents are running directly." : "An OpenBox operation needs to finish."}
          description="Open Settings → General to resume protection or check its progress." />
      </Card>
    </Page>
  );
  else if (tab === "diagnostics") content = <Health />;
  else content = <Agents status={status} standalone={standalone} onTabChange={onTabChange} />;

  return (
    <Window toolbar={<Toolbar title="Protection" page="protection" views={{ label: "Protection", tabs: TABS, current: tab, onChange: onTabChange, idPrefix: "protection", tour: "protection-tabs" }}>{tab === "scan" && <ScanButton />}</Toolbar>}>
      <div id={`protection-panel-${tab}`} role="tabpanel" aria-labelledby={`protection-tab-${tab}`}>
        {content}
      </div>
    </Window>
  );
}
