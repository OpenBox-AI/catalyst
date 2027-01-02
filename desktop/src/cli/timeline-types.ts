// The CLI owns correlation and snapshot identity; these guards validate its presentation contract.
import { isIndexState } from "./index-freshness";

export const timelineKinds = ["prompt", "tool", "model", "goal", "review", "lifecycle", "observation"] as const;
export const timelineSources = ["hook", "model", "inference", "openbox"] as const;
export const timelineResults = ["succeeded", "failed", "cancelled", "unreported", "not_observed", "prevented", "started", "result_received"] as const;
/** The CLI's status for an action, in its precedence order; omitted when there is nothing to say.
 *  `not_checked` is quiet: a check could not decide, so it noted the action without interrupting. */
export const timelineStatuses = ["halted", "block_not_applied", "conflicting", "blocked", "held", "failed", "warning", "unknown", "denied", "snapshotted", "not_checked", "reminded", "allowed", "ok"] as const;
export const timelineMarkerKinds = ["resume", "clear", "compact", "settings", "instructions"] as const;
export type TimelineKind = typeof timelineKinds[number];
export type TimelineSource = typeof timelineSources[number];
export type TimelineResult = typeof timelineResults[number];
export type TimelineStatus = typeof timelineStatuses[number];
export type TimelineMarkerKind = typeof timelineMarkerKinds[number];
/** The projection each document mode is written in; any other value is version skew. */
export const timelineProjections: Record<string, number> = { list: 2, activity: 2, raw: 1, raw_fresh: 1, evidence: 1, snapshot: 1, turns: 1 };
export type TimelineCompleteness = "complete" | "partial" | "unknown";
export type TimelineErrorCode = "invalid_query" | "invalid_snapshot" | "snapshot_expired" | "evidence_unreadable" | "index_unavailable" | "activity_not_found" | "evidence_not_found" | "query_budget_exceeded" | "response_too_large";
const withheldReasons = ["safety_check_incomplete", "private_session", "private_response", "redaction_failed", "command_unavailable"] as const;
export interface TimelineAvailability {
  withheld_reason?: typeof withheldReasons[number];
  state: "captured" | "capture_disabled" | "provider_unreported" | "not_recorded" | "unreadable";
  bytes?: number; redacted?: boolean; truncated?: boolean;
}
export interface TimelineContent extends TimelineAvailability { value?: string }
export interface TimelineGovernance {
  verdict: string; source: string; applied: string; emitted: boolean; refused: boolean;
  write_state?: string; bytes_expected?: number; bytes_written?: number; evaluated_session_ref?: string;
}
export interface TimelineUsage { scope: string; input?: number; output?: number; total?: number; cache_read?: number; cache_creation?: number }
export interface TimelineTiming { scope: string; unit: string; value: number }
export interface TimelineMarker { kind: TimelineMarkerKind; title?: string; trigger?: string; file?: string; decision?: string; reason?: string }
export const timelineGoalCheckStates = ["queued", "answered", "not_answered"] as const;
/** Where the goal check OpenBox runs after a tool call stands: queued, answered (`goal` is the model's
 *  answer: ok, breaks or unsure; `rules_broken` counts broken session rules), or not answered (`code`
 *  says why). Its verdict reaches the agent on the next call, as that call's own decision. */
export interface TimelineGoalCheck { state: typeof timelineGoalCheckStates[number]; goal?: "ok" | "breaks" | "unsure"; rules_broken?: number; code?: string }
/** The work tree OpenBox saved before a local destructive git command ran: `id` is what `openbox restore`
 *  takes, `files` how many files the snapshot holds. */
export interface TimelineSnapshot { id: string; files: number }
/** One interruption a check issued for an activity (`action` is block, ask or note): what `openbox checks
 *  wrong` takes to mark it as a mistake. `marked_wrong` says it already was. */
