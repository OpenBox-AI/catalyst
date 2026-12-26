import { useEffect, useState } from "react";
import { STATUS_SUMMARY_ARGS, useApp, useDocument, useScanController } from "../app-context";
import { finopsRange, finopsRequest } from "../cli/finops-client";
import { isSessionList, isStatus, isAttention, isToday, type SessionListEntry, type StatusDoc, type TodayEntry } from "../cli/types";
import { isCompilationModel } from "../rules/compilation";
import { Callout } from "../ui/callout";
import { FEATURES, PINS_CHANGED, readPins } from "../ui/features";
import { Button } from "../ui/controls";
import { headlineOf } from "../ui/findings";
import { CardBody, Page, SettingRow, metricRow } from "../ui/layout";
import { Badge, Card, ErrorNote, Loading, PanelError, Spinner, ToolLogo, clock, toolName } from "../ui/parts";
import { protectedProviders, projectName, toolState } from "../ui/sections";
import { SessionRow } from "../ui/session-row";
import { Toolbar, Window, useShell } from "../ui/window";
import { workCost } from "./FinopsUsage";
import { requestStart } from "./workspace/start-request";
import { OpenInTerminal } from "./open-agent";
import { AgentNotSupported, useAgentSupport } from "./workspace/support";
import { SUGGESTIONS } from "./workspace/NewSession";
import { protectionIndicatorOf } from "./Protection";

/** A figure that is still loading, or has no value. */
const NONE = "—";

type WeekCost = { value: string; partial: boolean; note?: string };

/** This week's estimated cost of coding work ("$12.40"), as Costs totals it for the local week, and
 *  whether some of the week's usage has no price; null while it loads. A dash, with why, when nothing is
 *  priced yet or Costs can't be read. */
function useWeekCost(): WeekCost | null {
  const { runCli } = useApp();
  const [cost, setCost] = useState<WeekCost | null>(null);
  useEffect(() => {
    let live = true;
    const timezone = Intl.DateTimeFormat().resolvedOptions().timeZone;
    finopsRequest(runCli, "summary", { ...finopsRange("week"), timezone, provider: "", work_type: "", project: "", model: "", group_by: "work_type", sort: "cost" })
      .then((summary) => {
        const text = workCost(summary.coding);
        if (!live) return;
        setCost(text ? { value: text.replace(/\s*priced so far/, ""), partial: text.includes("priced so far") } : { value: NONE, partial: false, note: "Nothing priced yet" });
      })
      .catch(() => { if (live) setCost({ value: NONE, partial: false, note: "Couldn’t load costs" }); });
    return () => { live = false; };
  }, [runCli]);
  return cost;
}

/** One of the four figures at the top: the figure, then its label, and a short note when it has no value. */
function Tile({ label, value, note }: { label: string; value: string; note?: string }) {
  return (
    <div data-slot="tile" className="flex flex-col rounded-xl border px-4 py-3.5">
      <b className="font-heading text-2xl font-semibold text-foreground tabular-nums">{value}</b>
      <span className="text-sm text-muted-foreground">{label}</span>
      {note && <span className="text-xs text-muted-foreground">{note}</span>}
    </div>
  );
}

/** A failed read inside a card: the error, then the retry for that read only. */
function RetryBody({ title, message, onRetry }: { title: string; message: string | null; onRetry: () => void }) {
  return (
    <CardBody>
      <PanelError title={title} message={message} onRetry={onRetry} />
    </CardBody>
  );
}

/** What stops Catalyst checking, ahead of everything else: an agent setup chose whose hooks are not
 *  running, or a protection failure. A pause has its own banner, with Resume. */
function problemOf(s: StatusDoc | null): { tone: "err" | "warn"; title: string; text: string } | null {
  if (!s) return null;
  const lost = s.tools.filter((tool) => tool.installed && tool.selected && !tool.governed);
  if (lost.length > 0) {
    const names = lost.map((tool) => toolName(tool.provider)).join(" and ");
    return { tone: "err", title: `Catalyst can’t see ${names}`, text: "Actions from it aren’t checked until this is fixed." };
  }
  if (s.protection_lifecycle === "paused") return null;
  const indicator = protectionIndicatorOf(s);
  if (!indicator) return null;
  // The title already says it needs attention, so the line under it is the reason alone.
  return { tone: indicator.tone === "error" ? "err" : "warn", title: "Catalyst needs attention", text: indicator.reason };
}

