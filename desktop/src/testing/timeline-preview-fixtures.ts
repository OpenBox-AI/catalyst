import type {
  TimelineActivityDoc, TimelineContent, TimelineEntry, TimelineGovernance, TimelineGroup, TimelineInstructionFile, TimelineItem,
  TimelineListDoc, TimelineMarker, TimelinePrompt, TimelineResult, TimelineStatus, TimelineSummary,
} from "../cli/timeline-types";
import { targetOf, toolLabel } from "../screens/timeline-actions";
import data from "./timeline-preview-sessions.json";

// Synthetic sessions exercise paging, search and decisions.
type RawItem = { at: string; tool: string; input: string; execution: string; checks: [string, string, boolean][]; status?: string; check_reason?: string; output?: string; reason?: string };
/** `full` is the stored text behind an entry the list cut, which its activity's detail serves. */
type RawEntry = (TimelineEntry extends infer E ? E extends TimelineEntry ? Omit<E, "activity_id"> : never : never) & { full?: string };
/** `prompt_full` is the stored prompt behind one the list cut, which the prompt's own activity serves. */
type RawTurn = { kind: "turn"; at: string; prompt: TimelinePrompt; prompt_full?: string; goal?: string; model?: string; entries: RawEntry[]; omitted_messages?: number; summary: TimelineSummary; items: RawItem[] };
type RawMarker = { kind: "marker"; at: string; marker: TimelineMarker };
type RawSession = { instruction_files: TimelineInstructionFile[]; groups: (RawTurn | RawMarker)[] };

const SESSIONS = (data as { sessions: RawSession[] }).sessions;
/** Synthetic file protection decision. */
export const SESSION_RULE_BLOCK = {
  session: 1, turn: 2, after: 19,
  item: {
    at: "2025-01-01T00:04:00+00:00", tool: "Write", input: '{"file_path":"$ROOT/.env","content":"OPENBOX_DEBUG=1\\n"}',
    execution: "prevented", status: "blocked", checks: [["deny", "local_constraints", true]],
    reason: "OpenBox blocked this call: .env files are protected in this session. Session file protection is active; the developer can review or remove the preset in OpenBox Desktop or their own terminal.",
  } satisfies RawItem,
};
/** Adds the session-rule block to a fresh copy of its session, keeping the turn's counts true. */
function withSessionRuleBlock(index: number, root: string, session: RawSession): RawSession {
  if (index !== SESSION_RULE_BLOCK.session) return session;
  const turn = session.groups[SESSION_RULE_BLOCK.turn];
  if (turn?.kind !== "turn") throw new Error("preview data: the session-rule block's turn is missing");
  const { item } = SESSION_RULE_BLOCK;
  turn.items.splice(SESSION_RULE_BLOCK.after + 1, 0, { ...item, checks: [...item.checks], input: item.input.replaceAll("$ROOT", root) });
  turn.summary = { ...turn.summary, actions: turn.summary.actions + 1, blocked: turn.summary.blocked + 1 };
  return session;
}

/** The caps the CLI cuts conversation text at (`internal/timeline/display.go`), and the bounded body an
 *  activity read serves without `--bodies` (`openbox timeline`'s default body limit). */