export interface TimelineOccurrence { occurrence_id: string; check: string; rule: string; action: string; marked_wrong: boolean }
const timelineHoldDecisions = ["agent_proceed_once", "agent_stopped", "developer_allow_once", "developer_declined"] as const;
const timelineRetryExecution = ["not_observed", "succeeded", "failed", "cancelled", "result_received", "prevented"] as const;
/** The response to a hold and the execution of a separately correlated attempt. The coding agent answers
 *  with autonomous judging on; the developer answers in the coding-agent chat with it off, where
 *  `protection_bypass` marks an Allow once that released an OpenBox protection. */
export interface TimelineHoldDecision {
  actor: "coding_agent" | "developer"; outcome: typeof timelineHoldDecisions[number]; reason?: string; reason_availability?: string;
  protection_bypass?: boolean;
  /** How a developer's answer was established. Absent on older records. */
  confirmation?: "system_prompt" | "unverified_chat";
}
export interface TimelineHoldOutcome {
  source?: "catalyst";
  final_decision?: "allow";
  decision?: TimelineHoldDecision;
  retry_execution: typeof timelineRetryExecution[number];
}
const timelineFindingCategories = ["security", "constraint", "rule", "goal"] as const;
export interface TimelineFinding {
  category: typeof timelineFindingCategories[number]; rule_id?: string; tool_output?: boolean;
}
export interface TimelineItem {
  activity_id: string; kind: TimelineKind; source: TimelineSource; title: string; preview?: string; preview_truncated?: boolean;
  /** The files an apply_patch names, as it wrote them. */
  changed_files?: string[];
  thread_id?: string; turn_id?: string; occurred_at?: string; recorded_at: string;
  governance: TimelineGovernance[]; execution: TimelineResult; delivery: string[]; evidence_count: number;
  content_availability: Record<string, TimelineAvailability>; provenance: Record<string, string[]>; conflicts?: string[];
  tool?: string; status?: TimelineStatus; check_reason?: string; marker?: TimelineMarker; goal_check?: TimelineGoalCheck; snapshot?: TimelineSnapshot; more_snapshots?: TimelineSnapshot[];
  /** Set when a snapshot of this call was saved while another of the same call was skipped or failed: some of its work is not saved. */
  snapshot_partial?: boolean;
  hold_outcome?: TimelineHoldOutcome;
  findings?: TimelineFinding[];
}
export interface TimelineFact {
  evidence_id: string; tool?: string; model?: string; governance?: TimelineGovernance; execution?: TimelineResult;
  delivery?: string; usage?: TimelineUsage; timing?: TimelineTiming; content?: Record<string, TimelineContent>; representation_truncated?: Record<string, boolean>;
}
export interface TimelineCoverage { completeness: TimelineCompleteness; gaps: string[]; retained_from?: string; retained_until?: string }
/** `previous_cursor` reads the lines just older than a list page; absent at the session's oldest line. */
export interface TimelinePage { size: number; total: number; next_cursor: string; previous_cursor?: string }
interface TimelineGroupBase { thread_id?: string; turn_id?: string; activity_ids: string[]; continued_before: boolean; continued_after: boolean }
export const timelinePromptStates = ["captured", "capture_disabled", "injected", "withheld", "not_recorded", "none"] as const;
/** What the developer typed: a captured prompt or slash command; capture switched off; a turn a
 *  background task started (injected); a prompt recorded but not shown (withheld); a cloud thread's turn, whose prompts stay in the
 *  cloud (not_recorded); or records no
 *  typed prompt started (none). `activity_id` names the prompt's own activity when one is shown;
 *  `truncated` says the list cut `text` (the activity holds the full text). Both are absent from an
 *  older CLI. */
