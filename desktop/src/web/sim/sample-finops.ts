// Sample Costs records for the tour: a week of coding work across four projects, shaped exactly like
// the CLI's `finops` documents so the real Costs screens render them. Every number is made up.
import type { Effort, FinopsOutcome, ItemSummary, ReceiptUnit, Totals } from "../../cli/finops-types";
import { STORY_AS_OF, sessionList as storySessions } from "./sample-story";

const NANO = 1_000_000_000;
const DAY = 86_400_000;
/** The story's now: this week's tasks were worked on in the days up to today. */
const NOW = Date.parse(STORY_AS_OF);
const ago = (days: number, hours = 0) => new Date(NOW - days * DAY - hours * 3_600_000).toISOString();
const sessionRef = (n: number) => `sref1_${n.toString(16).padStart(64, "0")}`;
const sha = (n: number) => (n * 2654435761).toString(16).padStart(8, "0").repeat(5).slice(0, 40);

export const PROJECTS: Record<string, { name: string; root: string }> = {
  "7c1e4a92b3d05f6e": { name: "openbox", root: "/workspace/openbox" },
  "2b9f61c8e47a0d35": { name: "billing-api", root: "/workspace/billing-api" },
  "e05d7a3f19c62b84": { name: "developer-portal", root: "/workspace/developer-portal" },
  "94a2c6e1d8b37f50": { name: "desktop-app", root: "/workspace/desktop-app" },
};
const project = (name: string) => Object.keys(PROJECTS).find((id) => PROJECTS[id]!.name === name)!;

interface TaskSeed {
  title: string; project: string; type: string; status: string; providers: string[]; sessions: number;
  usd: number; tokens: number; units: number; models: [string, number][]; effort: [string, number][];
  created: number; last: number; commits: [string, number, number, boolean][];
  suggestion?: FinopsOutcome["suggestion"]; titleSource?: string;
}

const SEEDS: TaskSeed[] = [
  { title: "Invoice export to CSV", project: "billing-api", type: "feature", status: "in_progress", providers: ["claude-code"], sessions: 3, usd: 12.4, tokens: 4_820_000, units: 96,
    models: [["claude-opus-5-5", 0.7], ["claude-sonnet-5-5", 0.3]], effort: [["investigate", 0.18], ["implement", 0.56], ["test", 0.16], ["rework", 0.1]], created: 3, last: 0.1,
    commits: [["Add CSV writer for invoice lines", 214, 12, true], ["Stream large exports in pages", 96, 31, true], ["Escape commas in customer names", 18, 4, false]] },
  { title: "Fix token refresh race", project: "billing-api", type: "bugfix", status: "in_progress", providers: ["codex"], sessions: 2, usd: 6.85, tokens: 2_310_000, units: 54,
    models: [["gpt-6-codex", 1]], effort: [["investigate", 0.42], ["implement", 0.33], ["test", 0.25]], created: 4, last: 1.4,
    commits: [["Serialize refresh behind a single flight", 41, 17, true], ["Cover concurrent refresh in tests", 88, 0, true]],
    suggestion: { kind: "ready_to_close", since: ago(1), bases: ["origin/main"] } },
  { title: "Refactor approval queue", project: "openbox", type: "refactor", status: "in_progress", providers: ["claude-code", "codex"], sessions: 2, usd: 18.75, tokens: 7_940_000, units: 151,
    models: [["claude-opus-5-5", 0.55], ["gpt-6-codex", 0.45]], effort: [["investigate", 0.12], ["implement", 0.4], ["review", 0.08], ["rework", 0.4]], created: 3, last: 0,
    commits: [["Split queue store from the HTTP layer", 412, 377, false], ["Move approval timeouts to config", 63, 48, false]] },
  { title: "Add bounded activity paging", project: "desktop-app", type: "feature", status: "in_progress", providers: ["codex"], sessions: 2, usd: 9.3, tokens: 3_150_000, units: 72,
    models: [["gpt-6-codex", 1]], effort: [["investigate", 0.1], ["implement", 0.62], ["test", 0.2], ["review", 0.08]], created: 2, last: 0.3,
    commits: [["Page activity groups six at a time", 156, 40, false]] },
  { title: "Document the SDK quickstart", project: "developer-portal", type: "docs", status: "completed", providers: ["claude-code"], sessions: 1, usd: 2.1, tokens: 690_000, units: 21,
    models: [["claude-sonnet-5-5", 1]], effort: [["investigate", 0.2], ["document", 0.8]], created: 6, last: 5,
    commits: [["Write the five-minute quickstart", 184, 9, true]] },
  { title: "Investigate slow dashboard load", project: "developer-portal", type: "other", status: "in_progress", providers: ["codex"], sessions: 2, usd: 5.6, tokens: 1_980_000, units: 47,
    models: [["gpt-6-codex", 1]], effort: [["investigate", 0.85], ["implement", 0.15]], created: 10, last: 7.5, commits: [],
    suggestion: { kind: "idle", since: ago(7.5) } },
  { title: "Fix flaky timeline test", project: "desktop-app", type: "test", status: "abandoned", providers: ["codex"], sessions: 1, usd: 3.4, tokens: 1_120_000, units: 30,
    models: [["muse-coder", 1]], effort: [["investigate", 0.5], ["test", 0.5]], created: 9, last: 0.5,
    commits: [["Wait for the snapshot before asserting", 12, 6, true]], suggestion: { kind: "active_again", since: ago(0.5) } },
  { title: "Dark mode contrast pass", project: "desktop-app", type: "style", status: "completed", providers: ["claude-code"], sessions: 1, usd: 1.95, tokens: 610_000, units: 18,
    models: [["claude-sonnet-5-5", 1]], effort: [["implement", 0.7], ["review", 0.3]], created: 5, last: 4.8,
    commits: [["Raise muted text to AA on dark cards", 37, 29, true]] },
];