export const TEXT_CAPS = { prompt: 2048, message: 1024, reply: 2048, messages: 50, detail: 8192 } as const;
/** The list's prompt text: whitespace collapsed to single spaces (`cleanTextCut`), then cut. ASCII only. */
const listPrompt = (full: string) => full.split(/\s+/).filter(Boolean).join(" ").slice(0, TEXT_CAPS.prompt);
const clock = (seconds: number) => `2025-01-01T00:${String(5 + Math.floor(seconds / 60)).padStart(2, "0")}:${String(seconds % 60).padStart(2, "0")}+00:00`;
const PROMPT_FULL = [
  "Draft the release notes for 1.4.0 from what merged into feat/desktop-app since 1.3.0.",
  ...Array.from({ length: 24 }, (_, i) => `- Point ${i + 1}: group the changes by the screen a developer sees first, name each change the way the app labels it, link the pull request, and leave out internal refactors that nobody can see.`),
  "End with the upgrade steps, and keep the whole draft in plain words.",
].join("\n");
const MESSAGE_LONG = `Reading the merged pull requests in order. ${"Each one names the screen it changed, the behaviour before and after, and the tests that cover it, so the notes can say what a developer will notice. ".repeat(10)}That is enough to group them.`;
const REPLY_FULL = [
  "## Release notes for 1.4.0",
  ...Array.from({ length: 24 }, (_, i) => [
    `### Change ${i + 1}`,
    `The conversation now explains change ${i + 1} in the words the app uses, so a developer can find it on screen without reading the code that made it.`,
    "- What you see: the screen keeps its layout, and the new detail sits where the old one was.",
    "- Why it matters: decisions read the same in the list, the detail and the saved evidence.",
    "- How to try it: open a session, choose an action, and read its detail from top to bottom.",
  ].join("\n")),
  "## Upgrading",
  "Install the new app over the old one; nothing else changed since 1.3.0.",
  "That is the whole draft, ending with the upgrade steps.",
].join("\n\n");
/** Exercise long messages and pagination. */
export const CUT_TEXT = {
  session: 2,
  prompt: PROMPT_FULL, message: MESSAGE_LONG, reply: REPLY_FULL, omitted: 12,
  turn: {
    kind: "turn", at: clock(0), model: "claude-opus-5-5",
    prompt: { state: "captured", text: listPrompt(PROMPT_FULL), truncated: true }, prompt_full: PROMPT_FULL,
    entries: [
      ...Array.from({ length: TEXT_CAPS.messages }, (_, i): RawEntry => i === 2
        ? { kind: "message", at: clock(2 + i * 3), text: MESSAGE_LONG.slice(0, TEXT_CAPS.message), truncated: true, full: MESSAGE_LONG }
        : { kind: "message", at: clock(2 + i * 3), text: `Checked pull request ${i + 1} of ${TEXT_CAPS.messages + 12}.` }),
      { kind: "reply", at: clock(230), text: REPLY_FULL.slice(0, TEXT_CAPS.reply), truncated: true, full: REPLY_FULL },
    ],
    omitted_messages: 12,
    summary: { actions: 3, blocked: 0, failed: 0, denied: 0, stops: 0 },
    items: [
      { at: clock(1), tool: "Bash", input: "git log --merges --oneline v1.3.0..feat/desktop-app", execution: "succeeded", checks: [["ALLOW", "evaluate", false]], status: "ok" },
      { at: clock(160), tool: "Read", input: '{"file_path":"$ROOT/CHANGELOG.md"}', execution: "succeeded", checks: [["ALLOW", "catalyst", true]], status: "not_checked", check_reason: "Goal check could not decide" },
      { at: clock(220), tool: "Write", input: '{"file_path":"$ROOT/docs/release-notes-1.4.0.md"}', execution: "not_observed", checks: [], status: "reminded" },
    ],
  } satisfies RawTurn,
};
/** Appends the cut-text turn to a fresh copy of its session. */
function withCutText(index: number, root: string, session: RawSession): RawSession {
  if (index !== CUT_TEXT.session) return session;
  session.groups.push(JSON.parse(JSON.stringify(CUT_TEXT.turn).replaceAll("$ROOT", root)) as RawTurn);
  return session;
}
export const PREVIEW_SESSION_COUNT = SESSIONS.length;
const SNAPSHOT = "visual_snapshot";
const PAGE_SIZE = 25;
const line = (doc: unknown) => [JSON.stringify(doc)];
const hex = (session: number, n: number) => `${(session + 1).toString(16)}${n.toString(16).padStart(6, "0")}`.padStart(64, "0");

function governance([verdict, source, reached]: [string, string, boolean]): TimelineGovernance {
  const refusing = ["deny", "block", "halt"].includes(verdict.toLowerCase());
  return { verdict, source, applied: verdict.toLowerCase(), emitted: reached, refused: reached && refusing, write_state: reached ? "complete" : "not_rendered" };
}