export interface TimelinePrompt { state: typeof timelinePromptStates[number]; activity_id?: string; text?: string; truncated?: boolean; command?: string; args?: string }
/** `truncated` on a message or reply says the list cut its text; absent when it did not, or from an older CLI. */
export type TimelineEntry =
  | { kind: "message"; at: string; activity_id: string; text: string; truncated?: boolean }
  | { kind: "reply"; at: string; activity_id: string; text: string; truncated?: boolean }
  | { kind: "stop"; at: string; activity_id: string; question?: string; reached: boolean }
  | { kind: "could_not_review"; at: string; activity_id: string; flagged: number; reason?: string };
export interface TimelineSummary { actions: number; blocked: number; failed: number; denied: number; stops: number }
/** `omitted_messages` counts the turn's messages past the list's cap that `entries` leaves out
 *  (the earliest are kept); absent when none were, or from an older CLI. */
export interface TimelineTurnGroup extends TimelineGroupBase { kind: "turn"; prompt: TimelinePrompt; goal?: string; model?: string; entries: TimelineEntry[]; omitted_messages?: number; summary: TimelineSummary }
export interface TimelineMarkerGroup extends TimelineGroupBase { kind: "marker" }
export type TimelineGroup = TimelineTurnGroup | TimelineMarkerGroup;
export interface TimelineInstructionFile { path: string; memory_type?: string }
export interface TimelineEvidence {
  evidence_id: string;
  record: { ts: string; stage: string; provider?: string; session_ref?: string; lane?: string; err?: string; detail?: Record<string, unknown>; [key: string]: unknown };
  representation: { truncated: boolean; body_limit: number };
}
interface TimelineProvenance { archived?: true; backup_id?: string }
interface TimelineBase extends TimelineProvenance { schema_version: 1; projection_version: 1; session_ref: string }
interface TimelineSnapshotBase extends TimelineBase { snapshot: string }
interface TimelineV2Base extends TimelineProvenance { schema_version: 1; projection_version: 2; session_ref: string; snapshot: string }
export interface TimelineListDoc extends TimelineV2Base {
  mode: "list"; recorded_as_of: string; items: TimelineItem[]; groups: TimelineGroup[]; page: TimelinePage;
  session: { instruction_files: TimelineInstructionFile[]; decisions?: TimelineDecisions };
}
/** What Catalyst did about the session's actions. A missing number was not recorded, which is not 0. */
export interface TimelineDecisions { questions?: number; corrected?: number; stopped?: number; private?: boolean }
export interface TimelineActivityDoc extends TimelineV2Base {
  mode: "activity"; activity: TimelineItem; content: Record<string, TimelineContent>; facts: TimelineFact[];
  checks: TimelineGovernance[]; evidence: string[]; usage: TimelineUsage[]; timing: TimelineTiming[]; representation_truncated?: Record<string, boolean>;
  occurrences?: TimelineOccurrence[];
}
export interface TimelineEvidenceDoc extends TimelineSnapshotBase { mode: "evidence"; evidence: TimelineEvidence }
export interface TimelineRawDoc extends TimelineSnapshotBase { mode: "raw"; rows: TimelineEvidence[]; page: TimelinePage; coverage: TimelineCoverage }
export interface TimelineFreshDoc extends TimelineBase { mode: "raw_fresh"; read_at: string; rows: TimelineEvidence[]; page: { number: number; size: 10; has_more: boolean }; coverage: TimelineCoverage }
export interface TimelineTurnPrompt { state: "captured" | "capture_disabled" | "provider_unreported" | "not_recorded" | "unreadable"; value?: string; truncated?: boolean }
export interface TimelineTurn { turn_id: string; started_at?: string; prompt: TimelineTurnPrompt; tools: { name: string; count: number }[]; activity_ids: string[] }
export interface TimelineTurnsDoc extends TimelineSnapshotBase { mode: "turns"; turns: TimelineTurn[]; missing: string[] }
export interface TimelineSnapshotDoc extends TimelineSnapshotBase { mode: "snapshot"; valid: boolean; expired: boolean; has_new_evidence: boolean }
export type TimelineDoc = TimelineListDoc | TimelineActivityDoc | TimelineEvidenceDoc | TimelineRawDoc | TimelineFreshDoc | TimelineSnapshotDoc | TimelineTurnsDoc;

