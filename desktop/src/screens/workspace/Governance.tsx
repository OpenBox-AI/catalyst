import { useEffect, useState, type ReactNode } from "react";
import { Button } from "@/components/ui/button";
import { Textarea } from "@/components/ui/textarea";
import { useApp, useCli, useDocument } from "../../app-context";
import { isSessionPeers, type SessionDoc, type SessionListEntry } from "../../cli/types";
import type { TimelineItem } from "../../cli/timeline-types";
import { finopsRequest } from "../../cli/finops-client";
import type { Totals } from "../../cli/finops-types";
import { Icon } from "../../ui/icons";
import { Sub } from "../../ui/layout";
import { Badge, clock, ErrorNote, toolName } from "../../ui/parts";
import { useShell, type SessionTab } from "../../ui/window";
import { protectionRoom } from "../SessionProtection";
import { readTimeline } from "../SessionActivityDetail";
import { actionOf, agentOf, executionText, timeOf } from "../timeline-actions";
import { workCost } from "../FinopsUsage";
import type { Conversation } from "./store";

export { canAnswer, stillPending } from "./SessionDecisions";

export function matchesRun(row: Conversation, doc: SessionDoc | SessionListEntry) {
  return !!row.providerSessionId && row.providerSessionId === doc.session_id && row.provider === doc.tool &&
    row.folder.path === doc.project_root && (!row.sessionRef || row.sessionRef === doc.session_ref) && !doc.archived && !doc.backup_id;
}

export function evidenceLabel(item: TimelineItem, tool: string) {
  const action = actionOf(item, agentOf(tool), undefined);
  const status = action.status === "ok" ? "Allowed" : action.status?.label ?? "Decision unavailable";
  return [action.label, status, executionText[item.execution]].join(" · ");
}

/** The governance panel's views, in the design's order. */
export type GovernanceTab = "goal" | "timeline" | "receipts";
export const GOVERNANCE_TABS: [GovernanceTab, string][] = [["goal", "Goal & rules"], ["timeline", "Timeline"], ["receipts", "Changes made"]];

/** How many of the loaded checked actions Catalyst allowed, warned on, or stopped. */
export function checkCounts(items: TimelineItem[]) {
  const counts = { allowed: 0, warned: 0, stopped: 0 };
  for (const item of items) {
    if (item.status === "allowed" || item.status === "ok") counts.allowed++;
    else if (item.status === "warning") counts.warned++;
    else if (item.status === "blocked" || item.status === "halted" || item.status === "held") counts.stopped++;
  }
  return counts;
}

/** The latest page of the session's checked actions (tool calls), oldest first. */
function useCheckedActions(doc: SessionDoc, revision: number) {
  const { runCli } = useApp();
  const [data, setData] = useState<{ items: TimelineItem[]; more: boolean }>();
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    let current = true;
    const ref = doc.session_ref;
    void readTimeline(runCli, ["timeline", "--session-ref", ref, "--from-end"], "list", ref).then(read => {
      if (!current || read.mode !== "list") return;
      setData({ items: read.items.filter(it => it.kind === "tool"), more: !!read.page.previous_cursor });
      setFailed(false);
    }).catch(() => { if (current) setFailed(true); });
    return () => { current = false; };
  }, [doc.session_ref, runCli, revision]);
  return { data, failed };
}

const SECTION = "flex flex-col gap-2";
const HEAD = "flex items-center justify-between gap-2";
const H3 = "flex items-center gap-1.5 text-sm font-semibold text-foreground";
const COUNT = "text-xs font-medium text-muted-foreground tabular-nums";

function Count({ n, label, tone }: { n: number; label: string; tone: string }) {
  return <div className={"flex flex-col items-start rounded-lg px-3 py-2 " + tone}>
    <span className="font-heading text-lg font-semibold tabular-nums">{n}</span>
    <span className="text-xs font-medium">{label}</span>
  </div>;
}

