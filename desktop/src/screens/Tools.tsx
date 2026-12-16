import { useRef, useState, type ReactNode } from "react";
import { cn } from "cn";
import { Checkbox } from "@/components/ui/checkbox";
import { STATUS_SUMMARY_ARGS, useApp, useCli, useDocument } from "../app-context";
import { hooksStateOf, isStatus, signInOf, type StatusDoc, type StatusTool } from "../cli/types";
import BrowserSignIn from "../ui/BrowserSignIn";
import { Button } from "../ui/controls";
import { TechnicalDetails } from "../ui/disclosure";
import type { KeyValueItem } from "../ui/layout";
import { CardBody, Heading, Note, Page, Row, SettingRow, Stack } from "../ui/layout";
import { AdminCard, Badge, Card, ErrorNote, Spinner, StepList, ToolLogo, adminManualOf, adminPlanOf, adminPurposeOf, planFromResult, toolName, useAdminFlow } from "../ui/parts";
import { MOVE_HOOKS_LABEL, hooksMoveArgs, hooksNote } from "../ui/sections";
import { Toolbar, Window } from "../ui/window";
import { useAgentSignIn } from "./AgentSignIn";
import { BrowserWait, browserPrompt, useOpenBrowser } from "./SignIn";

interface ToolsProps {
  standalone: boolean;
  embedded?: boolean;
}

/** Register or repair each tool on this Mac, one at a time (Protection → Agents). */
export default function Tools({ standalone, embedded = false }: ToolsProps) {
  const { platform } = useApp();
  const device = platform.strings.device;
  const status = useDocument(STATUS_SUMMARY_ARGS, isStatus);
  const cli = useCli();
  const admin = useAdminFlow(status.reload);
  const [active, setActive] = useState<string | null>(null);

  async function govern(provider: string, args = initArgs(provider, standalone)) {
    setActive(provider);
    const out = await cli.run(args);
    if (!out || out.kind !== "result" || !out.ok) return;
    const plan = adminPlanOf(out.events) ?? planFromResult(out.body);
    if (plan) admin.request(plan, adminManualOf(out.events), adminPurposeOf(out.events));
    else status.reload();
  }

  const tools = status.doc?.tools ?? [];
  const busy = cli.busy || admin.busy;
  const ready = (t: StatusTool) => t.selected && t.installed && t.governed;
  const firstOpen = tools.find((t) => t.installed && !ready(t))?.provider;

  const right = (t: StatusTool) => {
    if (cli.busy && active === t.provider)
      return (
        <Badge tone="brand">
          <Spinner />
          Setting up
        </Badge>
      );
    if (hooksStateOf(t) === "needs_migration") {
      return (
        <Row wrap justify="end">
          <Badge tone="warn" dot>Needs attention</Badge>
          <Button variant="primary" size="sm" onClick={() => void govern(t.provider, hooksMoveArgs(status.doc, t.provider, standalone))} disabled={busy}>
            {MOVE_HOOKS_LABEL}
          </Button>
        </Row>
      );
    }
    if (t.selected && (!t.installed || !t.governed)) {
      return (
        <Row wrap justify="end">
          <Badge tone="warn" dot>Needs attention</Badge>
          <Button variant="secondary" size="sm" aria-label={`Repair ${toolName(t.provider)} protection`} onClick={() => void govern(t.provider)} disabled={busy}>
            Repair
          </Button>
        </Row>
      );
    }
    if (!t.installed) return <Badge>Not installed</Badge>;
    if (ready(t)) return <AgentStatus tool={t} />;
    return (
      <Button variant={t.provider === firstOpen ? "primary" : "secondary"} size="sm" onClick={() => void govern(t.provider)} disabled={busy}>
        Protect {toolName(t.provider)}
      </Button>
    );
  };

  const toolCard = (t: StatusTool) => (
    <Card key={t.provider} label={toolName(t.provider)}>
      <CardBody>
        <Stack gap="sm">
          <Row>
            <ToolLogo provider={t.provider} />
            <div className="min-w-0 flex-1">
              <div className="font-semibold">{toolName(t.provider)}</div>
              <div className="text-xs text-muted-foreground">{toolStatusLine(t, device)}</div>
            </div>
            {right(t)}
          </Row>
          {active === t.provider && <StepList events={cli.events} />}
          {active === t.provider && <ErrorNote message={cli.error} />}
          {t.selected && t.governed && status.doc && <TechnicalDetails items={recordingItems(t.provider, status.doc)} />}
        </Stack>
      </CardBody>
    </Card>
  );
  /** One labelled group of agent cards; an empty group is not shown. */
  const toolGroup = (title: string, list: StatusTool[]) => list.length > 0 && (
    <Stack gap="sm">
      <Heading>{title}</Heading>
      {list.map(toolCard)}
    </Stack>
  );

  const body = (
    <BrowserSignIn cli={cli}>
      <Page>
        {embedded && <Note>Turn on OpenBox for each coding agent on this {device}.</Note>}
        <ErrorNote message={status.error} />
        {toolGroup("Protected agents", tools.filter((tool) => tool.selected))}
        {toolGroup("Available to protect", tools.filter((tool) => tool.installed && !tool.selected))}
        {toolGroup("Not detected", tools.filter((tool) => !tool.installed && !tool.selected))}
        <AdminCard flow={admin} />
      </Page>
    </BrowserSignIn>
  );
  return embedded ? body : <Window toolbar={<Toolbar title="Agents" />}>{body}</Window>;
}