/** `records` are the activities with no list row (a cut prompt, message or reply) that a detail can open. */
type Built = { list: { group: TimelineGroup; items: TimelineItem[] }[]; details: Map<string, Record<string, TimelineContent>>; records: Map<string, TimelineItem>; files: TimelineInstructionFile[]; last: string };

/** The session's whole conversation, before paging or filtering. */
function build(index: number, root: string): Built {
  const copy = JSON.parse(JSON.stringify(SESSIONS[index]).replaceAll("$ROOT", root)) as RawSession;
  const session = withCutText(index, root, withSessionRuleBlock(index, root, copy));
  let n = 0;
  const id = () => `a1_${hex(index, ++n)}`;
  const captured = (value: string): TimelineContent => ({ state: "captured", value, redacted: false, truncated: false });
  const details = new Map<string, Record<string, TimelineContent>>();
  const records = new Map<string, TimelineItem>();
  /** The activity a cut text was read from, as the CLI projects it: its kind, its title, and the full text as its content. */
  function record(turnId: string, at: string, kind: "prompt" | "message" | "output", full: string): string {
    const activityId = id();
    const name = kind;
    const [itemKind, title] = kind === "prompt" ? ["prompt", "Prompt submitted"] as const : kind === "message" ? ["observation", "Recorded observation"] as const : ["model", "Model activity"] as const;
    // The CLI previews the first of prompt, input, goal, statement, reason or output; a message has none.
    const preview = kind === "message" ? {} : { preview: full.slice(0, 512), preview_truncated: full.length > 512 };
    records.set(activityId, {
      activity_id: activityId, kind: itemKind, source: "hook", title, thread_id: "thread-1", turn_id: turnId, occurred_at: at, recorded_at: at,
      governance: [], execution: "unreported", delivery: [], evidence_count: 1, content_availability: { [name]: { state: "captured", redacted: false, truncated: false } }, provenance: {}, ...preview,
    });
    details.set(activityId, { [name]: captured(full) });
    return activityId;
  }
  const list = session.groups.map((raw, g) => {
    if (raw.kind === "marker") {
      const item: TimelineItem = { activity_id: id(), kind: "lifecycle", source: "hook", title: "Session lifecycle", occurred_at: raw.at, recorded_at: raw.at, governance: [], execution: "unreported", delivery: [], evidence_count: 1, content_availability: {}, provenance: {}, marker: raw.marker };
      return { group: { kind: "marker" as const, activity_ids: [item.activity_id], continued_before: false, continued_after: false }, items: [item] };
    }
    const turnId = `turn-${g + 1}`;
    const items = raw.items.map((r): TimelineItem => {
      const item: TimelineItem = {
        activity_id: id(), kind: "tool", source: "hook", title: `Tool: ${r.tool}`, tool: r.tool, preview: r.input, thread_id: "thread-1", turn_id: turnId,
        occurred_at: r.at, recorded_at: r.at, governance: r.checks.map(governance), execution: r.execution as TimelineResult, delivery: [], evidence_count: 1,
        content_availability: { input: { state: "captured", redacted: false, truncated: false } }, provenance: {},
        ...(r.check_reason && { check_reason: r.check_reason }),
        ...(r.status ? { status: r.status as TimelineStatus } : {}),
      };
      details.set(item.activity_id, { input: captured(r.input), ...(r.output ? { output: captured(r.output) } : {}), ...(r.reason ? { reason: captured(r.reason) } : {}) });
      return item;
    });
    const prompt: TimelinePrompt = raw.prompt_full ? { ...raw.prompt, activity_id: record(turnId, raw.at, "prompt", raw.prompt_full) } : raw.prompt;
    const group: TimelineGroup = {
      kind: "turn", turn_id: turnId, thread_id: "thread-1", activity_ids: [], continued_before: false, continued_after: false,
      prompt, ...(raw.goal ? { goal: raw.goal } : {}), ...(raw.model ? { model: raw.model } : {}),
      entries: raw.entries.map(({ full, ...e }) => ({ ...e, activity_id: full !== undefined && (e.kind === "message" || e.kind === "reply") ? record(turnId, e.at, e.kind === "reply" ? "output" : "message", full) : id() }) as TimelineEntry),
      ...(raw.omitted_messages ? { omitted_messages: raw.omitted_messages } : {}), summary: raw.summary,
    };
    return { group, items };
  });
  const last = list.flatMap((g) => g.items).map((i) => i.recorded_at).sort().at(-1) ?? "2025-01-01T00:00:00Z";
  return { list, details, records, files: session.instruction_files, last };
}

