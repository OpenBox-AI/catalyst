import type {
  TimelineActivityDoc, TimelineContent, TimelineEntry, TimelineGovernance, TimelineGroup, TimelineInstructionFile, TimelineItem,
  TimelineListDoc, TimelineMarker, TimelinePrompt, TimelineStatus, TimelineSummary, TimelineTurnGroup,
} from "../cli/timeline-types";

/** Contract-v2 timeline documents for screen tests and visual fixtures, built the way the CLI writes them. */
export const TIMELINE_REF = `sref1_${"a".repeat(64)}`;
export const TIMELINE_SNAPSHOT = "snapshot_one";

export const activityId = (n: number) => `a1_${n.toString(16).padStart(64, "0")}`;
const evidenceId = (n: number) => `e1_${n.toString(16).padStart(64, "0")}`;

export function check(verdict: string, overrides: Partial<TimelineGovernance> = {}): TimelineGovernance {
  const block = ["block", "deny", "halt"].includes(verdict.toLowerCase());
  return { verdict, source: "evaluate", applied: verdict.toLowerCase(), emitted: true, refused: block, write_state: "complete", ...overrides };
}

const VERDICT: Partial<Record<TimelineStatus, string>> = {
  halted: "halt", block_not_applied: "block", conflicting: "block", blocked: "block", held: "require_approval", failed: "allow",
  warning: "warn", unknown: "mystery", not_checked: "not_checked", ok: "allow",
};

export function action(n: number, at: string, tool: string, preview: string | undefined, status?: TimelineStatus, overrides: Partial<TimelineItem> = {}): TimelineItem {
  const verdict = status && VERDICT[status];
  return {
    activity_id: activityId(n), kind: "tool", source: "hook", title: `Tool: ${tool}`, tool,
    ...(preview === undefined ? {} : { preview }),
    turn_id: "turn-1", thread_id: "thread-1", occurred_at: at, recorded_at: at,
    governance: verdict ? [check(verdict)] : [],
    execution: status === "failed" ? "failed" : status === "blocked" ? "prevented" : status === "ok" ? "succeeded" : "result_received",
    delivery: [], evidence_count: 1,
    content_availability: preview === undefined ? {} : { input: { state: "captured", redacted: false, truncated: false } },
    provenance: { [`tool:${tool}`]: [evidenceId(n)] },
    ...(status ? { status } : {}),
    ...overrides,
  };
}

export function markerItem(n: number, at: string, marker: TimelineMarker): TimelineItem {
  return {
    activity_id: activityId(n), kind: "lifecycle", source: "hook", title: `Session ${marker.kind}`, occurred_at: at, recorded_at: at,
    governance: [], execution: "unreported", delivery: [], evidence_count: 1, content_availability: {}, provenance: {}, marker,
  };
}

const NO_SUMMARY: TimelineSummary = { actions: 0, blocked: 0, failed: 0, denied: 0, stops: 0 };

export function turn(items: TimelineItem[], fields: { prompt?: TimelinePrompt; goal?: string; model?: string; entries?: TimelineEntry[]; summary?: Partial<TimelineSummary>; continued_before?: boolean; continued_after?: boolean; turn_id?: string } = {}): TimelineTurnGroup {
  const actions = items.filter((i) => !i.marker);
  return {
    kind: "turn", turn_id: fields.turn_id ?? "turn-1", thread_id: "thread-1", activity_ids: items.map((i) => i.activity_id),
    continued_before: fields.continued_before ?? false, continued_after: fields.continued_after ?? false,
    prompt: fields.prompt ?? { state: "captured", text: "Tidy the timeline" },
    ...(fields.goal ? { goal: fields.goal } : {}), ...(fields.model ? { model: fields.model } : {}),
    entries: fields.entries ?? [],
    summary: { ...NO_SUMMARY, actions: actions.length, ...fields.summary },
  };
}

export function markerGroup(item: TimelineItem): TimelineGroup {
  return { kind: "marker", activity_ids: [item.activity_id], continued_before: false, continued_after: false };
}

export function listDoc(groups: TimelineGroup[], items: TimelineItem[], overrides: Partial<TimelineListDoc> = {}, instructionFiles: TimelineInstructionFile[] = []): TimelineListDoc {
  return {
    schema_version: 1, projection_version: 2, mode: "list", session_ref: TIMELINE_REF, snapshot: TIMELINE_SNAPSHOT,
    recorded_as_of: "2026-11-18T23:30:00Z", page: { size: 25, total: items.length, next_cursor: "" },
    session: { instruction_files: instructionFiles }, groups, items, ...overrides,
  };
}

export function captured(value: string): TimelineContent {
  return { state: "captured", value, redacted: false, truncated: false };
}

export function activityDoc(item: TimelineItem, content: Record<string, TimelineContent> = {}, overrides: Partial<TimelineActivityDoc> = {}): TimelineActivityDoc {
  return {
    schema_version: 1, projection_version: 2, mode: "activity", session_ref: TIMELINE_REF, snapshot: TIMELINE_SNAPSHOT,
    activity: item, content, facts: [], checks: item.governance, evidence: [], usage: [], timing: [], ...overrides,
  };
}
