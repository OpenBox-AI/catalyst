import { type ReactNode, useState } from "react";
import { useApp, useCli, useDevice, useDocument } from "../app-context";
import {
  entries,
  isResourcesReview,
  isResourcesStatus,
  type ResourcesConfig,
  type ResourcesDecision,
  type ResourcesIncident,
  type ResourcesLease,
  type ResourcesResource,
  type ResourcesSession,
  type ResourcesStatus,
} from "../cli/resources-types";
import { Button, Hint, RowMenu, type RowAction } from "../ui/controls";
import { Note, Page } from "../ui/layout";
import { useMenuCommand } from "../ui/menu";
import { Badge, ConfirmDialog, ErrorNote, Loading, PanelError, Toggle, type Tone } from "../ui/parts";
import { Callout } from "../ui/callout";
import { SettingsBlock, SettingsItem, SettingsSection } from "./settings-rows";
import { Toolbar, Window } from "../ui/window";
import { ScrollList } from "../ui/disclosure";

/** The lane's status, read again every 10 seconds while the page is open. */
export const RESOURCES_STATUS_ARGS = ["resources", "status"];
/** Every pause and stop decision, marked or not. */
export const RESOURCES_REVIEW_ARGS = ["resources", "review", "--all"];
const POLL_MS = 10_000;
/** How many decisions the page lists; the rest stay in the lane's record. */
const DECISIONS_SHOWN = 12;

/** Memory in gigabytes, one decimal: "5.5 GB". */
export const gb = (mb: number) => `${(Math.max(0, mb) / 1024).toFixed(1)} GB`;

/** The lane's name for an agent, in the app's words. */
export function agentName(agent: string): string {
  const names: Record<string, string> = { claude: "Claude Code", "claude-code": "Claude Code", codex: "Codex", muse: "Muse Code", you: "You", gemini: "Gemini CLI", cursor: "Cursor" };
  return names[agent] ?? agent;
}

/** Whole minutes from `now` until `iso` (negative when it has passed). */
const minutesUntil = (iso: string, now: number) => Math.round((Date.parse(iso) - now) / 60_000);

/** "12 min ago", "in 5 min", "just now"; whole days from two days on. */
export function relative(iso: string, now: number): string {
  const m = minutesUntil(iso, now);
  if (Math.abs(m) < 1) return "just now";
  const hours = Math.round(Math.abs(m) / 60);
  const span = Math.abs(m) < 120 ? `${Math.abs(m)} min` : hours < 48 ? `${hours} h` : `${Math.round(hours / 24)} days`;
  return m > 0 ? `in ${span}` : `${span} ago`;
}

/** The kernel's memory pressure, as a badge. */
function pressure(level: number): { tone: Tone; label: string } {
  if (level === 4) return { tone: "err", label: "Critical" };
  if (level === 2) return { tone: "warn", label: "Warning" };
  if (level === 1) return { tone: "ok", label: "Normal" };
  return { tone: "gray", label: "Unknown" };
}

/** What happens to a resource next, as a badge: kept, paused, or a pause or stop on its way. */
export function resourceState(r: ResourcesResource, now: number): { tone: Tone; label: string } | null {
  if (r.pinned) return { tone: "ok", label: "Kept" };
  if (r.paused_at && !r.next_step) return { tone: "warn", label: "Paused" };
  if (r.next_step && r.next_at) {
    const verb = r.next_step === "stop" ? "stop" : "pause";
    const at = relative(r.next_at, now);
    const when = at === "just now" ? "now" : at;
    if (r.next_dry) return { tone: "gray", label: `Would ${verb} ${when}` };
    return { tone: "warn", label: `${r.paused_at ? "Paused · " : ""}${verb === "stop" ? "Stops" : "Pauses"} ${when}` };
  }
  if (r.paused_at) return { tone: "warn", label: "Paused" };
  return null;
}

/** A project's folder name, from a path. */
const folder = (path: string) => path.split("/").filter(Boolean).pop() ?? path;

const NO_COMMAND = "Catalyst has no command to start it with, so start it yourself.";

/** What a restored program starts without. Names only: Catalyst does not keep the values. */
function withoutNote(names: string[] = [], action = "Restore"): string {
  if (names.length === 0) return "";
  const more = names.length > 5 ? ` and ${names.length - 5} more` : "";
  return ` ${action} starts it without ${names.slice(0, 5).join(", ")}${more}. If it needs ${names.length === 1 ? "that" : "those"}, start it yourself.`;
}

