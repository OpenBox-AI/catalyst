// A machine with no history yet: its agents may be protected, but nothing has run, so every read that
// shows history (decisions, sessions, goal checks, findings, rule activity, FinOps tasks, the day's
// counts) answers empty. The fixture page's `?empty=1` and a simulated Mac set up from scratch both read
// through it, so a screenshot of either is what a fresh install shows. Rules are not history: a fresh
// simulated Mac starts with none of its own, so a rule added there shows.
import type { CliTransport } from "../cli/bridge";
import { NO_INGEST } from "../cli/index-freshness";

/** The reads that carry history. Status is one: its day's counts and recent findings are history. */
const HISTORY_READS = /^(status|attention|session list|activity|today|review|trace --list|finops (items|summary))( |$)/;
/** The lists a history document holds, at its top level (or under a FinOps document's `data`). */
const LISTS = ["groups", "sessions", "items", "rules", "blocked", "allowed", "watched", "acknowledged", "recent_findings"];
/** Its totals. */
const TOTALS = ["total", "total_groups", "total_items"];
/** Its objects of counts: each number in them becomes zero. */
const COUNTS = ["counts", "summary"];

const zeroed = (value: object) => Object.fromEntries(Object.entries(value).map(([key, n]) => [key, typeof n === "number" ? 0 : n]));

/** One stdout document of a history read, as it reads on a machine with no history. */
export function withoutHistory(line: string): string {
  const doc = JSON.parse(line) as Record<string, unknown>;
  const body = (doc.data && typeof doc.data === "object" ? doc.data : doc) as Record<string, unknown>;
  for (const key of LISTS) if (Array.isArray(body[key])) body[key] = [];
  for (const key of TOTALS) if (typeof body[key] === "number") body[key] = 0;
  for (const key of COUNTS) if (body[key] && typeof body[key] === "object" && !Array.isArray(body[key])) body[key] = zeroed(body[key]);
  if (body.provider_counts) body.provider_counts = {};
  for (const [key, value] of Object.entries(body)) {
    if (/(^|_)page$/.test(key) && value && typeof value === "object") body[key] = { ...value, number: 1, total: 0, pages: 1 };
  }
  return JSON.stringify(doc);
}

/** `inner`, with every history read answered empty while `fresh()` holds. */
export function freshTransport(inner: CliTransport, fresh: () => boolean): CliTransport {
  return {
    run(args, stdin, onLine, signal) {
      const read = args.filter((arg) => arg !== NO_INGEST).join(" ");
      if (!fresh() || !HISTORY_READS.test(read)) return inner.run(args, stdin, onLine, signal);
      return inner.run(args, stdin, (line) => onLine(line.trim().startsWith("{") ? withoutHistory(line) : line), signal);
    },
  };
}