type Obj = Record<string, unknown>;
const obj = (v: unknown): v is Obj => typeof v === "object" && v !== null && !Array.isArray(v);
const text = (v: unknown, max = 4096): v is string => typeof v === "string" && new TextEncoder().encode(v).length <= max;
const integer = (v: unknown): v is number => typeof v === "number" && Number.isSafeInteger(v) && v >= 0;
const boolean = (v: unknown): v is boolean => typeof v === "boolean";
const list = (v: unknown, guard: (item: unknown) => boolean): v is unknown[] => Array.isArray(v) && v.every((item) => guard(item));
const dictionary = (v: unknown, guard: (item: unknown) => boolean) => obj(v) && Object.values(v).every((item) => guard(item));
const optional = (o: Obj, key: string, guard: (v: unknown) => boolean) => o[key] === undefined || guard(o[key]);
const member = (v: unknown, values: readonly string[]): v is string => typeof v === "string" && values.includes(v);
const scope = (v: unknown) => typeof v === "string" && /^sref1_[0-9a-f]{64}$/.test(v);
const activityID = (v: unknown) => typeof v === "string" && /^a1_[0-9a-f]{64}$/.test(v);
const evidenceID = (v: unknown) => typeof v === "string" && /^e1_[0-9a-f]{64}$/.test(v);
const opaque = (v: unknown) => text(v) && /^[A-Za-z0-9_-]+$/.test(v);
const instant = (v: unknown) => text(v, 64) && Number.isFinite(Date.parse(v));
const completeness = (v: unknown) => member(v, ["complete", "partial", "unknown"]);
const delivery = (v: unknown) => member(v, ["recorded_local", "accepted", "attempted", "queued", "failed", "unknown", "queue_refused"]);
const label = (v: unknown) => text(v, 128) && /^[A-Za-z0-9][A-Za-z0-9_.:/-]*$/.test(v);
const decisions = (v: unknown) => obj(v) && ["questions", "corrected", "stopped"].every((key) => optional(v, key, integer)) && optional(v, "private", boolean);
const keys = (o: Obj, allowed: string[]) => Object.keys(o).every((key) => allowed.includes(key));