/** Totals for an amount of usage, split into token kinds the way a typical agent session reads. */
function totals(nanos: number, tokens: number, units: number, reread = 0.22): Totals {
  const input = Math.round(tokens * 0.31), output = Math.round(tokens * 0.06), cacheRead = Math.round(tokens * 0.55);
  return {
    units, tokens: { input, output, cache_read: cacheRead, cache_write: tokens - input - output - cacheRead, reasoning: null, total: tokens },
    unknown_units: 0, priced_units: units, unpriced_units: 0, estimated_usd_nanos: Math.round(nanos),
    estimated_cache_read_usd_nanos: Math.round(nanos * reread), split_recorded_usd_nanos: Math.round(nanos), split_unrecorded_units: 0, reported: {},
  };
}
const scaled = (t: Totals, share: number) => totals(t.estimated_usd_nanos * share, Math.round((t.tokens.total ?? 0) * share), Math.max(1, Math.round(t.units * share)));
function sum(list: Totals[]): Totals {
  const nanos = list.reduce((a, t) => a + t.estimated_usd_nanos, 0);
  const tokens = list.reduce((a, t) => a + (t.tokens.total ?? 0), 0);
  return list.length ? totals(nanos, tokens, list.reduce((a, t) => a + t.units, 0)) : totals(0, 0, 0);
}