/** The agent the first chat opens: the first one Catalyst checks, else the first chosen, else Claude Code. */
function firstAgent(s: StatusDoc | null): string {
  return protectedProviders(s)[0] ?? s?.tools.find((tool) => tool.installed && tool.selected)?.provider ?? "claude-code";
}

/** Catalyst is paused: said at the top of Home, with the way back. Resume uses the pause control where this
 *  build has one, and otherwise opens Settings › General, where it lives. */
function PausedCallout() {
  const shell = useShell();
  const { platform, documents } = useApp();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const bridge = platform.protectionLifecycle;
  async function resume() {
    if (!bridge) { shell.openSettings("general"); return; }
    setBusy(true);
    setError(null);
    try {
      await bridge.change("resume");
      documents.reloadArgs(STATUS_SUMMARY_ARGS);
    } catch (err) {
      setError(String(err));
    } finally {
      setBusy(false);
    }
  }
  return (
    <Callout tone="warn" title="Catalyst is paused"
      action={<Button size="sm" variant="primary" disabled={busy} onClick={() => void resume()}>{busy && <Spinner />}Resume</Button>}>
      Agents aren’t being checked. Actions run without Catalyst until you resume.
      {error && <ErrorNote message={error} />}
    </Callout>
  );
}

/** Try your first chat: Open <agent>, then "Waiting for <agent>'s first action…" until the first session
 *  arrives (the session list is a live document, so the card leaves by itself). Where this build can't
 *  start an agent, Open goes to the Workspace. */
function FirstChat({ provider }: { provider: string }) {
  const shell = useShell();
  const { platform } = useApp();
  // Agents run in the Workspace: Open goes there with this agent chosen and the first prompt written.
  const support = useAgentSupport();
  function open(agent = provider) {
    if (shell.connectCodingTools) {
      shell.connectCodingTools();
      return;
    }
    if (agent === "claude-code" || agent === "codex" || agent === "muse") requestStart({ provider: agent, text: SUGGESTIONS[0]! });
    shell.navigate("sessions");
  }
  // Checked before you go: an agent the Workspace can't run says so here, with what to use instead.
  const blocked = shell.connectCodingTools ? undefined : support.blocked(provider);
  return (
    <Card label="See your first action">
      <CardBody className="flex items-start gap-4">
        <ToolLogo provider={provider} />
        <div className="flex min-w-0 flex-1 flex-col gap-2">
          <h2 className="font-heading text-base font-semibold text-foreground">See your first action</h2>
          <p className="text-sm">Open a new chat in the Workspace. The first prompt is written for you. Send it when you’re ready.</p>
          {!shell.connectCodingTools && support.liveUnavailable && platform.bundledSessions
            ? <OpenInTerminal provider={provider} size="sm" />
            : blocked
            ? <AgentNotSupported support={blocked} others={support.others(provider)} checking={support.checking} onUse={open} onCheck={support.check} />
            : <div><Button variant="primary" size="sm" disabled={support.checking} onClick={() => open()}>{support.checking && <Spinner />}Start a chat</Button></div>}
        </div>
      </CardBody>
    </Card>
  );
}

/** The latest action stopped today: Decide when it waits for an answer, else View. */
function LatestBlock({ entry, session, onOpenFinding }: { entry: TodayEntry; session: SessionListEntry | undefined; onOpenFinding?: (entry: TodayEntry) => void }) {
  const shell = useShell();
  const ask = entry.outcome === "needs_answer";
  const meta = [session && projectName(session.project_root), session && toolName(session.tool), clock(entry.ts)].filter(Boolean).join(" · ");
  const title = headlineOf(entry);
  const view = () => {
    if (onOpenFinding) onOpenFinding(entry);
    else if (entry.session_ref) shell.openSession(entry.session_ref, "timeline");
    else shell.navigate("activity");
  };
  return (
    <Card title="Latest block">
      <SettingRow
        className="items-center"
        icon={session ? <ToolLogo provider={session.tool} /> : undefined}
        title={<span className="block truncate">{title}</span>}
        description={<span className="block truncate">{meta}</span>}
        control={
          <>
            <Badge tone={ask ? "brand" : "err"}>{ask ? "Waiting for you" : "Blocked"}</Badge>
            {ask
              ? <Button variant="secondary" size="sm" aria-label={`Decide: ${title}`} onClick={() => shell.navigate("attention")}>Decide</Button>
              : <Button variant="secondary" size="sm" aria-label={`View: ${title}`} onClick={view}>View</Button>}
          </>
        }
      />
    </Card>
  );
}