const initArgs = (provider: string, standalone: boolean) => ["init", "--provider", provider, ...(standalone ? ["--standalone"] : [])];

/**
 * The agents a step protects, as checkboxes: first-run setup's agents step, and the agents Settings
 * links once it signs in to an organization. `start` sets up each checked agent not yet protected
 * (`init --provider`, registering it with the organization unless `standalone`), pausing for any
 * administrator step it stages; with `link` it then links them (`auth --login`). An agent already
 * protected (and, with `link`, registered) stays checked and is not set up again. With `everyAgent`
 * every agent OpenBox supports is listed, one not installed on this Mac shown but not checkable, and
 * `rescan` reads the Mac again; `chosen` is the checked agents. With `signIn` (first-run setup) each
 * checked agent also shows whether its own CLI is signed in, with Sign In… when it is not, and the step
 * cannot continue while a checked agent is signed out; an unchecked agent is never held to it. The
 * status this reads is one the app re-reads whenever the window comes to the front.
 */
export function useProtectAgents({ standalone, link, onDone, everyAgent = false, signIn = false }: { standalone: boolean; link: boolean; onDone: () => void; everyAgent?: boolean; signIn?: boolean }): {
  picker: ReactNode;
  canContinue: boolean;
  busy: boolean;
  start: () => void;
  chosen: string[];
  rescan: () => void;
  scanning: boolean;
} {
  const status = useDocument(STATUS_SUMMARY_ARGS, isStatus);
  const cli = useCli();
  const openBrowser = useOpenBrowser(cli);
  const [picked, setPicked] = useState<Set<string> | null>(null);
  const [active, setActive] = useState<string | null>(null);
  // The agents still to set up once an administrator step finishes.
  const rest = useRef<string[]>([]);
  const admin = useAdminFlow(() => void protect(rest.current), () => setActive(null));

  const listed = status.doc?.tools.filter((t) => everyAgent || t.installed) ?? [];
  const tools = listed.filter((t) => t.installed);
  const ready = (t: StatusTool) => t.governed && !(link && t.needs_registration);
  // Until the developer changes it, the agents this Mac already selected are checked.
  const isPicked = (t: StatusTool) => t.installed && (ready(t) || (picked ? picked.has(t.provider) : t.selected));
  const busy = cli.busy || admin.busy;
  const signedOut = signIn ? tools.filter((t) => isPicked(t) && t.sign_in === "signed_out") : [];

  async function protect(list: string[]) {
    for (const [i, provider] of list.entries()) {
      setActive(provider);
      const out = await cli.run(initArgs(provider, standalone));
      if (!out || out.kind !== "result" || !out.ok) return;
      const plan = adminPlanOf(out.events) ?? planFromResult(out.body);
      if (plan) {
        rest.current = list.slice(i + 1);
        admin.request(plan, adminManualOf(out.events), adminPurposeOf(out.events));
        return;
      }
    }
    setActive(null);
    rest.current = [];
    status.reload();
    if (link) {
      const linked = await cli.run(["auth", "--login"]);
      if (!linked || linked.kind !== "result" || !linked.ok) return;
    }
    onDone();
  }

  function toggle(t: StatusTool, on: boolean) {
    setPicked((current) => {
      const next = new Set(current ?? tools.filter((x) => x.selected).map((x) => x.provider));
      if (on) next.add(t.provider);
      else next.delete(t.provider);
      return next;
    });
  }

  const prompt = browserPrompt(cli);
  const picker = prompt ? (
    <Stack gap="sm" className="items-start">
      <BrowserWait prompt={prompt} />
      <Button variant="secondary" onClick={() => openBrowser(prompt)} disabled={!prompt.url}>
        Open Browser
      </Button>
    </Stack>
  ) : (
    <Stack>
      <ErrorNote message={status.error} />
      {listed.length > 0 && (
        <Card>
          {listed.map((t) => (
            <ProtectRow
              key={t.provider}
              tool={t}
              signIn={signIn && isPicked(t)}
              onSignedIn={status.reload}
              description={!t.installed ? "Not installed" : active === t.provider && cli.busy ? "Setting up…" : undefined}
              checkbox={<Checkbox checked={isPicked(t)} disabled={busy || ready(t) || !t.installed} aria-label={`Protect ${toolName(t.provider)}`} onCheckedChange={(on) => toggle(t, on === true)} />}
            />
          ))}
        </Card>
      )}
      {signedOut.length > 0 && !busy && <Note>Sign in to every checked agent to continue.</Note>}
      <StepList events={cli.events} />
      <ErrorNote message={cli.error} />
      <AdminCard flow={admin} />
    </Stack>
  );

  return {
    picker,
    busy,
    canContinue: status.doc !== null && !status.error && !busy && tools.some(isPicked) && signedOut.length === 0,
    start: () => void protect(tools.filter((t) => isPicked(t) && !ready(t)).map((t) => t.provider)),
    chosen: tools.filter(isPicked).map((t) => t.provider),
    rescan: status.reload,
    scanning: status.loading,
  };
}