/** A task, and the story's sessions that worked on it (the sessions whose goal it is), newest first. */
interface Task { item: ItemSummary; seed: TaskSeed; refs: string[] }
/** The statuses a simulated Mac's Costs ledger has had set on its tasks, by task id. */
type Statuses = Map<string, string>;
const TASKS: Task[] = SEEDS.map((source, i) => {
  // A task the story's sessions worked on is dated by them and counts them, so Sessions and Costs agree.
  const worked = storySessions.filter((s) => s.goal.text === source.title);
  const refs = worked.map((s) => s.session_ref);
  const seed: TaskSeed = worked.length
    ? { ...source, sessions: worked.length, last: Math.min(...worked.map((s) => (NOW - Date.parse(s.updated_at)) / DAY)) }
    : source;
  const id = `work-${(0x5f3a9c00 + i * 7919).toString(16)}${"b7d2e4a6c1f8"}`;
  // Long, many-session tasks re-read more of their context.
  const whole = totals(seed.usd * NANO, seed.tokens, seed.units, Math.min(0.48, 0.09 + seed.sessions * 0.06 + (i % 3) * 0.03));
  const effort: Effort = {
    by_activity: seed.effort.map(([key, share]) => ({ key, totals: scaled(whole, share) })),
    labelled_usd_nanos: whole.estimated_usd_nanos, unlabelled_usd_nanos: 0,
    rework_share_bp: Math.round((seed.effort.find(([k]) => k === "rework")?.[1] ?? 0) * 10000), unlabelled_share_bp: 0, partial: false,
  };
  const item: ItemSummary = {
    id, project: project(seed.project), title: seed.title, type: seed.type, status: seed.status, provenance: "suggested",
    revision: 2, created_at: ago(seed.created), updated_at: ago(seed.last), partial: false, title_source: "suggested",
    whole_item_totals: whole, totals: whole, analysis: totals(seed.usd * NANO * 0.015, Math.round(seed.tokens * 0.01), 2),
    sessions: seed.sessions, providers: seed.providers, last_activity: ago(seed.last), effort,
  };
  return { item, seed, refs };
});

/**
 * A task as one of its sessions sees it: that session's share of the task's cost. As in the CLI's
 * `items`, the whole task's totals stay unscoped, so its comparison with the typical task is the same
 * from a session as from Costs.
 */
function inSession(task: Task): Task {
  const share = (t: Totals) => scaled(t, 1 / task.seed.sessions);
  return { ...task, item: { ...task.item, totals: share(task.item.whole_item_totals), analysis: share(task.item.analysis) } };
}

// Each type's typical task is the median of its kind; a single-task type has no comparison yet.
for (const task of TASKS) {
  const peers = TASKS.filter((t) => t.seed.type === task.seed.type).map((t) => t.item.whole_item_totals.estimated_usd_nanos).sort((a, b) => a - b);
  const median = { feature: 8.2, bugfix: 4.9, refactor: 11.5, docs: 2.6, other: 4.1, test: 2.8, style: 2.3 }[task.seed.type] ?? 0;
  if (median) task.item.baseline = { work_type: task.seed.type, median_usd_nanos: Math.round(median * NANO), tasks: 6 + peers.length * 3 };
}

const header = (statuses: Statuses, extra: Record<string, unknown> = {}) => ({ version: 1, epoch: 1, revision: 3 + statuses.size, sequence: 40 + statuses.size, ...extra });
const doc = (kind: string, data: Record<string, unknown>) => JSON.stringify({ schema_version: 1, finops_version: 1, kind, data });

type Query = { provider?: string; work_type?: string; project?: string; model?: string; group_by?: string; work_item_id?: string; session_ref?: string };
const current = (statuses: Statuses, t: Task) => ({ ...t.item, status: statuses.get(t.item.id) ?? t.item.status });
function matching(q: Query): Task[] {
  return TASKS.filter((t) => (!q.session_ref || t.refs.includes(q.session_ref))
    && (!q.provider || t.seed.providers.includes(q.provider))
    && (!q.work_type || t.seed.type === q.work_type)
    && (!q.project || t.item.project === q.project)
    && (!q.model || t.seed.models.some(([m]) => m === q.model)));
}

function groups(tasks: Task[], by: string): { key: string; totals: Totals }[] {
  const parts = new Map<string, Totals[]>();
  const add = (key: string, t: Totals) => parts.set(key, [...(parts.get(key) ?? []), t]);
  for (const { item, seed } of tasks) {
    const whole = item.totals;
    if (by === "project") add(item.project, whole);
    else if (by === "provider") seed.providers.forEach((p) => add(p, scaled(whole, 1 / seed.providers.length)));
    else if (by === "model") seed.models.forEach(([m, share]) => add(m, scaled(whole, share)));
    else if (by === "activity") item.effort!.by_activity.forEach((g) => add(g.key, g.totals));
    else add(seed.type, whole);
  }
  return [...parts].map(([key, list]) => ({ key, totals: sum(list) })).sort((a, b) => b.totals.estimated_usd_nanos - a.totals.estimated_usd_nanos);
}

