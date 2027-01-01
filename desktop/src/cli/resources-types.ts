// The resource lane's documents, as `openbox resources status --json` and `openbox resources review --json`
// print them (the Go types in internal/resources/api and internal/resources/model). Only what the Resources page
// reads is typed. Go writes an empty map or list as null, so every map and list here may be null.

export interface ResourcesMem {
  total_mb: number;
  available_mb: number;
  swap_used_mb: number;
  free_percent: number;
  /** The kernel's verdict: 1 normal, 2 warning, 4 critical. */
  pressure_level: number;
}

export interface ResourcesLease {
  id: string;
  session: string;
  agent: string;
  kind: string;
  mem_gb: number;
  purpose: string;
  created: string;
  expires: string;
  resources?: string[] | null;
  verified: boolean;
  used_mb?: number;
}

export interface ResourcesResource {
  id: string;
  kind: string;
  name: string;
  detail: string;
  mem_mb: number;
  lease_id?: string;
  pinned?: boolean;
  paused_at?: string;
  orphan_since?: string;
  owner?: string;
  owner_gone_at?: string;
  /** What OpenBox will do if nothing changes: pause or stop, at next_at; next_dry: only would, in dry run. */
  next_step?: string;
  next_at?: string;
  next_dry?: boolean;
  /** Never paused or stopped by OpenBox, only asked about. */
  ask_only?: boolean;
  started_by?: string;
  /** Names of the variables a restored program starts without, because Catalyst does not keep them. */
  restart_without?: string[];
  /** Why this program can’t be restored after a stop. */
  restart_blocked?: string;
}

export interface ResourcesSession {
  id: string;
  agent: string;
  cwd: string;
  last_seen: string;
  footprint_mb: number;
  priority?: number;
  ended_at?: string;
  repo?: string;
  branch?: string;
}

export interface ResourcesWaiter {
  session: string;
  kind: string;
  need_mb: number;
  since: string;
  agent?: string;
  purpose?: string;
}

export interface ResourcesApproval {
  id: string;
  what: string;
  created: string;
  expires: string;
  from: string;
  state: string;
  /** A vault request: answered on the Vault page, with the account's secret. */
  vault?: unknown;
}

export interface ResourcesQuestion {
  resource_id: string;
  text: string;
  created: string;
}

export interface ResourcesStopped {
  resource: ResourcesResource;
  stopped_at: string;
  freed_mb: number;
  why: string;
  by: string;
}

export interface ResourcesLeak {
  id: string;
  pid: number;
  name: string;
  since: string;
  start_mb: number;
  now_mb: number;
  rate_mb_per_hour: number;
  action: string;
  /** The resource it is, when it is one. */
  resource?: string;
  approval?: string;
  dismissed?: boolean;
}

export interface ResourcesTrustLevel {
  category: string;
  title: string;
  detail: string;
  on: boolean;
  decided: number;
  reviewed: number;
  wrong: number;
  days: number;
  eligible: boolean;
  blocked?: string;
  evidence: string;
}

/** One agent command that ran away and was stopped, and what became of it. */
export interface ResourcesIncident {
  id: string;
  /** The project's folder, as a path. */
  project: string;
  agent: string;
  session: string;
  /** The command as it may be shown: one line, secrets removed. */
  command: string;
  /** What it ran away with: processes, memory or disk. */
  why: string;
  /** The program most of its processes ran. */
  program?: string;
  count: number;
  /** How many of `count` ran `program`. */
  copies: number;
  line?: number;
  /** Nanoseconds. */
  took: number;
  mem_mb?: number;
  grew_mb?: number;
  wrote_b?: number;
  free_b?: number;
  /** The most processes, and the most memory, it had at once. */
  peak: number;
  peak_mb: number;
  /** waiting, trial, needs_you, allowed, blocked or resolved. */
  state: string;
  /** How often it ran away; `updated` is the last time while it is needs_you. */
  times: number;
  created: string;
  updated: string;
  /** Some of its processes did not end. */
  left?: boolean;
  reminded?: boolean;
  /** The agent was reminded, and ended its turn again with this open. */
  unresolved?: boolean;
}

export interface ResourcesConfig {
  dry_run: boolean;
  headroom_gb: number;
  auto_stop?: Record<string, boolean> | null;
  /** Whether runaway commands are stopped. Absent from a CLI that cannot stop them. */
  runaway_stop?: boolean;
  /** How many processes one command may start. */
  run_processes?: number;
  /** The same, for the one run after a fix. */
  trial_processes?: number;
}