/**
 * One agent in the protect step: its checkbox, and with `signIn` its own CLI's sign-in state and
 * Sign In… (the browser wait shows under its name while that runs).
 */
function ProtectRow({ tool, signIn, onSignedIn, description, checkbox }: { tool: StatusTool; signIn: boolean; onSignedIn: () => void; description?: string; checkbox: ReactNode }) {
  const account = useAgentSignIn({ provider: tool.provider, state: signInOf(tool.sign_in), onSignedIn });
  const shown = signIn || account.busy;
  return (
    <SettingRow
      className={cn("items-center", !tool.installed && "opacity-60")}
      aria-disabled={!tool.installed || undefined}
      icon={<ToolLogo provider={tool.provider} />}
      title={toolName(tool.provider)}
      description={description}
      control={
        <>
          {shown && account.control}
          {checkbox}
        </>
      }
    >
      {shown && account.panel}
    </SettingRow>
  );
}

/** A protected agent's status in one word or two, the same on every setup screen. */
export function AgentStatus({ tool }: { tool: StatusTool }) {
  if (!tool.governed) return <Badge>Not turned on</Badge>;
  if (hooksStateOf(tool) === "needs_migration") return <Badge tone="warn" dot>Needs attention</Badge>;
  return <Badge tone="ok" dot>Protected</Badge>;
}

function toolStatusLine(tool: StatusTool, device: string): string {
  if (tool.selected && !tool.installed) return `This selected agent is no longer installed on this ${device}.`;
  if (tool.selected && !tool.governed) return "Protection is interrupted because the OpenBox hook is missing.";
  // Where its hooks are: administrator-owned, still to move there, or the agent's own settings.
  const where = hooksNote(tool, device);
  if (where) return hooksStateOf(tool) === "managed" ? `OpenBox checks this agent's actions. ${where}` : where;
  if (tool.selected && tool.governed) return "OpenBox checks this agent's actions.";
  if (tool.installed) return `Found on this ${device} and available to protect.`;
  return `Install ${toolName(tool.provider)}, then come back here`;
}

/**
 * The lanes recording one protected tool: hooks always, telemetry while its
 * lane is up, and Browser Chats (the relay) only where the developer turned it
 * on and the system proxy lists the tool.
 */
function recordingItems(provider: string, doc: StatusDoc): KeyValueItem[] {
  const telemetry = doc.lanes.some((l) => l.lane === "telemetry" && l.up);
  const relay = doc.relay;
  let relayText = "Off";
  if (relay?.consent === "granted" && relay.providers.includes(provider)) {
    relayText = relay.seen?.includes(provider) ? "On" : "On, no traffic seen yet";
  }
  return [
    { label: "Agent events", value: "Recorded" },
    { label: "Telemetry", value: telemetry ? "Up" : "Down" },
    { label: "Browser Chats", value: relayText },
  ];
}