const isAttention = (item: TimelineItem) => !!item.status && !["ok", "allowed", "reminded", "not_checked"].includes(item.status);
/** The CLI's verdict buckets (internal/timeline/query.go verdictFilter). */
function verdictBucket(verdict: string): string {
  const v = verdict.toLowerCase();
  return v === "allow" ? "allow" : v === "warn" || v === "notify" ? "warn" : v === "block" || v === "deny" ? "block" : v === "hold" || v === "ask" ? "hold" : v === "halt" ? "halt" : "unknown";
}

/** The list filters the CLI applies (internal/timeline/query.go matches), as `--kind` etc. name them. */
type ListFilters = { kind?: string; verdict?: string; source?: string; result?: string };

function matchesFilters(i: TimelineItem, f: ListFilters): boolean {
  if (f.kind && i.kind !== f.kind) return false;
  if (f.source && i.source !== f.source && !(i.provenance?.[`source:${f.source}`]?.length)) return false;
  if (f.result) {
    const result = i.execution === "result_received" ? "unreported" : i.execution === "started" ? "not_observed" : i.execution;
    if (result !== f.result) return false;
  }
  if (f.verdict === "block") return i.status === "blocked" || i.status === "halted";
  if (f.verdict === "hold" && i.status === "held") return true;
  if (f.verdict === "warn" && i.findings?.length) return true;
  if (f.verdict) {
    const governance = i.governance ?? [];
    if (!(governance.length === 0 && !i.findings?.length && f.verdict === "unknown") &&
        !governance.some((g) => verdictBucket(g.verdict) === f.verdict)) return false;
  }
  return true;
}

function filtered(built: Built, attention: boolean, query: string, filters: ListFilters = {}): Built["list"] {
  const narrowed = Object.values(filters).some(Boolean);
  return built.list.flatMap(({ group, items }) => {
    let kept = items;
    if (narrowed) kept = kept.filter((i) => matchesFilters(i, filters));
    if (attention) kept = kept.filter(isAttention);
    if (query) kept = kept.filter((i) => !i.marker && `${toolLabel(i.tool ?? i.title)} ${targetOf(i.preview)}`.toLowerCase().includes(query));
    const stops = attention && group.kind === "turn" && group.entries.some((e) => e.kind === "stop" || e.kind === "could_not_review");
    if (attention || query || narrowed) return kept.length || stops ? [{ group, items: kept }] : [];
    return [{ group, items }];
  });
}

/** Which lines a read covers, as [start, end) over the filtered conversation; a cursor names one. */
type Window = [number, number];
const cursorOf = ([start, end]: Window) => `lines_${start}_${end}`;