interface Holding { session: ResourcesSession; leases: ResourcesLease[]; resources: ResourcesResource[] }

/** Each live session with the leases it holds and what those leases or the session started; the
 *  resources nobody holds are left over. */
export function holdings(st: ResourcesStatus): { held: Holding[]; unheld: ResourcesResource[] } {
  const leases = entries(st.leases);
  const resources = entries(st.resources);
  const placed = new Set<string>();
  const held = entries(st.sessions)
    .filter((s) => !s.ended_at)
    .sort((a, b) => b.footprint_mb - a.footprint_mb)
    .map((session) => {
      const own = leases.filter((l) => l.session === session.id);
      const ids = new Set(own.flatMap((l) => l.resources ?? []));
      const leaseIds = new Set(own.map((l) => l.id));
      const mine = resources.filter((r) => !placed.has(r.id) && (ids.has(r.id) || (r.lease_id !== undefined && leaseIds.has(r.lease_id)) || r.started_by === session.id));
      mine.forEach((r) => placed.add(r.id));
      return { session, leases: own, resources: mine };
    });
  const unheld = resources.filter((r) => !placed.has(r.id)).sort((a, b) => b.mem_mb - a.mem_mb);
  return { held, unheld };
}

type Ask = { title: string; body: ReactNode; confirm: string; destructive?: boolean; args: string[] };

/**
 * Memory for the agent sessions on this Mac, from the resource lane: how much is free, whether OpenBox
 * only reports (dry run) or also pauses and stops (auto-stop), what waits for an answer, who holds what,
 * what was stopped, and the decisions to mark right or wrong. Every action is one allow-listed
 * `openbox resources` verb; the page reads the lane again after each.
 */
/** What a failed status read says: the CLI's own text is not written for people. */
const LOAD_ERROR = "Catalyst couldn’t read this right now. Try again.";

export default function Resources({ embedded = false }: { /** Shown as Settings › Resources: the body only, without a window of its own. */ embedded?: boolean }) {
  const { resourcesUnavailable } = useApp().platform.strings;
  const status = useDocument(RESOURCES_STATUS_ARGS, isResourcesStatus, undefined, POLL_MS);
  const review = useDocument(resourcesUnavailable === null ? RESOURCES_REVIEW_ARGS : null, isResourcesReview);
  const cli = useCli();
  const [ask, setAsk] = useState<Ask | null>(null);
  const reload = () => { status.reload(); review.reload(); };
  useMenuCommand("refresh", reload);

  const act = async (args: string[]) => {
    const out = await cli.run(args);
    reload();
    return out !== null && out.kind !== "error";
  };
  const confirmThen = (next: Ask) => setAsk(next);

  const now = Date.now();
  const st = status.doc;
  const notRunning = !st && status.error !== null && /not running/i.test(status.error);

  const body = (
    <div className="flex flex-col gap-7" aria-busy={status.loading || cli.busy}>
      <ErrorNote message={cli.error} />
      {notRunning && (
        <Callout tone="neutral" title={resourcesUnavailable === null ? "Resource management isn’t running" : "Runaway protection isn’t running"}>
          It’s set up with Catalyst. Open Protection › Diagnostics to fix it, then come back.
        </Callout>
      )}
      {!st && !notRunning && status.error && <PanelError message={LOAD_ERROR} onRetry={reload} />}
      {!st && !status.error && <Loading label="Loading resources…" />}
      {st && <Body st={st} now={now} review={review.doc} reviewError={review.error} busy={cli.busy} act={act} confirmThen={confirmThen} />}
    </div>
  );
  const dialog = ask && (
    <ConfirmDialog title={ask.title} confirmLabel={ask.confirm} destructive={ask.destructive} busy={cli.busy}
      onCancel={() => setAsk(null)}
      onConfirm={() => { void act(ask.args).then(() => setAsk(null)); }}>
      {ask.body}
    </ConfirmDialog>
  );
  if (embedded) return <>{body}{dialog}</>;
  return (
    <Window toolbar={<Toolbar title="Resources" page="resources" />}>
      <Page>{body}</Page>
      {dialog}
    </Window>
  );
}