function GoalAndRules({ doc, readOnly, checks, refresh, open }: { doc: SessionDoc; readOnly: boolean; checks: ReturnType<typeof useCheckedActions>; refresh: () => void; open: (tab: SessionTab) => void }) {
  const shell = useShell();
  const act = useCli();
  const peers = useDocument(["session", "peers"], isSessionPeers);
  const [editing, setEditing] = useState<string | null>(null);
  const [managing, setManaging] = useState(false);
  const [all, setAll] = useState(false);
  const protection = protectionRoom(doc.protection, doc.session_ref);
  const rules = doc.constraints.filter(c => !c.released);
  const shown = all ? rules : rules.slice(0, 3);
  const counts = checks.data && checkCounts(checks.data.items);
  const repo = peers.doc?.enabled ? peers.doc.repos.find(r => r.sessions.some(s => s.session_id === doc.session_id)) : undefined;
  const others = repo?.sessions.filter(s => s.session_id !== doc.session_id) ?? [];

  async function run(verb: string[], positional: string[]) {
    const out = await act.run(["session", ...verb, "--session", doc.session_id, ...positional]);
    const done = !!out && out.kind === "result" && out.ok;
    if (done) refresh();
    return done;
  }
  async function saveGoal() {
    if (editing === null || !editing.trim()) return;
    if (await run(["goal", "set"], [editing.trim()])) setEditing(null);
  }

  return <>
    <section className={SECTION} aria-label="Goals">
      <div className={HEAD}><h3 className={H3}>Goals <span className={COUNT}>{doc.goal.text ? 1 : 0}</span></h3></div>
      {editing === null ? <div className="flex items-start gap-2 rounded-lg border bg-card p-3">
        <div className="flex min-w-0 flex-1 flex-col gap-0.5">
          <span className="text-xs font-semibold text-muted-foreground">Main goal</span>
          <span data-user-content="" className="text-sm whitespace-pre-wrap">{doc.goal.text || "No goal recorded"}</span>
          {doc.goal.text && <span className="text-xs text-muted-foreground">{doc.goal.op === "set" || doc.goal.source === "desktop" ? "You edited this goal" : "From your first message"}</span>}
        </div>
        {!readOnly && <Button variant="ghost" size="icon-sm" aria-label="Edit goal" title="Edit goal" onClick={() => setEditing(doc.goal.text)}><Icon name="edit" size={15} /></Button>}
      </div> : <div className="flex flex-col gap-2">
        <Textarea aria-label="Goal" rows={3} value={editing} onChange={e => setEditing(e.target.value)} />
        <div className="flex gap-2">
          <Button size="sm" variant="outline" disabled={act.busy || !editing.trim()} onClick={() => void saveGoal()}>Save</Button>
          <Button size="sm" variant="ghost" disabled={act.busy} onClick={() => setEditing(null)}>Cancel</Button>
        </div>
      </div>}
      {doc.advisory_only && <p className="text-xs text-muted-foreground">Goal checks only warn. See what each action did in the timeline.</p>}
      {doc.history_gap && <p role="status" className="text-xs text-muted-foreground">Some of this chat’s history is missing.</p>}
    </section>

    <section className={SECTION} aria-label="Checks in this chat">
      <h3 className={H3}>Checks in this chat</h3>
      {counts ? <>
        <div className="grid grid-cols-3 gap-2">
          <Count n={counts.allowed} label="Allowed" tone="bg-tint-success text-tint-success-foreground" />
          <Count n={counts.warned} label="Warned" tone="bg-tint-warning text-tint-warning-foreground" />
          <Count n={counts.stopped} label="Stopped" tone="bg-tint-error text-tint-error-foreground" />
        </div>
        {checks.data!.more && <p className="text-xs text-muted-foreground">From the latest {checks.data!.items.length} actions.</p>}
      </> : <p className="text-xs text-muted-foreground">{checks.failed ? "Couldn’t load this chat’s checks." : "Checking timeline…"}</p>}
    </section>

    <section className={SECTION} aria-label="Rules">
      <div className={HEAD}>
        <h3 className={H3}>Rules <span className={COUNT}>{rules.length}</span></h3>
        {!readOnly && <Button variant="ghost" size="sm" onClick={() => setManaging(!managing)}>{managing ? "Done" : "Manage"}</Button>}
      </div>
      {!rules.length && <p className="text-xs text-muted-foreground">No active rules recorded.</p>}
      <ul className="flex flex-col gap-1.5">
        {(managing ? rules : shown).map(rule => <li key={rule.id} className="flex items-start gap-2 rounded-lg border bg-card px-3 py-2 text-sm">
          <div className="min-w-0 flex-1">
            <span data-user-content="">{rule.text}</span>
            <Sub className="mt-0.5 whitespace-nowrap">{rule.id}</Sub>
          </div>
          {managing && <Button variant="ghost" size="sm" disabled={act.busy} aria-label={`Remove rule ${rule.id}: ${rule.text}`} onClick={() => void run(["constraint", "remove"], [rule.id])}>Remove</Button>}
        </li>)}
      </ul>
      {!managing && rules.length > 3 && <Button variant="link" size="sm" className="self-start px-0" onClick={() => setAll(!all)}>{all ? "Show fewer" : `Show all ${rules.length} rules`}</Button>}
      {managing && <Button variant="link" size="sm" className="self-start px-0" onClick={() => shell.navigate("rules")}>Add or edit rules on the Rules page</Button>}
      <ErrorNote message={act.error} />
      <p className="text-xs text-muted-foreground">{protection.count ? protection.count + (protection.count === 1 ? " protected file" : " protected files") : "No protected files"}</p>
    </section>

    {others.length > 0 && <section className={SECTION} aria-label="Agent Sync">
      <h3 className={H3}>Agent Sync</h3>
      {others.map(s => <p key={s.session_id} className="rounded-lg bg-muted px-3 py-2 text-sm">
        {toolName(s.provider)} is also working in {repo!.repo.split("/").filter(Boolean).filter(p => p !== ".git").pop()}{s.goal ? <>: <span data-user-content="">{s.goal}</span></> : ""}.
      </p>)}
    </section>}
    <Button variant="link" size="sm" className="self-start px-0" onClick={() => open("goal")}>Open the full goal and rules</Button>
  </>;
}