export interface ResourcesStatus {
  schema_version: number;
  mem: ResourcesMem;
  headroom_mb: number;
  pending_mb: number;
  hot_since?: string;
  waiters: ResourcesWaiter[] | null;
  config: ResourcesConfig;
  leases: Record<string, ResourcesLease> | null;
  resources: Record<string, ResourcesResource> | null;
  sessions: Record<string, ResourcesSession> | null;
  questions: Record<string, ResourcesQuestion> | null;
  stopped: ResourcesStopped[] | null;
  freed_today_mb: number;
  freed_week_mb: number;
  approvals: Record<string, ResourcesApproval> | null;
  trust_levels?: ResourcesTrustLevel[] | null;
  fail_open?: string;
  leaks?: ResourcesLeak[] | null;
  /** Oldest first. Left out when there are none. */
  incidents?: ResourcesIncident[] | null;
}

export interface ResourcesDecision {
  id: string;
  time: string;
  /** pause, stop or reclaim. */
  action: string;
  resource: string;
  name: string;
  mem_mb: number;
  why: string;
  dry_run: boolean;
  category?: string;
  /** right, wrong, or absent until marked. */
  verdict?: string;
  note?: string;
}

export interface ResourcesReview {
  schema_version: number;
  decisions: ResourcesDecision[] | null;
  reviewed: number;
  wrong: number;
  /** wrong / reviewed, -1 before any review. */
  false_rate: number;
}

const object = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null && !Array.isArray(v);
const num = (v: unknown): v is number => typeof v === "number" && Number.isFinite(v);
const str = (v: unknown): v is string => typeof v === "string";
/** A map or null, each value passing guard. */
const mapOf = (v: unknown, guard: (v: unknown) => boolean) => v === null || (object(v) && Object.values(v).every(guard));
/** A list, null or absent, each item passing guard. */
const listOf = (v: unknown, guard: (v: unknown) => boolean) => v === null || v === undefined || (Array.isArray(v) && v.every(guard));

const lease = (v: unknown) => object(v) && str(v.id) && str(v.session) && str(v.agent) && str(v.kind) && num(v.mem_gb) && str(v.purpose) && str(v.created) && str(v.expires);
const resource = (v: unknown) => object(v) && str(v.id) && str(v.kind) && str(v.name) && num(v.mem_mb);
const session = (v: unknown) => object(v) && str(v.id) && str(v.agent) && str(v.cwd) && num(v.footprint_mb);
const approval = (v: unknown) => object(v) && str(v.id) && str(v.what) && str(v.state) && str(v.expires);
const decision = (v: unknown) => object(v) && str(v.id) && str(v.time) && str(v.action) && str(v.resource) && num(v.mem_mb) && str(v.why) && typeof v.dry_run === "boolean";

const incident = (v: unknown) => object(v) && str(v.id) && str(v.project) && str(v.agent) && str(v.command) && str(v.why) && str(v.state)
  && num(v.copies) && num(v.peak) && num(v.peak_mb) && num(v.times) && str(v.created) && str(v.updated);

/** `openbox resources status --json`, as far as the page reads it. */
export function isResourcesStatus(v: unknown): v is ResourcesStatus {
  if (!object(v) || v.schema_version !== 1 || !object(v.mem) || !object(v.config)) return false;
  const mem = v.mem;
  return num(mem.total_mb) && num(mem.available_mb) && num(mem.free_percent) && num(mem.pressure_level)
    && num(v.headroom_mb) && typeof v.config.dry_run === "boolean"
    && (v.config.runaway_stop === undefined || typeof v.config.runaway_stop === "boolean")
    && listOf(v.incidents, incident)
    && mapOf(v.leases, lease) && mapOf(v.resources, resource) && mapOf(v.sessions, session) && mapOf(v.approvals, approval)
    && listOf(v.waiters, (w) => object(w) && str(w.session) && num(w.need_mb))
    && listOf(v.stopped, (s) => object(s) && resource(s.resource) && str(s.stopped_at))
    && listOf(v.leaks, (l) => object(l) && str(l.id) && num(l.now_mb))
    && listOf(v.trust_levels, (t) => object(t) && str(t.category) && typeof t.on === "boolean");
}

/** `openbox resources review --json`. */
export function isResourcesReview(v: unknown): v is ResourcesReview {
  return object(v) && v.schema_version === 1 && listOf(v.decisions, decision) && num(v.reviewed) && num(v.wrong) && num(v.false_rate);
}

/** The entries of a map Go may have written as null. */
export const entries = <T>(m: Record<string, T> | null | undefined): T[] => Object.values(m ?? {});