function Body({ st, now, review, reviewError, busy, act, confirmThen }: {
  st: ResourcesStatus; now: number; review: { decisions: ResourcesDecision[] | null; reviewed: number; wrong: number; false_rate: number } | null; reviewError: string | null;
  busy: boolean; act: (args: string[]) => Promise<boolean>; confirmThen: (a: Ask) => void;
}) {
  const { mem } = st;
  const device = useDevice();
  const { resourcesUnavailable } = useApp().platform.strings;
  const press = pressure(mem.pressure_level);
  const { held, unheld } = holdings(st);
  const approvals = entries(st.approvals).filter((a) => a.state === "pending" && !a.vault && Date.parse(a.expires) > now);
  const leaks = (st.leaks ?? []).filter((l) => !l.dismissed);
  const waiters = st.waiters ?? [];
  const stopped = [...(st.stopped ?? [])].reverse().slice(0, 5);
  const autoStop = !st.config.dry_run;

  const stop = (r: ResourcesResource) => confirmThen({
    title: `Stop ${r.name}?`, confirm: "Stop", destructive: true, args: ["resources", "stop", r.id],
    body: <p>It frees about {gb(r.mem_mb)}. {r.restart_blocked && (r.kind === "server" || r.kind === "leftover-process") ? NO_COMMAND : `You can restore it from Recently stopped on this page.${withoutNote(r.restart_without)}`}</p>,
  });
  const resourceActions = (r: ResourcesResource): RowAction[] => [
    ...(r.paused_at ? [{ label: "Resume", onSelect: () => void act(["resources", "resume", r.id]) }] : []),
    r.pinned
      ? { label: "Stop keeping", description: "Catalyst may pause or stop it again", onSelect: () => void act(["resources", "unpin", r.id]) }
      : { label: "Keep", description: "Catalyst never pauses or stops it", onSelect: () => void act(["resources", "pin", r.id]) },
  ];
  const resourceRow = (r: ResourcesResource, who: string, extra?: ReactNode) => {
    const state = resourceState(r, now);
    return (
      <SettingsItem key={r.id} data-tour="resources-resource"
        title={<span className="flex flex-wrap items-center gap-2">{r.name}{state && <Badge tone={state.tone}>{state.label}</Badge>}</span>}
        description={[who, r.detail].filter(Boolean).join(" · ")}
        control={<>
          <span className="font-mono text-foreground tabular-nums">{gb(r.mem_mb)}</span>
          <Button size="sm" variant="secondary" disabled={busy} onClick={() => stop(r)}>Stop</Button>
          <RowMenu label={`Actions for ${r.name}`} items={resourceActions(r)} />
        </>}>
        {extra && <div className="text-xs text-muted-foreground">{extra}</div>}
      </SettingsItem>
    );
  };
  const sessionLabel = (session: ResourcesSession) => `${session.repo || folder(session.cwd)}${session.branch ? ` · ${session.branch}` : ""} · started by ${agentName(session.agent)}${session.priority === 1 ? " · urgent" : ""}`;
  const rows = [
    ...held.flatMap(({ session, leases, resources }) => [
      ...leases.map((l) => (
        <SettingsItem key={l.id} data-tour="resources-lease" title={`${l.kind} · ${l.mem_gb.toFixed(1)} GB reserved`} description={`${l.purpose} · ${sessionLabel(session)}`}
          control={<Button size="sm" variant="secondary" disabled={busy} onClick={() => void act(["resources", "release", l.id])}>Free up</Button>} />
      )),
      ...[...resources].sort((a, b) => b.mem_mb - a.mem_mb).map((r) => resourceRow(r, sessionLabel(session))),
    ]),
    ...unheld.map((r) => resourceRow(r, "Not used by any chat", r.owner_gone_at
      ? `Left behind by a chat that ended ${relative(r.owner_gone_at, now)}.`
      : r.ask_only ? "Catalyst only asks about this; it never pauses or stops it." : r.orphan_since ? `Running unused since ${relative(r.orphan_since, now)}.` : null)),
  ];

  return (
    <>
      {st.hot_since && <Note>Your {device} is under heavy load. New builds wait and busy agents slow down until it recovers.</Note>}
      {st.fail_open && <Note>Catalyst is letting everything through for now: {st.fail_open}.</Note>}

      {(approvals.length > 0 || leaks.length > 0 || waiters.length > 0) && (
        <SettingsSection title="Needs you" data-tour="resources-approvals">
          {approvals.map((a) => (
            <SettingsItem key={a.id} title={a.what} description={`Asked from ${a.from || "a terminal"} ${relative(a.created, now)}. If that wasn’t you, deny it.`}
              control={<>
                <Button size="sm" variant="secondary" disabled={busy} onClick={() => void act(["resources", "deny", a.id])}>Deny</Button>
                <Button size="sm" variant="primary" disabled={busy} onClick={() => void act(["resources", "approve", a.id])}>Approve</Button>
              </>} />
          ))}
          {leaks.map((l) => (
            <SettingsItem key={l.id} title={`${l.name} keeps growing`} description={`${gb(l.start_mb)} → ${gb(l.now_mb)} since ${relative(l.since, now)}, about ${gb(l.rate_mb_per_hour)} an hour.${l.action === "restart" ? withoutNote(entries(st.resources).find((r) => r.id === l.resource)?.restart_without, "Restart") : ""}`}
              control={<>
                <Button size="sm" variant="secondary" disabled={busy} onClick={() => void act(["resources", "leak", "dismiss", l.id])}>Leave it</Button>
                <Button size="sm" variant="primary" disabled={busy} onClick={() => void act(["resources", "leak", "accept", l.id])}>{l.action === "restart" ? "Restart" : "Stop"}</Button>
              </>} />
          ))}
          {waiters.map((w) => (
            <SettingsItem key={`${w.session}-${w.kind}`} title={`${agentName(w.agent ?? "")} is waiting for ${gb(w.need_mb)}`} description={`${w.purpose || w.kind} · waiting since ${relative(w.since, now)}. It starts when the memory is there.`} />
          ))}
        </SettingsSection>
      )}

      {st.config.runaway_stop !== undefined && (
        <Runaways config={st.config} incidents={st.incidents ?? []} now={now} busy={busy} act={act} confirmThen={confirmThen} />
      )}

      {resourcesUnavailable !== null ? <Note>{resourcesUnavailable}</Note> : <>
      <SettingsSection title="What’s using memory" data-tour="resources-holders"
        right={<>{press.tone === "warn" || press.tone === "err" ? <Badge tone={press.tone} dot>{press.label}</Badge> : null}<span data-tour="resources-memory">{gb(mem.available_mb)} free</span></>}>
        {rows.length === 0 && <SettingsBlock>No agent processes are running.</SettingsBlock>}
        {rows.length > 0 && <ScrollList label="Chats and what they’re using">{rows}</ScrollList>}
      </SettingsSection>

      {stopped.length > 0 && (
        <SettingsSection title="Recently stopped" right={`${gb(st.freed_today_mb)} freed today`}>
          {stopped.map((s) => (
            <SettingsItem key={`${s.resource.id}-${s.stopped_at}`} title={s.resource.name}
              description={`Stopped ${relative(s.stopped_at, now)}${s.by === "openbox" ? " by Catalyst" : ""}: ${s.why}. Freed ${gb(s.freed_mb)}.${s.resource.restart_blocked ? ` ${NO_COMMAND}` : withoutNote(s.resource.restart_without)}`}
              control={<>
                <Badge>Stopped</Badge>
                {!s.resource.restart_blocked && <Button size="sm" variant="secondary" disabled={busy} onClick={() => void act(["resources", "restore", s.resource.id])}>Restore</Button>}
              </>} />
          ))}
        </SettingsSection>
      )}

      <Decisions review={review} error={reviewError} now={now} busy={busy} act={act} />

      <SettingsSection title="Auto-stop" data-tour="resources-mode" right={<Badge tone={autoStop ? "ok" : "gray"} dot>{autoStop ? "Auto-stop" : "Practice mode"}</Badge>}>
        <SettingsItem title="Auto-stop"
          description={autoStop
            ? "Catalyst pauses, then stops, programs nothing is using, to free memory for your agents."
            : "Practice mode: Catalyst shows what it would pause or stop, without doing it. Mark its choices; when they look right, turn on auto-stop."}
          control={<Toggle label="Auto-stop" on={autoStop} disabled={busy} onChange={(on) => {
            if (!on) { void act(["resources", "config", "--dry-run", "true"]); return; }
            confirmThen({
              title: "Turn on auto-stop?", confirm: "Turn on", args: ["resources", "config", "--dry-run", "false"],
              body: <>
                <p>Catalyst will pause anything unused after a short wait, and stop it if it stays unused. Anything stopped can be restored.</p>
                <p>Things you start yourself, apps and virtual machines are only ever asked about.</p>
              </>,
            });
          }} />} />
        {(st.trust_levels ?? []).map((t) => (
          <SettingsItem key={t.category} title={t.title} description={t.evidence} control={<Badge tone={t.on ? "ok" : "gray"}>{t.on ? "On" : "Reports only"}</Badge>}>
            {t.blocked && !t.on && <div className="text-xs text-muted-foreground">To turn this on, {t.blocked}.</div>}
          </SettingsItem>
        ))}
      </SettingsSection>
      </>}
    </>
  );
}

