import { type ReactNode, useState } from "react";
import { useApp, useCli, useDevice, useDocument } from "../app-context";
import {
  entries,
  isResourcesReview,
  isResourcesStatus,
  type ResourcesDecision,
  type ResourcesLease,
  type ResourcesResource,
  type ResourcesSession,
  type ResourcesStatus,
} from "../cli/resources-types";
import { Button, RowMenu, type RowAction } from "../ui/controls";
import { ListRow, Note, Page, metricRow } from "../ui/layout";
import { useMenuCommand } from "../ui/menu";
import { Badge, Card, ConfirmDialog, EmptyState, ErrorNote, Loading, Metric, PanelError, Toggle, type Tone } from "../ui/parts";
import { Toolbar, Window } from "../ui/window";
import { PlanBadge } from "../ui/plan";
import { RowGroup, ScrollList } from "../ui/disclosure";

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

/** "12 min ago", "in 5 min", "just now". */
export function relative(iso: string, now: number): string {
  const m = minutesUntil(iso, now);
  if (Math.abs(m) < 1) return "just now";
  const span = Math.abs(m) < 120 ? `${Math.abs(m)} min` : `${Math.round(Math.abs(m) / 60)} h`;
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

/** The page's views: what is happening now, what OpenBox did, and how far it may go. */
export type ResourcesTab = "now" | "history" | "settings";
const TABS: [ResourcesTab, string][] = [["now", "Now"], ["history", "History"], ["settings", "Settings"]];

type Ask = { title: string; body: ReactNode; confirm: string; destructive?: boolean; args: string[] };

/**
 * Memory for the agent sessions on this Mac, from the resource lane: how much is free, whether OpenBox
 * only reports (dry run) or also pauses and stops (auto-stop), what waits for an answer, who holds what,
 * what was stopped, and the decisions to mark right or wrong. Every action is one allow-listed
 * `openbox resources` verb; the page reads the lane again after each.
 */
export default function Resources() {
  const { device, resourcesUnavailable } = useApp().platform.strings;
  const status = useDocument(RESOURCES_STATUS_ARGS, isResourcesStatus, undefined, POLL_MS);
  const review = useDocument(RESOURCES_REVIEW_ARGS, isResourcesReview);
  const cli = useCli();
  const [ask, setAsk] = useState<Ask | null>(null);
  const [tab, setTab] = useState<ResourcesTab>("now");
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

  return (
    <Window toolbar={<Toolbar title="Resources" page="resources" views={{ label: "Resources view", tabs: TABS, current: tab, onChange: setTab, idPrefix: "resources", tour: "resources-tabs" }}><PlanBadge plan="free" />{st && <Badge tone={st.config.dry_run ? "gray" : "ok"} dot>{st.config.dry_run ? "Dry Run" : "Auto-Stop"}</Badge>}</Toolbar>}>
      <Page gap="lg" aria-busy={status.loading || cli.busy}>
        <ErrorNote message={cli.error} />
        {notRunning && (
          <Card>
            <EmptyState title="Resource management isn't running">
              {resourcesUnavailable ?? `OpenBox installs it with protection. Open Protection → Diagnostics to check this ${device}, then come back.`}
            </EmptyState>
          </Card>
        )}
        {!st && !notRunning && status.error && <PanelError message={status.error} onRetry={reload} />}
        {!st && !status.error && <Loading label="Loading resources…" />}
        {st && <Body tab={tab} st={st} now={now} review={review.doc} reviewError={review.error} busy={cli.busy} act={act} confirmThen={confirmThen} />}
      </Page>
      {ask && (
        <ConfirmDialog title={ask.title} confirmLabel={ask.confirm} destructive={ask.destructive} busy={cli.busy}
          onCancel={() => setAsk(null)}
          onConfirm={() => { void act(ask.args).then(() => setAsk(null)); }}>
          {ask.body}
        </ConfirmDialog>
      )}
    </Window>
  );
}

function Body({ tab, st, now, review, reviewError, busy, act, confirmThen }: {
  tab: ResourcesTab; st: ResourcesStatus; now: number; review: { decisions: ResourcesDecision[] | null; reviewed: number; wrong: number; false_rate: number } | null; reviewError: string | null;
  busy: boolean; act: (args: string[]) => Promise<boolean>; confirmThen: (a: Ask) => void;
}) {
  const { mem } = st;
  const device = useDevice();
  const used = Math.max(0, mem.total_mb - mem.available_mb);
  const usedPercent = mem.total_mb > 0 ? Math.round((100 * used) / mem.total_mb) : 0;
  const press = pressure(mem.pressure_level);
  const { held, unheld } = holdings(st);
  const approvals = entries(st.approvals).filter((a) => a.state === "pending" && !a.vault && Date.parse(a.expires) > now);
  const leaks = (st.leaks ?? []).filter((l) => !l.dismissed);
  const waiters = st.waiters ?? [];
  const stopped = [...(st.stopped ?? [])].reverse().slice(0, 5);
  const autoStop = !st.config.dry_run;

  const resourceActions = (r: ResourcesResource): RowAction[] => [
    ...(r.paused_at ? [{ label: "Resume", onSelect: () => void act(["resources", "resume", r.id]) }] : []),
    r.pinned
      ? { label: "Stop Keeping", description: "OpenBox may pause or stop it again", onSelect: () => void act(["resources", "unpin", r.id]) }
      : { label: "Keep", description: "OpenBox never pauses or stops it", onSelect: () => void act(["resources", "pin", r.id]) },
    "-",
    {
      label: "Stop…", destructive: true, onSelect: () => confirmThen({
        title: `Stop ${r.name}?`, confirm: "Stop", destructive: true, args: ["resources", "stop", r.id],
        body: <p>It gives back about {gb(r.mem_mb)}. You can restore it from Recently Stopped on this page.</p>,
      }),
    },
  ];
  const resourceRow = (r: ResourcesResource, extra?: ReactNode) => {
    const state = resourceState(r, now);
    return (
      <ListRow key={r.id} data-tour="resources-resource" mark={r.paused_at ? "‖" : "•"} tone={r.paused_at ? "warn" : r.pinned ? "ok" : "info"}
        title={<span className="flex flex-wrap items-center gap-2">{r.name}{state && <Badge tone={state.tone}>{state.label}</Badge>}</span>}
        actions={<><span className="text-sm text-muted-foreground tabular-nums">{gb(r.mem_mb)}</span><RowMenu label={`Actions for ${r.name}`} items={resourceActions(r)} /></>}>
        <span>{r.detail}</span>
        {extra}
      </ListRow>
    );
  };

  const panel = (key: ResourcesTab) => ({ role: "tabpanel", id: `resources-panel-${key}`, "aria-labelledby": `resources-tab-${key}`, className: "flex flex-col gap-6" });
  // Each session's leases, then what it holds, largest first.
  const holderRows = (leases: ResourcesLease[], resources: ResourcesResource[]) => [
    ...leases.map((l) => (
      <ListRow key={l.id} data-tour="resources-lease" mark="◆" tone="ok" title={`${l.kind} · ${l.mem_gb.toFixed(1)} GB promised`}
        actions={<Button size="sm" variant="secondary" disabled={busy} onClick={() => void act(["resources", "release", l.id])}>Release</Button>}>
        <span>{l.purpose}</span>
      </ListRow>
    )),
    ...[...resources].sort((a, b) => b.mem_mb - a.mem_mb).map((r) => resourceRow(r)),
  ];

  if (tab === "history") {
    return (
      <div {...panel("history")}>
        {stopped.length > 0 && (
          <Card title="Recently Stopped" label="Recently Stopped">
            {stopped.map((s) => (
              <ListRow key={`${s.resource.id}-${s.stopped_at}`} mark="■" tone="info" title={s.resource.name}
                actions={<Button size="sm" variant="secondary" disabled={busy} onClick={() => void act(["resources", "restore", s.resource.id])}>Restore</Button>}>
                <span>Stopped {relative(s.stopped_at, now)}{s.by === "openbox" ? " by OpenBox" : ""}: {s.why}. Gave back {gb(s.freed_mb)}.</span>
              </ListRow>
            ))}
          </Card>
        )}

        <Decisions review={review} error={reviewError} now={now} busy={busy} act={act} />
      </div>
    );
  }
  if (tab === "settings") {
    return (
      <div {...panel("settings")}>
        <Card title="Auto-stop" tour="resources-mode"
          right={<Toggle label="Auto-stop" on={autoStop} disabled={busy} onChange={(on) => {
            if (!on) { void act(["resources", "config", "--dry-run", "true"]); return; }
            confirmThen({
              title: "Turn On Auto-Stop?", confirm: "Turn On", args: ["resources", "config", "--dry-run", "false"],
              body: <>
                <p>OpenBox will pause what nobody holds once its grace time passes, and stop it if it stays unused. Anything stopped can be restored.</p>
                <p>Things you start yourself, apps and virtual machines are only ever asked about.</p>
              </>,
            });
          }} />}>
          <p className="px-6 py-4 text-sm text-secondary-foreground">
            {autoStop
              ? "OpenBox pauses and stops what nobody holds to make room for your agents."
              : "Dry run: OpenBox reports what it would pause or stop, and changes nothing. Mark its decisions below; when they look right, turn on auto-stop."}
          </p>
          {(st.trust_levels ?? []).map((t) => (
            <ListRow key={t.category} mark={t.on ? "✓" : "–"} tone={t.on ? "ok" : "info"} title={t.title}
              actions={<Badge tone={t.on ? "ok" : "gray"}>{t.on ? "On" : "Reports Only"}</Badge>}>
              <span>{t.evidence}</span>
              {t.blocked && !t.on && <span>To turn this on, {t.blocked}.</span>}
            </ListRow>
          ))}
        </Card>

      </div>
    );
  }
  return (
    <div {...panel("now")}>
      <Card title="Memory" tour="resources-memory" right={<Badge tone={press.tone} dot>{press.label}</Badge>}>
        <div className="flex flex-col gap-4 px-6 py-5">
          <div className="flex flex-col gap-1.5">
            <div role="meter" aria-label="Memory in use" aria-valuemin={0} aria-valuemax={100} aria-valuenow={usedPercent} aria-valuetext={`${gb(used)} of ${gb(mem.total_mb)} in use`}
              className="h-2.5 w-full overflow-hidden rounded-full bg-muted">
              <div className={`h-full rounded-full ${press.tone === "err" ? "bg-badge-error-fg" : press.tone === "warn" ? "bg-badge-warning-fg" : "bg-primary"}`} style={{ width: `${usedPercent}%` }} />
            </div>
            <p className="text-xs text-muted-foreground">{gb(used)} of {gb(mem.total_mb)} in use{mem.swap_used_mb > 0 ? ` · ${gb(mem.swap_used_mb)} swapped` : ""}</p>
          </div>
          <div className={metricRow(3)}>
            <Metric variant="inline" label="Free now" value={gb(mem.available_mb)} />
            <Metric variant="inline" label="Can promise" value={gb(st.headroom_mb)} caption={`${st.config.headroom_gb} GB always kept free`} />
            <Metric variant="inline" label="Freed today" value={gb(st.freed_today_mb)} caption={`${gb(st.freed_week_mb)} this week`} />
          </div>
          {st.hot_since && <Note>This {device} has been running hot since {new Date(st.hot_since).toLocaleTimeString([], { hour: "numeric", minute: "2-digit" })}. Builds wait and busy agents are asked to ease off until it cools.</Note>}
          {st.fail_open && <Note>OpenBox is letting everything through for now: {st.fail_open}.</Note>}
        </div>
      </Card>

      {(approvals.length > 0 || leaks.length > 0 || waiters.length > 0) && (
        <Card title="Needs You" tour="resources-approvals" label="Needs You">
          {approvals.map((a) => (
            <ListRow key={a.id} mark="?" tone="warn" title={a.what}
              actions={<>
                <Button size="sm" variant="secondary" disabled={busy} onClick={() => void act(["resources", "deny", a.id])}>Deny</Button>
                <Button size="sm" variant="primary" disabled={busy} onClick={() => void act(["resources", "approve", a.id])}>Approve</Button>
              </>}>
              <span>Asked from {a.from || "a terminal"} {relative(a.created, now)}. If that wasn't you, deny it.</span>
            </ListRow>
          ))}
          {leaks.map((l) => (
            <ListRow key={l.id} mark="↑" tone="warn" title={`${l.name} keeps growing`}
              actions={<>
                <Button size="sm" variant="secondary" disabled={busy} onClick={() => void act(["resources", "leak", "dismiss", l.id])}>Leave It</Button>
                <Button size="sm" variant="primary" disabled={busy} onClick={() => void act(["resources", "leak", "accept", l.id])}>{l.action === "restart" ? "Restart" : "Stop"}</Button>
              </>}>
              <span>{gb(l.start_mb)} → {gb(l.now_mb)} since {relative(l.since, now)}, about {gb(l.rate_mb_per_hour)} an hour.</span>
            </ListRow>
          ))}
          {waiters.map((w) => (
            <ListRow key={`${w.session}-${w.kind}`} mark="…" tone="info" title={`${agentName(w.agent ?? "")} is waiting for ${gb(w.need_mb)}`}>
              <span>{w.purpose || w.kind} · waiting since {relative(w.since, now)}. It starts when the memory is there.</span>
            </ListRow>
          ))}
        </Card>
      )}

      <Card title="Who Holds What" tour="resources-holders" label="Who Holds What"
        sub={held.length + unheld.length > 0 ? `${held.length} ${held.length === 1 ? "session" : "sessions"}${unheld.length > 0 ? ` · ${unheld.length} held by no session` : ""}` : undefined}>
        {held.length === 0 && unheld.length === 0 && <EmptyState title="Nothing heavy is running">Builds, clusters, simulators and dev servers your agents start show up here.</EmptyState>}
        {(held.length > 0 || unheld.length > 0) && (
          <ScrollList label="Sessions and what they hold">
            {held.map(({ session, leases, resources }) => (
              <RowGroup key={session.id} label={`${agentName(session.agent)} session`}
                title={<>
                  <span className="text-sm font-semibold text-foreground">{agentName(session.agent)}</span>
                  <span className="text-xs font-normal text-muted-foreground">{session.repo || folder(session.cwd)}{session.branch ? ` · ${session.branch}` : ""}</span>
                  {session.priority === 1 && <Badge tone="brand">Urgent</Badge>}
                </>}
                meta={`using ${gb(session.footprint_mb)}`}
                rows={holderRows(leases, resources)}
                empty={<p className="px-6 py-3 text-xs text-muted-foreground">Holds nothing heavy.</p>}
              />
            ))}
            {unheld.length > 0 && (
              <RowGroup label="Held by No Session"
                title={<span className="text-sm font-semibold text-foreground">Held by No Session</span>}
                meta={`${unheld.length} · ${gb(unheld.reduce((sum, r) => sum + r.mem_mb, 0))}`}
                rows={unheld.map((r) => resourceRow(r, r.owner_gone_at
                  ? <span>Left by an ended session {relative(r.owner_gone_at, now)}.</span>
                  : r.ask_only ? <span>OpenBox only asks about this; it never pauses or stops it.</span> : r.orphan_since ? <span>Running with no lease since {relative(r.orphan_since, now)}.</span> : null))}
              />
            )}
          </ScrollList>
        )}
      </Card>
    </div>
  );
}

function Decisions({ review, error, now, busy, act }: {
  review: { decisions: ResourcesDecision[] | null; reviewed: number; wrong: number; false_rate: number } | null; error: string | null; now: number; busy: boolean; act: (args: string[]) => Promise<boolean>;
}) {
  const decisions = [...(review?.decisions ?? [])].sort((a, b) => Number(Boolean(a.verdict)) - Number(Boolean(b.verdict)) || Date.parse(b.time) - Date.parse(a.time)).slice(0, DECISIONS_SHOWN);
  const sub = !review ? undefined : review.false_rate < 0 ? "None marked yet." : `${review.wrong} of ${review.reviewed} marked decisions were wrong.`;
  return (
    <Card title="Decisions" sub={sub} tour="resources-decisions" label="Decisions">
      {error && <div className="px-6 py-4"><ErrorNote message={error} /></div>}
      {!review && !error && <div className="px-6 py-4"><Loading label="Loading decisions…" lines={2} /></div>}
      {review && decisions.length === 0 && <EmptyState title="No decisions yet">When OpenBox pauses or stops something, or would in dry run, it shows up here for you to mark.</EmptyState>}
      {decisions.map((d) => {
        const verb = d.action === "stop" ? "Stopped" : d.action === "pause" ? "Paused" : "Reclaimed";
        const title = `${d.dry_run ? `Would have ${verb.toLowerCase()}` : verb} ${d.name || d.resource}`;
        return (
          <ListRow key={d.id} data-tour="resources-decision" mark={d.verdict === "wrong" ? "✕" : d.verdict === "right" ? "✓" : "?"} tone={d.verdict === "wrong" ? "warn" : d.verdict === "right" ? "ok" : "info"} title={title}
            actions={d.verdict
              ? <Badge tone={d.verdict === "right" ? "ok" : "warn"}>{d.verdict === "right" ? "Marked Right" : "Marked Wrong"}</Badge>
              : <>
                <Button size="sm" variant="secondary" disabled={busy} onClick={() => void act(["resources", "review", "mark", d.id, "wrong"])}>Wrong</Button>
                <Button size="sm" variant="secondary" disabled={busy} onClick={() => void act(["resources", "review", "mark", d.id, "right"])}>Right</Button>
              </>}>
            <span>{d.why} · {gb(d.mem_mb)} · {relative(d.time, now)}</span>
            {d.note && <span>Your note: {d.note}</span>}
          </ListRow>
        );
      })}
    </Card>
  );
}
