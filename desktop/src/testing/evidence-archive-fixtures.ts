// Visual acceptance fixtures only: nothing is written to disk and no real evidence is read.
import type { TimelineActivityDoc } from "../cli/timeline-types";

/** `trace.ArchiveBudgetBytes`: the space the CLI keeps for saved evidence. */
const BUDGET_BYTES = 1 << 30;
const SCOPE = /^sref1_[a-f0-9]{64}$/;

type Bundle = {
  schema_version: 1; id: string; saved_at: string; session_ref: string; source_kind: "activity"; source_id: string;
  completeness: "complete" | "partial"; missing_parts: string[]; data: unknown;
};
type Request = { session_ref?: unknown; snapshot?: unknown; activity_id?: unknown; id?: unknown };
/** What one `openbox evidence <verb> --json` run prints, and how it exits. */
export type EvidenceReply = { lines: string[]; code: number };
/** The activity document `openbox timeline --activity-id` serves for a session's view. */
export type ReadActivity = (sessionRef: string, snapshot: string, activityId: string) => TimelineActivityDoc | undefined;

const line = (body: Record<string, unknown>) => JSON.stringify({ schema_version: 1, ...body });
const failure = (code: string, message: string): EvidenceReply => ({ lines: [line({ event: "error", code, message })], code: 1 });
const text = (v: unknown): v is string => typeof v === "string" && v !== "";

/**
 * What the CLI writes into a saved activity's `missing_parts` (`preserveActivity`, cmd/openbox/evidence.go):
 * content the read shortened, and source content that was not captured. The fixture keeps no raw
 * observations, so the CLI's partial-observations note never applies.
 */
function missingParts(doc: TimelineActivityDoc): string[] {
  const missing = Object.values(doc.representation_truncated ?? {}).some(Boolean) ? ["Some displayed content was truncated."] : [];
  const gaps = Object.entries(doc.content).flatMap(([name, field]) => field.state !== "captured" ? [`Source ${name} was ${field.state}.`] : field.truncated ? [`Source ${name} was truncated when recorded.`] : []);
  if (Object.keys(doc.content).length === 0) gaps.push("No source content was recorded for this activity.");
  return [...missing, ...gaps.sort()];
}

/** The record the activity was read from, in the trace's shape, so a saved bundle reads like the CLI's. */
function recordOf(doc: TimelineActivityDoc) {
  const { activity } = doc;
  return {
    ts: activity.recorded_at, occurred_at: activity.occurred_at ?? activity.recorded_at, provider: "claude-code", session_ref: doc.session_ref, stage: "activity.observed",
    activity: { version: 1, kind: activity.kind, source: activity.source, ...(activity.tool ? { tool: activity.tool } : {}), execution: activity.execution, content_availability: activity.content_availability },
    correlation: { ...(activity.thread_id ? { thread_id: activity.thread_id } : {}), ...(activity.turn_id ? { turn_id: activity.turn_id } : {}) },
    detail: { content: doc.content },
  };
}

/**
 * An in-memory `openbox evidence` store: `preserve` saves the activity the timeline serves, and
 * `list`, `show` and `delete` read and remove what was saved, with the CLI's request rules and
 * document shapes (cmd/openbox/evidence.go, internal/trace/archive.go). It lasts until the page reloads.
 * Returns undefined for an argv that is not an evidence verb.
 */
export function evidenceArchive(readActivity: ReadActivity, now: () => Date = () => new Date()) {
  const saved: { bundle: Bundle; bytes: number }[] = [];
  let next = 0;
  return (args: string[], stdin: string | undefined): EvidenceReply | undefined => {
    const [command, verb, ...rest] = args;
    if (command !== "evidence" || !verb || !["preserve", "list", "show", "delete"].includes(verb)) return undefined;
    const refused = failure("invalid_request", "use evidence preserve|list|show|delete --json with one scoped JSON object on stdin");
    let parsed: unknown;
    try { parsed = JSON.parse(stdin ?? ""); } catch { return refused; }
    if (typeof parsed !== "object" || parsed === null || Array.isArray(parsed) || rest.length > 0) return refused;
    const request: Request = parsed;
    // The CLI decodes into a Go struct: an absent field is "", one of another type is refused.
    if (!Object.values(request).every((v) => typeof v === "string") || !Object.keys(request).every((k) => ["session_ref", "snapshot", "activity_id", "id"].includes(k))) return refused;
    const field = (v: unknown) => (typeof v === "string" ? v : "");
    const [scope, snapshot, activityId, id] = [field(request.session_ref), field(request.snapshot), field(request.activity_id), field(request.id)];
    const scoped = SCOPE.test(scope) || (verb === "list" && scope === "");
    const fields = verb === "preserve" ? text(snapshot) && text(activityId) && id === "" : snapshot === "" && activityId === "" && (verb === "list" ? id === "" : text(id));
    if (!scoped || !fields) return refused;
    const found = () => saved.find(({ bundle }) => bundle.id === id && bundle.session_ref === scope);
    switch (verb) {
      case "list": {
        const items = saved.filter(({ bundle }) => scope === "" || bundle.session_ref === scope);
        return { code: 0, lines: [line({
          mode: "list", session_ref: scope, unavailable: [], budget_bytes: BUDGET_BYTES, used_bytes: saved.reduce((n, s) => n + s.bytes, 0),
          items: items.map(({ bundle: b, bytes }) => ({ id: b.id, session_ref: b.session_ref, source_kind: b.source_kind, source_id: b.source_id, saved_at: b.saved_at, completeness: b.completeness, bytes })),
        })] };
      }
      case "show": {
        const entry = found();
        return entry ? { code: 0, lines: [line({ mode: "show", session_ref: scope, bundle: entry.bundle })] } : failure("evidence_unavailable", "saved evidence not found");
      }
      case "delete": {
        const entry = found();
        if (!entry) return failure("evidence_unavailable", "saved evidence not found");
        saved.splice(saved.indexOf(entry), 1);
        return { code: 0, lines: [line({ mode: "delete", session_ref: scope, deleted: true, id })] };
      }
      default: {
        const doc = readActivity(scope, snapshot, activityId);
        if (!doc) return failure("evidence_unavailable", "activity not found in this view");
        const missing = missingParts(doc);
        const { activity, content, facts, evidence, usage, timing, representation_truncated } = doc;
        const bundle: Bundle = {
          schema_version: 1, id: `ar1_${scope.slice("sref1_".length)}_${(++next).toString(16).padStart(48, "0")}`, saved_at: now().toISOString(),
          session_ref: scope, source_kind: "activity", source_id: activity.activity_id, completeness: missing.length ? "partial" : "complete", missing_parts: missing,
          data: { activity: { activity, content, facts, evidence, usage, timing, ...(representation_truncated ? { representation_truncated } : {}) }, records: [recordOf(doc)] },
        };
        const bytes = new TextEncoder().encode(JSON.stringify({ bundle })).length;
        if (saved.reduce((n, s) => n + s.bytes, 0) + bytes > BUDGET_BYTES) return failure("archive_full", "evidence archive is full");
        saved.push({ bundle, bytes });
        return { code: 0, lines: [line({ mode: "preserve", session_ref: scope, bundle, budget_bytes: BUDGET_BYTES })] };
      }
    }
  };
}