const INCIDENT_STATE: Record<string, { tone: Tone; label: string }> = {
  waiting: { tone: "warn", label: "Waiting for fix" },
  trial: { tone: "brand", label: "Trial allowed" },
  needs_you: { tone: "err", label: "Needs you" },
  allowed: { tone: "brand", label: "One run allowed" },
  blocked: { tone: "gray", label: "Kept blocked" },
  resolved: { tone: "ok", label: "Resolved" },
};

/** When a command was last stopped, as far as the record says: an answer or a fix also moves `updated`. */
const stoppedAt = (i: ResourcesIncident) => (i.state === "needs_you" ? i.updated : i.created);

function stoppedWhen(i: ResourcesIncident, now: number): string {
  const when = relative(stoppedAt(i), now);
  if (i.times < 2) return `stopped ${when}`;
  return `stopped ${i.times === 2 ? "twice" : `${i.times} times`}, ${i.state === "needs_you" ? "last" : "first"} ${when}`;
}

/** The most it used before it was stopped, in plain words. */
function peakOf(i: ResourcesIncident): string {
  if (i.why === "memory") return `Reached ${gb(i.peak_mb)} of memory.`;
  if (i.why === "disk") return `Wrote ${gb((i.wrote_b ?? 0) / 2 ** 20)}, with ${gb((i.free_b ?? 0) / 2 ** 20)} of disk space left.`;
  const copies = i.program && i.copies > 1 ? `, ${i.copies >= i.peak ? "all" : i.copies} of them ${i.program}` : "";
  return `Reached ${i.peak} processes${copies}.`;
}