function availability(v: unknown, withValue = false): boolean {
  if (!obj(v) || !member(v.state, ["captured", "capture_disabled", "provider_unreported", "not_recorded", "unreadable"]) || !optional(v, "bytes", integer)) return false;
  if (v.withheld_reason !== undefined && (v.state !== "not_recorded" || !member(v.withheld_reason, withheldReasons))) return false;
  if (v.state !== "captured") return v.value === undefined && v.redacted === undefined && v.truncated === undefined;
  return boolean(v.redacted) && boolean(v.truncated) && (withValue ? text(v.value, 512 << 10) : v.value === undefined);
}
function governance(v: unknown): boolean {
  return obj(v) && text(v.verdict, 128) && text(v.source, 128) && text(v.applied, 128) && boolean(v.emitted) && boolean(v.refused) &&
    optional(v, "write_state", (s) => member(s, ["not_rendered", "empty", "complete", "failed", "partial", "aborted"])) &&
    optional(v, "bytes_expected", integer) && optional(v, "bytes_written", integer) && optional(v, "evaluated_session_ref", scope);
}
function usage(v: unknown): boolean {
  return obj(v) && member(v.scope, ["call", "turn", "session", "evaluation", "unknown", "observation"]) &&
    ["input", "output", "total", "cache_read", "cache_creation"].every((k) => optional(v, k, integer));
}
function timing(v: unknown): boolean {
  return obj(v) && text(v.scope, 128) && text(v.unit, 32) && typeof v.value === "number" && Number.isFinite(v.value) && v.value >= 0;
}
const filled = (max: number) => (v: unknown) => text(v, max) && v !== "";
function marker(v: unknown): boolean {
  return obj(v) && member(v.kind, timelineMarkerKinds) && optional(v, "title", (s) => text(s, 512)) && optional(v, "trigger", filled(32)) &&
    optional(v, "file", filled(4096)) && optional(v, "decision", filled(128)) && optional(v, "reason", filled(128));
}
function holdDecision(v: unknown): boolean {
  if (!obj(v) || !member(v.outcome, timelineHoldDecisions)) return false;
  const developer = v.outcome === "developer_allow_once" || v.outcome === "developer_declined";
  return v.actor === (developer ? "developer" : "coding_agent") && optional(v, "reason", filled(4096)) &&
    optional(v, "reason_availability", filled(128)) && optional(v, "protection_bypass", boolean) &&
    optional(v, "confirmation", (how) => developer && (how === "system_prompt" || how === "unverified_chat"));
}
function holdOutcome(v: unknown): boolean {
  return obj(v) && optional(v, "source", (source) => source === "catalyst") &&
    optional(v, "final_decision", (decision) => decision === "allow") &&
    member(v.retry_execution, timelineRetryExecution) && optional(v, "decision", holdDecision);
}
function finding(v: unknown): boolean {
  return obj(v) && member(v.category, timelineFindingCategories) && optional(v, "rule_id", filled(128)) &&
    optional(v, "tool_output", boolean);
}
function item(v: unknown): boolean {
  return obj(v) && activityID(v.activity_id) && member(v.kind, timelineKinds) && member(v.source, timelineSources) && text(v.title, 512) &&
    optional(v, "preview", (s) => text(s, 512)) && optional(v, "preview_truncated", boolean) &&
    optional(v, "changed_files", (s) => Array.isArray(s) && s.length <= 500 && s.every(filled(512))) &&
    ["thread_id", "turn_id"].every((k) => optional(v, k, (s) => text(s, 512) && s !== "")) && optional(v, "occurred_at", instant) && instant(v.recorded_at) &&
    list(v.governance, governance) && member(v.execution, timelineResults) && list(v.delivery, delivery) && integer(v.evidence_count) &&
    dictionary(v.content_availability, availability) && dictionary(v.provenance, (ids) => list(ids, evidenceID)) && optional(v, "conflicts", (s) => list(s, text)) &&
    optional(v, "tool", filled(128)) && optional(v, "status", (s) => member(s, timelineStatuses)) && optional(v, "check_reason", filled(128)) && optional(v, "marker", marker) &&
    optional(v, "goal_check", goalCheck) && optional(v, "snapshot", snapshot) && optional(v, "more_snapshots", (s) => Array.isArray(s) && s.length <= 7 && s.every(snapshot)) &&
    optional(v, "snapshot_partial", boolean) && optional(v, "hold_outcome", holdOutcome) &&
    optional(v, "findings", (s) => Array.isArray(s) && s.length <= 16 && s.every(finding));
}
function snapshot(v: unknown): boolean {
  return obj(v) && typeof v.id === "string" && /^[0-9a-f]{12}$/.test(v.id) && integer(v.files) && keys(v, ["id", "files"]);
}
function occurrence(v: unknown): boolean {
  return obj(v) && filled(128)(v.occurrence_id) && filled(128)(v.check) && filled(256)(v.rule) && filled(64)(v.action) && boolean(v.marked_wrong) &&
    keys(v, ["occurrence_id", "check", "rule", "action", "marked_wrong"]);
}
function goalCheck(v: unknown): boolean {
  return obj(v) && member(v.state, timelineGoalCheckStates) && optional(v, "goal", (g) => member(g, ["ok", "breaks", "unsure"])) &&
    optional(v, "rules_broken", (n) => integer(n) && n > 0) && optional(v, "code", label);
}
const PROSE = 64 << 10;
function entry(v: unknown): boolean {
  if (!obj(v) || !instant(v.at) || !activityID(v.activity_id)) return false;
  switch (v.kind) {
    case "message": case "reply": return text(v.text, PROSE) && optional(v, "truncated", boolean);
    case "stop": return boolean(v.reached) && optional(v, "question", (s) => text(s, PROSE));
    case "could_not_review": return integer(v.flagged) && optional(v, "reason", filled(128));
    default: return false;
  }
}
function prompt(v: unknown): boolean {
  if (!obj(v) || !member(v.state, timelinePromptStates) || !optional(v, "command", filled(256)) || !optional(v, "args", (s) => text(s, PROSE)) ||
    !optional(v, "activity_id", activityID)) return false;
  // Only a captured prompt carries what the developer typed, and only its text can have been cut. A
  // slash command's name is structural, and its arguments come with whatever state when they were
  // captured on their own.
  return v.state === "captured" ? optional(v, "text", (s) => text(s, PROSE)) && optional(v, "truncated", boolean) : v.text === undefined && v.truncated === undefined;
}
function group(v: unknown): boolean {
  if (!obj(v) || !list(v.activity_ids, activityID) || !boolean(v.continued_before) || !boolean(v.continued_after) ||
    !optional(v, "turn_id", (s) => text(s, 512)) || !optional(v, "thread_id", (s) => text(s, 512))) return false;
  if (v.kind === "marker") return true;
  const s = v.summary;
  return v.kind === "turn" && prompt(v.prompt) && optional(v, "goal", (g) => text(g, PROSE)) && optional(v, "model", filled(128)) && list(v.entries, entry) &&
    optional(v, "omitted_messages", (n) => integer(n) && n > 0) && obj(s) && ["actions", "blocked", "failed", "denied", "stops"].every((k) => integer(s[k]));
}
const instructionFile = (v: unknown) => obj(v) && filled(4096)(v.path) && optional(v, "memory_type", filled(128));
function fact(v: unknown): boolean {
  return obj(v) && evidenceID(v.evidence_id) && optional(v, "tool", label) && optional(v, "model", label) && optional(v, "governance", governance) &&
    optional(v, "execution", (s) => member(s, timelineResults)) && optional(v, "delivery", delivery) && optional(v, "usage", usage) && optional(v, "timing", timing) &&
    optional(v, "content", (c) => dictionary(c, (f) => availability(f, true))) && optional(v, "representation_truncated", (f) => dictionary(f, boolean));
}
// The CLI resolves session membership. Raw records preserve their producer
// scope, which may be a verified worktree continuation of the selected view.
function evidence(v: unknown): boolean {
  return obj(v) && evidenceID(v.evidence_id) && obj(v.record) && instant(v.record.ts) && text(v.record.stage, 512) &&
    optional(v.record, "session_ref", scope) &&
    optional(v.record, "correlation", (c) => obj(c) && optional(c, "session_context_ref", scope)) &&
    obj(v.representation) && boolean(v.representation.truncated) && integer(v.representation.body_limit) && v.representation.body_limit <= (512 << 10);
}
function coverage(v: unknown): boolean {
  return obj(v) && completeness(v.completeness) && list(v.gaps, text) && optional(v, "retained_from", instant) && optional(v, "retained_until", instant);
}
function page(v: unknown): boolean { return obj(v) && v.size === 25 && integer(v.total) && (v.next_cursor === "" || opaque(v.next_cursor)) && optional(v, "previous_cursor", opaque); }