function page(built: Built, groups: Built["list"], [start, end]: Window, sessionRef: string): TimelineListDoc {
  const all = groups.flatMap(({ group, items }) => items.map((item) => ({ group, item })));
  const position = new Map(all.map(({ item }, i) => [item.activity_id, i]));
  const at = (item: TimelineItem) => position.get(item.activity_id) ?? 0;
  // A turn kept only for its stop rides with the last item before it; the newest page keeps any after.
  const holds = (p: number) => p >= start && (p < end || end === all.length);
  const onPage = groups.flatMap(({ group, items }, index) => {
    const here = items.filter((item) => at(item) >= start && at(item) < end);
    if (!here.length && (items.length > 0 || !holds(lineBefore(groups, index, at)))) return [];
    return [{ group: { ...group, activity_ids: here.map((item) => item.activity_id), continued_before: items.some((item) => at(item) < start), continued_after: items.some((item) => at(item) >= end) }, items: here }];
  });
  return {
    schema_version: 1, projection_version: 2, mode: "list", session_ref: sessionRef, snapshot: SNAPSHOT, recorded_as_of: built.last,
    page: {
      size: PAGE_SIZE, total: all.length, next_cursor: end < all.length ? cursorOf([end, Math.min(end + PAGE_SIZE, all.length)]) : "",
      ...(start > 0 ? { previous_cursor: cursorOf([Math.max(0, start - PAGE_SIZE), start]) } : {}),
    },
    session: { instruction_files: built.files }, groups: onPage.map((g) => g.group), items: onPage.flatMap((g) => g.items),
  };
}
/** The position of the last item before an item-less group, else the first line. */
function lineBefore(groups: Built["list"], index: number, at: (item: TimelineItem) => number): number {
  const before = groups.slice(0, index).flatMap((g) => g.items).at(-1);
  return before ? at(before) : 0;
}
function windowOf(args: string[], cursor: string | undefined, total: number): Window {
  const named = /^lines_(\d+)_(\d+)$/.exec(cursor ?? "");
  if (named) return [Number(named[1]), Number(named[2])];
  return args.includes("--from-end") ? [Math.max(0, total - PAGE_SIZE), total] : [0, Math.min(PAGE_SIZE, total)];
}

/** The documents `openbox timeline` would print for this preview session, or undefined for an argv it would refuse. */
export function previewTimelineLines(args: string[], stdin: string | undefined, session: { index: number; root: string }): string[] | undefined {
  const sessionRef = args[2];
  if (args[0] !== "timeline" || args[1] !== "--session-ref" || !sessionRef || !SESSIONS[session.index]) return undefined;
  const flag = (name: string) => { const i = args.indexOf(name); return i < 0 ? undefined : args[i + 1]; };
  const built = build(session.index, session.root);
  const checked = flag("--check-snapshot");
  if (checked) return line({ schema_version: 1, projection_version: 1, mode: "snapshot", session_ref: sessionRef, snapshot: checked, valid: checked === SNAPSHOT, expired: checked !== SNAPSHOT, has_new_evidence: false });
  if (args.includes("--raw")) return line({ schema_version: 1, projection_version: 1, mode: "raw", session_ref: sessionRef, snapshot: SNAPSHOT, rows: [], page: { size: PAGE_SIZE, total: 0, next_cursor: "" }, coverage: { completeness: "complete", gaps: [] } });
  const activity = flag("--activity-id");
  if (activity) {
    const item = built.list.flatMap((g) => g.items).find((i) => i.activity_id === activity) ?? built.records.get(activity);
    if (!item) return line({ schema_version: 1, event: "error", code: "activity_not_found", message: "activity not found" });
    // Without --bodies the CLI serves each captured field's first 8 KiB and says which it shortened.
    const bodies = args.includes("--bodies");
    const shortened: Record<string, boolean> = {};
    const content = Object.fromEntries(Object.entries(built.details.get(activity) ?? {}).map(([name, field]) => {
      if (bodies || field.value === undefined || field.value.length <= TEXT_CAPS.detail) return [name, field];
      shortened[name] = true;
      return [name, { ...field, value: field.value.slice(0, TEXT_CAPS.detail) }];
    }));
    const doc: TimelineActivityDoc = {
      schema_version: 1, projection_version: 2, mode: "activity", session_ref: sessionRef, snapshot: SNAPSHOT, activity: item, content, facts: [], checks: item.governance, evidence: [], usage: [], timing: [],
      ...(Object.keys(shortened).length ? { representation_truncated: shortened } : {}),
    };
    return line(doc);
  }
  const query = args.includes("--query-stdin") ? String((JSON.parse(stdin ?? "{}") as { query?: unknown }).query ?? "").trim().toLowerCase() : "";
  const groups = filtered(built, args.includes("--attention"), query, { kind: flag("--kind"), verdict: flag("--verdict"), source: flag("--source"), result: flag("--result") });
  const total = groups.reduce((n, g) => n + g.items.length, 0);
  return line(page(built, groups, windowOf(args, flag("--cursor"), total), sessionRef));
}