/** What happens next, where the state alone does not say it. */
function incidentNext(i: ResourcesIncident, config: ResourcesConfig): string | null {
  const twice = config.run_processes ? `up to ${2 * config.run_processes} processes, twice the usual number` : "up to twice the usual number of processes";
  if (i.state === "waiting") {
    const unfixed = i.unresolved ? "The agent ended its turn without fixing it." : "";
    const mayRun = config.runaway_stop ? `If the cause lies outside the project, you can allow one run of ${twice}.` : "";
    return [unfixed, mayRun].filter(Boolean).join(" ") || null;
  }
  if (!config.runaway_stop) return null; // nothing is held back or limited while it is off
  switch (i.state) {
    case "trial": return config.trial_processes ? `The code changed, so it may run once with up to ${config.trial_processes} processes.` : "The code changed, so it may run once.";
    case "needs_you":
    case "blocked": return `If you allow one run, it may start ${twice}, and Catalyst won’t stop it for using too much memory or disk.`;
    case "allowed": return `It may start ${twice}.`;
    default: return null;
  }
}

/** The switch for stopping runaway commands, and each one that was stopped: what needs an answer first,
 *  then the newest. */
function Runaways({ config, incidents, now, busy, act, confirmThen }: {
  config: ResourcesConfig; incidents: ResourcesIncident[]; now: number; busy: boolean; act: (args: string[]) => Promise<boolean>; confirmThen: (a: Ask) => void;
}) {
  const on = config.runaway_stop === true;
  const listed = [...incidents].sort((a, b) => Number(b.state === "needs_you") - Number(a.state === "needs_you") || Date.parse(stoppedAt(b)) - Date.parse(stoppedAt(a)));
  const held = listed.some((i) => i.state !== "resolved");
  return (
    <SettingsSection title="Runaway protection" data-tour="resources-runaway">
      <SettingsItem title="Stop runaway commands"
        description={on
          ? "Catalyst stops an agent’s command that keeps starting copies of itself, or fills up memory or disk, and asks the agent to fix it."
          : `Off. Nothing stops an agent’s command that keeps starting copies of itself, or fills up memory or disk.${held ? " The commands below can run again until you turn it on." : ""}`}
        control={<Toggle label="Runaway protection" on={on} disabled={busy} onChange={(next) => {
          if (next) { void act(["resources", "config", "--runaway-stop=true"]); return; }
          confirmThen({
            title: "Turn off runaway protection?", confirm: "Turn off", args: ["resources", "config", "--runaway-stop=false"],
            body: <p>Catalyst will no longer stop a program that keeps starting copies of itself, or fills up memory or disk. It could freeze your computer.</p>,
          });
        }} />} />
      {listed.length === 0 && <SettingsBlock>Nothing has been stopped.</SettingsBlock>}
      {listed.length > 0 && (
        <ScrollList label="Stopped commands" className="@container">
          {listed.map((i) => {
            const state = INCIDENT_STATE[i.state] ?? { tone: "gray" as const, label: "Stopped" };
            const next = incidentNext(i, config);
            const answer = (verb: "allow" | "block") => void act(["resources", "incident", i.id, verb]);
            return (
              <SettingsItem key={i.id} data-tour="resources-incident" className="@max-2xl:flex-col @max-2xl:items-stretch"
                title={<span className="flex flex-wrap items-center gap-2"><span className="min-w-0 wrap-anywhere">{i.command}</span><Badge tone={state.tone}>{state.label}</Badge></span>}
                description={<>{agentName(i.agent)} · <Hint text={i.project}><span tabIndex={0} className="rounded-sm focus-visible:outline-2 focus-visible:outline-ring">{folder(i.project)}</span></Hint> · {stoppedWhen(i, now)}</>}
                control={on && (i.state === "needs_you" || i.state === "blocked" || i.state === "waiting") && <>
                  {i.state === "needs_you" && <Button size="sm" variant="secondary" disabled={busy} aria-label={`Keep blocked: ${i.command}`} onClick={() => answer("block")}>Keep blocked</Button>}
                  <Button size="sm" variant="secondary" disabled={busy} aria-label={`Allow one run: ${i.command}`} onClick={() => answer("allow")}>Allow one run</Button>
                </>}>
                <div className="text-sm wrap-anywhere text-muted-foreground">{[peakOf(i), i.left && "Some of its processes are still running.", next].filter(Boolean).join(" ")}</div>
              </SettingsItem>
            );
          })}
        </ScrollList>
      )}
    </SettingsSection>
  );
}