function summary(statuses: Statuses, tasks: Task[], by: string, history = true) {
  const coding = sum(tasks.map((t) => t.item.totals));
  const analysis = sum(tasks.map((t) => t.item.analysis));
  // Calls not yet tied to a task: some on a Mac with history, none on one set up from scratch.
  const unassigned = history ? totals(1.1 * NANO, 380_000, 9) : totals(0, 0, 0);
  return header(statuses, {
    projects: Object.fromEntries(Object.entries(PROJECTS).map(([id, p]) => [id, p.name])),
    coverage: { analysis_interrupted: 0, analysis_retry_pending: 0, analysis_completed: tasks.length, analysis_abstained: 0, incomplete_attempts: 0, failed_attempts: 0, source_gaps: 0, unreported: 1, unlinked: 2, analysis_pending: 0, analysis_failed: 0, reasons: {} },
    coding, analysis, inclusive: sum([coding, analysis, unassigned]), unassigned, uncertain: totals(0, 0, 0), session_aggregates: totals(0, 0, 0),
    groups: groups(tasks, by), partial: false, earliest_available: ago(30),
  });
}

/** The individual model calls behind one task, newest first, as its receipt lists them. */
function units(task: Task, limit: number): ReceiptUnit[] {
  const { item, seed } = task;
  const whole = item.totals;
  const count = Math.min(limit, 8);
  return Array.from({ length: count }, (_, i) => {
    const [model] = seed.models[i % seed.models.length]!;
    const provider = seed.providers[i % seed.providers.length]!;
    const [activity] = seed.effort[i % seed.effort.length]!;
    const share = (count - i) / ((count * (count + 1)) / 2) * 0.35;
    const t = scaled(whole, share);
    return {
      id: `${item.id}-u${i}`, provider, project: item.project, session_id: `${provider}-${item.id.slice(5, 13)}-${(i % seed.sessions) + 1}`,
      session_ref: task.refs[i % Math.max(1, task.refs.length)] ?? sessionRef(200 + TASKS.indexOf(task) * 10 + (i % seed.sessions)), granularity: "call", model, purpose: "coding",
      source_time: ago(seed.last, i * 3), evidence: provider === "codex" ? "telemetry lane" : "transcript usage", tokens: t.tokens, raw: t.tokens,
      accounting: "additive", estimate: { currency: "USD", nanos: t.estimated_usd_nanos, source: "openbox price list", rate_version: "2026-11-01", cache_read_nanos: t.estimated_cache_read_usd_nanos },
      allocation: { observation_id: `${item.id}-u${i}`, work_item_id: item.id, activity, provenance: "suggested" },
    };
  });
}

function outcome(statuses: Statuses, task: Task) {
  const checkout = PROJECTS[task.item.project]!.root;
  const commits = task.seed.commits.map(([subject, added, removed, landed], i) => ({
    sha: sha(TASKS.indexOf(task) * 10 + i + 1), subject, author_time: ago(task.seed.last + i * 0.4), lines_added: added, lines_removed: removed, checkout, landed,
  }));
  const set = statuses.has(task.item.id);
  return header(statuses, {
    work_item_id: task.item.id, since: task.item.created_at, commits, linked: commits.length,
    totals: { lines_added: commits.reduce((a, c) => a + c.lines_added, 0), lines_removed: commits.reduce((a, c) => a + c.lines_removed, 0) },
    note: "Only commits stamped with an OpenBox-Session trailer during a governed session are linked; commits made without one are not counted.",
    scan_limit: 2000, bound_reached: false, checkouts: [{ path: checkout, scanned: 140, bound_reached: false, bases: ["origin/main"] }],
    unavailable_checkouts: [], sessions_without_checkout: [], detail_expired: false,
    // A task one of today's sessions is working on is not idle.
    ...(task.seed.suggestion && !set && !(task.refs.length > 0 && task.seed.suggestion.kind.startsWith("idle")) ? { suggestion: task.seed.suggestion } : {}),
  });
}