/** The short result of the last Security Check. */
function scanShort(scan: ReturnType<typeof useScanController>): string {
  if (scan.status === "running") return "Checking…";
  const found = scan.summary?.counts.findings;
  if (found === undefined) return "Not run yet";
  if (found === 0) return "No issues flagged";
  return `${found.toLocaleString()} ${found === 1 ? "finding" : "findings"} to review`;
}

/** Agents: each connected agent with Checks on, Paused or Off, then the Security Check's result, or Run
 *  Security Check when none has run. */
function ProtectionCard({ status: s, sessions, error, onRetry }: { status: StatusDoc | null; sessions: SessionListEntry[] | null; error: string | null; onRetry: () => void }) {
  const shell = useShell();
  const scan = useScanController();
  const agents = s?.tools.filter((tool) => tool.governed || (tool.installed && tool.selected)) ?? [];
  const paused = s?.protection_lifecycle === "paused";
  const notRun = scan.status !== "running" && scan.summary?.counts.findings === undefined;
  return (
    <Card title="Agents" tour="overview-protection" right={<Button variant="link" size="sm" onClick={() => shell.navigate("protection")}>Show all</Button>}>
      {!s && !error && <CardBody><Loading label="Loading agents…" lines={2} /></CardBody>}
      {agents.map((tool) => {
        const state = toolState(tool, s?.protection_lifecycle);
        const seen = sessions?.some((entry) => entry.tool === tool.provider) ?? false;
        const sub = !tool.governed ? "Not connected" : paused ? "Paused" : seen ? "Checks on · first action seen" : "Waiting for first action";
        return (
          <SettingRow
            key={tool.provider}
            className="items-center"
            icon={<ToolLogo provider={tool.provider} />}
            title={<span className="block truncate">{toolName(tool.provider)}</span>}
            description={sub}
            control={<Badge tone={state.tone}>{state.label === "On" ? "Checks on" : state.label}</Badge>}
          />
        );
      })}
      {s && agents.length === 0 && <SettingRow className="items-center" title="No agent connected" description="Add one in Agents." />}
      {error && <RetryBody title="Couldn't load agents" message={error} onRetry={onRetry} />}
      <SettingRow
        className="items-center"
        title="Security Check"
        description={scanShort(scan)}
        control={notRun
          ? <Button variant="link" size="sm" onClick={() => { void scan.start(); shell.navigate("protection"); }}>Run Security Check</Button>
          : <Button variant="link" size="sm" onClick={() => shell.navigate("protection")}>See results</Button>}
      />
    </Card>
  );
}

/** Overview: the four figures, the actions waiting for an answer, then either the first chat (no
 *  history yet) or recent sessions, the latest block and protection. */