function turn(v: unknown): boolean {
  if (!obj(v) || !text(v.turn_id, 512) || v.turn_id === "" || !optional(v, "started_at", instant) || !list(v.activity_ids, activityID)) return false;
  const p = v.prompt;
  if (!obj(p) || !member(p.state, ["captured", "capture_disabled", "provider_unreported", "not_recorded", "unreadable"]) || !optional(p, "truncated", boolean)) return false;
  // Only a captured prompt may carry text, and never more than the excerpt length.
  if (p.state === "captured" ? !text(p.value, 1024) : p.value !== undefined) return false;
  return list(v.tools, (t) => obj(t) && text(t.name, 128) && integer(t.count) && t.count > 0);
}
/** Which side is behind when a timeline document's projection is not the one this app reads for
 *  its mode: "app" when the CLI writes a newer projection, "cli" otherwise. */
export function timelineSkew(v: unknown): "app" | "cli" {
  if (!obj(v) || typeof v.mode !== "string" || !integer(v.projection_version)) return "cli";
  const expected = timelineProjections[v.mode];
  return expected !== undefined && v.projection_version > expected ? "app" : "cli";
}
export function isTimeline(v: unknown): v is TimelineDoc {
  if (!obj(v) || v.schema_version !== 1 || typeof v.mode !== "string" || v.projection_version !== timelineProjections[v.mode] || !scope(v.session_ref)) return false;
  // Any mode may report that it answered from a stale read index.
  if (!optional(v, "index", isIndexState)) return false;
  if (v.archived !== undefined || v.backup_id !== undefined) {
    if (v.archived !== true || typeof v.backup_id !== "string" || !/^[A-Za-z0-9_.-]{1,128}$/.test(v.backup_id)) return false;
  }
  const common = ["schema_version", "projection_version", "session_ref", "mode", "index", "archived", "backup_id"];
  if (v.mode === "raw_fresh") return keys(v, [...common, "read_at", "rows", "page", "coverage"]) && instant(v.read_at) && list(v.rows, (r) => evidence(r)) && v.rows.length <= 10 &&
    obj(v.page) && integer(v.page.number) && v.page.number > 0 && v.page.size === 10 && boolean(v.page.has_more) && coverage(v.coverage);
  if (!opaque(v.snapshot)) return false;
  common.push("snapshot");
  switch (v.mode) {
    case "list":
      return keys(v, [...common, "recorded_as_of", "items", "groups", "page", "session"]) && instant(v.recorded_as_of) && list(v.items, item) && v.items.length <= 25 &&
        list(v.groups, group) && page(v.page) && obj(v.session) && list(v.session.instruction_files, instructionFile) && optional(v.session, "decisions", decisions);
    case "activity":
      return keys(v, [...common, "activity", "content", "facts", "checks", "evidence", "usage", "timing", "representation_truncated", "occurrences"]) && item(v.activity) &&
        dictionary(v.content, (c) => availability(c, true)) && list(v.facts, fact) && list(v.checks, governance) && list(v.evidence, evidenceID) &&
        list(v.usage, usage) && list(v.timing, timing) && optional(v, "representation_truncated", (f) => dictionary(f, boolean)) &&
        optional(v, "occurrences", (o) => list(o, occurrence) && o.length <= 8);
    case "evidence": return keys(v, [...common, "evidence"]) && evidence(v.evidence);
    case "raw": return keys(v, [...common, "rows", "page", "coverage"]) && list(v.rows, (r) => evidence(r)) && v.rows.length <= 25 && page(v.page) && coverage(v.coverage);
    case "turns":
      return keys(v, [...common, "turns", "missing"]) && list(v.missing, (s) => text(s, 512)) && v.missing.length <= 100 && list(v.turns, turn) && v.turns.length <= 100;
    case "snapshot": return keys(v, [...common, "valid", "expired", "has_new_evidence"]) && boolean(v.valid) && boolean(v.expired) && v.valid !== v.expired && boolean(v.has_new_evidence) && (v.valid || !v.has_new_evidence);
    default: return false;
  }
}
export const isTimelineList = (v: unknown): v is TimelineListDoc => isTimeline(v) && v.mode === "list";
export const isTimelineActivity = (v: unknown): v is TimelineActivityDoc => isTimeline(v) && v.mode === "activity";
export const isTimelineEvidence = (v: unknown): v is TimelineEvidenceDoc => isTimeline(v) && v.mode === "evidence";