/** One simulated Mac's Costs ledger: the sample records, with the statuses set on its own tasks. The
 *  returned answerer takes a `finops` command, and gives undefined for one it does not answer. Without
 *  `history` (a Mac set up from scratch) the ledger holds no task, so every total is zero. */
export function sampleFinops(): (args: string[], stdin: string | undefined, history?: boolean) => string | undefined {
  const statuses: Statuses = new Map();
  return (args, stdin, history = true) => answer(statuses, args, stdin, history);
}

function answer(statuses: Statuses, args: string[], stdin: string | undefined, history: boolean): string | undefined {
  const query = (stdin ? JSON.parse(stdin) : {}) as Query & { limit?: number; offset?: number; status?: string };
  const verb = args[1];
  const found = (q: Query) => (history ? matching(q) : []);
  if (verb === "status") {
    return doc("status", header(statuses, { bytes: history ? 3_145_728 : 0, capacity_warning: false, maintenance_due: false, partial: false, health: "ok", observations: history ? 489 : 0, pending_jobs: 0, pending_collections: 0,
      settings: { enabled: true, suggestions: true, retention_days: 7, budget_bytes: 536_870_912, timezone: "Local" } }));
  }
  const filtered = [query.provider, query.work_type, query.project, query.model].some(Boolean);
  if (verb === "summary") return doc("summary", summary(statuses, found(query), query.group_by ?? "work_type", history && !filtered));
  // Asked for one session's work, a task counts that session's share of it.
  const scope = (tasks: Task[]) => (query.session_ref ? tasks.map(inSession) : tasks);
  if (verb === "items") {
    const tasks = scope(found(query)).sort((a, b) => b.item.whole_item_totals.estimated_usd_nanos - a.item.whole_item_totals.estimated_usd_nanos);
    const page = tasks.slice(query.offset ?? 0, (query.offset ?? 0) + (query.limit ?? 50));
    return doc("items", header(statuses, { items: page.map((t) => current(statuses, t)), total: tasks.length }));
  }
  // A session's receipt: what that session's share of its tasks came to.
  if (verb === "receipt" && query.work_item_id === undefined && query.session_ref) {
    const tasks = scope(found(query));
    return doc("receipt", header(statuses, {
      corrections: [], corrections_total: 0, summary: summary(statuses, tasks, "activity", false),
      units: tasks.flatMap((task) => units(task, query.limit ?? 20)).slice(0, query.limit ?? 20), total: tasks.reduce((n, t) => n + t.item.totals.units, 0), suggestions: [],
    }));
  }
  if (verb === "receipt") {
    const task = TASKS.find((t) => t.item.id === query.work_item_id) ?? TASKS[0]!;
    const list = units(task, query.limit ?? 20);
    const { whole_item_totals: _w, totals: _t, analysis: _a, sessions: _s, providers: _p, last_activity: _l, effort: _e, baseline: _b, ...item } = current(statuses, task);
    return doc("receipt", header(statuses, {
      corrections: [{ operation_id: "create", action: "create", at: task.item.created_at, undoable: false }], corrections_total: 1,
      item, summary: summary(statuses, [task], "activity"), units: list, total: task.seed.units, suggestions: [],
    }));
  }
  if (verb === "outcome") {
    const id = args[args.indexOf("--work-item") + 1];
    const task = TASKS.find((t) => t.item.id === id);
    return task ? doc("outcome", outcome(statuses, task)) : undefined;
  }
  if (verb === "mutate") {
    if (query.work_item_id && query.status) statuses.set(query.work_item_id, query.status);
    return doc("mutate", { epoch: 1, revision: 3 + statuses.size, work_item_id: query.work_item_id, duplicate: false });
  }
  return undefined;
}