export default function Overview({ onOpenFinding }: { /** Opens a finding's detail, from Latest block's View. */ onOpenFinding?: (entry: TodayEntry) => void } = {}) {
  const shell = useShell();
  const status = useDocument(STATUS_SUMMARY_ARGS, isStatus);
  const attention = useDocument(["attention"], isAttention);
  const recent = useDocument(["session", "list"], isSessionList);
  const needsYou = useDocument(["session", "list", "--state", "needs-you"], isSessionList);
  const onTrack = useDocument(["session", "list", "--state", "on-track"], isSessionList);
  const today = useDocument(["today"], isToday);
  const weekCost = useWeekCost();
  // The default model as the CLI resolves it (the read Rules shares); setup saves none.
  const model = useDocument(shell.connectCodingTools ? null : ["lms", "status"], isCompilationModel);
  const noDefaultModel = model.doc !== null && !model.doc.compilation.provider;
  const s = status.doc;
  const waiting = attention.doc?.total_items ?? 0;
  const sessions = recent.doc?.sessions ?? null;
  const needsYouTotal = needsYou.doc?.page.total;
  const onTrackTotal = onTrack.doc?.page.total;
  const active = needsYouTotal !== undefined && onTrackTotal !== undefined ? (needsYouTotal + onTrackTotal).toLocaleString() : NONE;
  const problem = problemOf(s);
  const latest = today.doc?.blocked.reduce<TodayEntry | null>((last, entry) => (!last || Date.parse(entry.ts) > Date.parse(last.ts) ? entry : last), null) ?? null;
  const noHistory = sessions?.length === 0;

  return (
    <Window toolbar={<Toolbar title="Overview" page="overview" />}>
      <Page gap="lg">
        {status.error && <PanelError title="Couldn't load what Catalyst is checking" message={status.error} onRetry={status.reload} />}
        {s?.protection_lifecycle === "paused" && <PausedCallout />}
        {problem && (
          <Callout tone={problem.tone} title={problem.title}
            action={<Button size="sm" variant="primary" onClick={() => shell.navigate("protection")}>Fix it</Button>}>
            {problem.text}
          </Callout>
        )}
        {/* Day one has no figures worth showing: the tiles wait until there is a chat. */}
        {!noHistory && <div className={metricRow(4)} data-tour="overview-metrics">
          <Tile label="Active chats" value={active} />
          <Tile label="Blocked today" value={s ? s.counts.blocked_today.toLocaleString() : NONE} />
          <Tile label="Findings today" value={s ? s.counts.findings_today.toLocaleString() : NONE} />
          {/* "priced so far" sits in the label, so the figure stays on one line. */}
          <Tile label={weekCost?.partial ? "Cost this week (so far)" : "Cost this week"} value={weekCost?.value ?? NONE} note={weekCost?.note} />
        </div>}
        {waiting > 0 && (
          <Callout
            tone="warn"
            icon="bell"
            title={`${waiting.toLocaleString()} ${waiting === 1 ? "action needs you" : "actions need you"}`}
            action={<Button size="sm" variant="secondary" onClick={() => shell.navigate("attention")}>Review now</Button>}
          />
        )}
        {attention.error && <PanelError title="Couldn't load decisions" message={attention.error} onRetry={attention.reload} />}
        {noDefaultModel && (
          <Callout
            tone="warn"
            title="Choose a default model"
            action={<Button size="sm" variant="secondary" onClick={() => shell.openSettings("general")}>Choose…</Button>}
          >
            Catalyst needs a model to work out goals, check rules and summarize costs.
          </Callout>
        )}
        {!recent.doc && !recent.error && <Loading label="Loading chats…" lines={2} />}
        {noHistory && <FirstChat provider={firstAgent(s)} />}
        {Boolean(sessions?.length || recent.error) && (
          <div className="grid grid-cols-[minmax(0,3fr)_minmax(0,2fr)] items-start gap-5 @max-window-medium:grid-cols-1">
            <div className="flex min-w-0 flex-col gap-5">
              <Card title="Recent chats" tour="overview-sessions" right={<Button variant="link" size="sm" onClick={() => shell.navigate("sessions")}>Show all</Button>}>
                {sessions?.slice(0, 3).map((entry) => (
                  <SessionRow key={entry.session_ref} session={entry} onOpen={() => shell.openSession(entry.session_ref, undefined, entry)} />
                ))}
                {(recent.error || needsYou.error || onTrack.error) && (
                  <RetryBody title="Couldn’t load chats" message={recent.error ?? needsYou.error ?? onTrack.error}
                    onRetry={() => { if (recent.error) recent.reload(); if (needsYou.error) needsYou.reload(); if (onTrack.error) onTrack.reload(); }} />
                )}
              </Card>
              {latest && <LatestBlock entry={latest} session={sessions?.find((entry) => entry.session_ref === latest.session_ref)} onOpenFinding={onOpenFinding} />}
            </div>
            <ProtectionCard status={s} sessions={sessions} error={status.error} onRetry={status.reload} />
          </div>
        )}
        <PinnedFeatures />
      </Page>
    </Window>
  );
}

/** The features pinned in Help › Explore features, each with its way in; nothing when none are pinned. */
function PinnedFeatures() {
  const shell = useShell();
  const [pins, setPins] = useState(readPins);
  useEffect(() => {
    const update = () => setPins(readPins());
    window.addEventListener(PINS_CHANGED, update);
    return () => window.removeEventListener(PINS_CHANGED, update);
  }, []);
  const pinned = pins.map((id) => FEATURES.find((f) => f.id === id)).filter((f) => f !== undefined);
  if (!pinned.length) return null;
  return (
    <Card title="Pinned" label="Pinned features">
      {pinned.map((f) => (
        <SettingRow
          key={f.id}
          title={f.name}
          description={f.benefit}
          control={f.open && !f.kind ? <Button variant="secondary" size="sm" onClick={() => shell.navigate(f.open!)}>Open</Button> : undefined}
        />
      ))}
    </Card>
  );
}