function Decisions({ review, error, now, busy, act }: {
  review: { decisions: ResourcesDecision[] | null; reviewed: number; wrong: number; false_rate: number } | null; error: string | null; now: number; busy: boolean; act: (args: string[]) => Promise<boolean>;
}) {
  const decisions = [...(review?.decisions ?? [])].sort((a, b) => Number(Boolean(a.verdict)) - Number(Boolean(b.verdict)) || Date.parse(b.time) - Date.parse(a.time)).slice(0, DECISIONS_SHOWN);
  const sub = !review ? undefined : review.false_rate < 0 ? "None marked yet" : `${review.wrong} of ${review.reviewed} marked wrong`;
  return (
    <SettingsSection title="Decisions" right={sub} data-tour="resources-decisions">
      {error && <SettingsBlock><ErrorNote message={error} /></SettingsBlock>}
      {!review && !error && <SettingsBlock><Loading label="Loading decisions…" lines={2} /></SettingsBlock>}
      {review && decisions.length === 0 && <SettingsBlock>When Catalyst pauses or stops something, or would in practice mode, it shows up here for you to mark.</SettingsBlock>}
      {decisions.map((d) => {
        const verb = d.action === "stop" ? "Stopped" : d.action === "pause" ? "Paused" : "Freed";
        const title = `${d.dry_run ? `Would have ${verb.toLowerCase()}` : verb} ${d.name || d.resource}`;
        return (
          <SettingsItem key={d.id} data-tour="resources-decision" title={title} description={`${d.why} · ${gb(d.mem_mb)} · ${relative(d.time, now)}`}
            control={d.verdict
              ? <Badge tone={d.verdict === "right" ? "ok" : "warn"}>{d.verdict === "right" ? "Marked right" : "Marked wrong"}</Badge>
              : <>
                <Button size="sm" variant="secondary" disabled={busy} onClick={() => void act(["resources", "review", "mark", d.id, "wrong"])}>Wrong</Button>
                <Button size="sm" variant="secondary" disabled={busy} onClick={() => void act(["resources", "review", "mark", d.id, "right"])}>Right</Button>
              </>}>
            {d.note && <div className="text-xs text-muted-foreground">Your note: {d.note}</div>}
          </SettingsItem>
        );
      })}
    </SettingsSection>
  );
}