function Timeline({ doc, checks, open }: { doc: SessionDoc; checks: ReturnType<typeof useCheckedActions>; open: (tab: SessionTab) => void }) {
  const agent = agentOf(doc.tool);
  const items = checks.data?.items ?? [];
  return <section className={SECTION} aria-label="Checked actions">
    <div className={HEAD}><h3 className={H3}>Checked actions</h3><span className="text-xs text-muted-foreground">Oldest first</span></div>
    {checks.failed && <p role="status" className="text-xs">Couldn’t refresh the timeline. Earlier results may be out of date.</p>}
    {checks.data && !items.length && <p className="text-sm text-muted-foreground">Checked actions appear here.</p>}
    {!checks.data && !checks.failed && <p className="text-xs text-muted-foreground">Checking timeline…</p>}
    <ol className="flex flex-col">
      {items.map(item => {
        const action = actionOf(item, agent, doc.project_root);
        const status = action.status === "ok" || action.status === null ? null : action.status;
        return <li key={item.activity_id} className="flex gap-3 border-b py-2 text-sm last:border-b-0">
          <time className="w-12 flex-none pt-0.5 text-xs tabular-nums text-muted-foreground" dateTime={timeOf(item)}>{clock(timeOf(item))}</time>
          <span className="flex min-w-0 flex-1 flex-col gap-1">
            <span className="font-medium wrap-anywhere">{action.label}{action.target && <span data-user-content="" className="font-mono text-xs font-normal text-muted-foreground"> {action.target}</span>}</span>
            <span className="flex flex-wrap items-center gap-1.5 text-xs text-muted-foreground">
              {status ? <Badge tone={status.tone}>{status.short ?? status.label}</Badge> : <Badge tone="ok">Allowed</Badge>}
              {executionText[item.execution]}
            </span>
          </span>
        </li>;
      })}
    </ol>
    <Button variant="link" size="sm" className="self-start px-0" onClick={() => open("timeline")}>Open the full timeline</Button>
  </section>;
}

function Receipts({ doc, open }: { doc: SessionDoc; open: (tab: SessionTab) => void }) {
  const { runCli } = useApp();
  const shell = useShell();
  const [coding, setCoding] = useState<Totals | null>();
  useEffect(() => {
    let live = true;
    finopsRequest(runCli, "receipt", { session_ref: doc.session_ref, snapshot_sequence: undefined, limit: 1 })
      .then(r => { if (live) setCoding(r.summary.coding); }).catch(() => { if (live) setCoding(null); });
    return () => { live = false; };
  }, [doc.session_ref, runCli]);
  const cost = coding ? workCost(coding) : "";
  return <>
    <section className={SECTION} aria-label="Estimated cost" data-finops-private="true">
      <div className={HEAD}><h3 className={H3}>Estimated cost</h3><Button variant="ghost" size="sm" onClick={() => shell.navigate("finops")}>Open in Costs</Button></div>
      {coding === undefined ? <p className="text-xs text-muted-foreground">Reading recorded usage…</p>
        : coding === null ? <p className="text-sm text-muted-foreground">This chat’s cost isn’t available yet.</p>
          : <strong className="font-heading text-2xl font-semibold tabular-nums">{cost || "—"}</strong>}
    </section>
    <section className={SECTION}>
      <Button variant="outline" size="sm" className="self-start" onClick={() => open("receipts")}>See changes made</Button>
      <span className="text-xs text-muted-foreground">Estimates depend on recorded usage and rates.</span>
    </section>
  </>;
}

interface Props {
  doc: SessionDoc;
  tab: GovernanceTab;
  onTab: (tab: GovernanceTab) => void;
  blocked: boolean;
  revision: number;
  /** Opens the session's full page on a view. */
  open: (tab: SessionTab) => void;
  refresh: () => void;
  /** Shown above the views (a paused-decisions note). */
  notice?: ReactNode;
}

/**
 * The session's governance panel: Goal & rules (the goal, this session's checks, its rules and Agent
 * Sync), Timeline (checked actions, oldest first) and Receipts (estimated cost).
 */
export default function Governance({ doc, tab, onTab, blocked, revision, open, refresh, notice }: Props) {
  const checks = useCheckedActions(doc, revision);
  const readOnly = blocked || !!doc.archived || !!doc.backup_id;
  return <div className="flex min-h-0 flex-1 flex-col text-sm wrap-anywhere">
    <nav aria-label="Check views" className="flex gap-1 border-b px-4">
      {GOVERNANCE_TABS.filter(([key]) => key !== "receipts" || (!doc.archived && !doc.backup_id)).map(([key, label]) =>
        <Button key={key} variant="ghost" size="sm" aria-current={tab === key ? "page" : undefined} onClick={() => onTab(key)}
          className="-mb-px h-auto rounded-none border-b-2 border-transparent px-2 py-2.5 text-muted-foreground hover:bg-transparent hover:text-foreground aria-[current=page]:border-primary aria-[current=page]:text-foreground">
          {label}
        </Button>)}
    </nav>
    <div className="flex min-h-0 flex-1 flex-col gap-5 overflow-y-auto p-4">
      {notice}
      {tab === "goal" && <GoalAndRules doc={doc} readOnly={readOnly} checks={checks} refresh={refresh} open={open} />}
      {tab === "timeline" && <Timeline doc={doc} checks={checks} open={open} />}
      {tab === "receipts" && <Receipts doc={doc} open={open} />}
    </div>
  </div>;
}
