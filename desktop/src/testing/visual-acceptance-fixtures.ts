import type { CliTransport } from "../cli/bridge";
import type { ActivityCounts, ActivityDoc, ActivityGroup, ReviewDoc, ReviewRule, TodayDoc, TodayEntry } from "../cli/types";

/** Deterministic simulated documents for rendering acceptance only. CLI correctness is proved separately. */
export const VISUAL_AS_OF = "2026-11-13T06:00:00Z";
const line = (body: Record<string, unknown>) => JSON.stringify({ schema_version: 1, ...body });
const sessionRef = (n: number) => `sref1_${n.toString(16).padStart(64, "0")}`;
const eventId = (n: number) => n.toString(16).padStart(64, "0");
const page = (number: number, size: number, total: number, asOf = VISUAL_AS_OF) => ({ number, size, total, pages: Math.max(1, Math.ceil(total / size)), as_of: asOf });
// The form the app's argv allowlist (src-tauri/src/argv.rs) accepts.
const validSnapshot = (value: string | null | undefined): value is string => value !== null && value !== undefined && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/.test(value) && !Number.isNaN(Date.parse(value));
function shifted(value: string, asOf: string) { return new Date(Date.parse(value) + Date.parse(asOf) - Date.parse(VISUAL_AS_OF)).toISOString(); }

function samples(group: number, outcomes: ActivityGroup["samples"][number]["outcome"][]) {
  return outcomes.map((outcome, index) => ({
    id: eventId(group * 10 + index + 1), at: `2026-11-13T0${5 - index}:${String(55 - group).padStart(2, "0")}:00Z`, outcome,
    ...(outcome === "resolved" || outcome === "retry" ? { question_id: `question-${group}-${index}` } : {}),
  }));
}

const ACTIVITY_GROUPS: ActivityGroup[] = [
  {
    session_ref: sessionRef(1), session_id: "codex-activity-redesign-2026-11-13", provider: "codex", project: "example-workspace",
    project_root: "/workspace/openbox/example-workspace", cause: "drift", goal_revision: 8,
    goal_context: "Make Activity understandable without exposing implementation identifiers",
    goal_text: "Make Activity understandable without exposing implementation identifiers", count: 12,
    outcome_counts: { blocked: 3, warned: 6, resolved: 2, retried: 1 }, last_at: "2026-11-13T05:55:00Z",
    samples: samples(1, ["blocked", "resolved", "retry"]), route: { type: "open_session", session_ref: sessionRef(1) },
  },
  {
    session_id: "legacy-session-without-current-route", provider: "claude-code", cause: "constraint", goal_revision: 3,
    goal_context: "Goal revision 3", count: 5, outcome_counts: { blocked: 5, warned: 0, resolved: 0, retried: 0 },
    last_at: "2026-11-13T05:48:00Z", samples: samples(2, ["blocked", "blocked", "blocked"]),
  },
  {
    session_ref: sessionRef(3), session_id: "combined-checks", provider: "muse", project: "payments-api",
    project_root: "/workspace/services/payments-api", cause: "constraint,drift,judged", goal_revision: 11,
    goal_context: "Keep release changes inside the payments service and avoid unapproved infrastructure edits",
    goal_text: "Keep release changes inside the payments service and avoid unapproved infrastructure edits", count: 9,
    outcome_counts: { blocked: 2, warned: 5, resolved: 2, retried: 0 }, last_at: "2026-11-13T05:41:00Z",
    samples: samples(3, ["notify", "blocked", "resolved"]), route: { type: "open_session", session_ref: sessionRef(3) },
  },
  {
    session_ref: sessionRef(4), session_id: "judged-rule", provider: "codex", project: "developer-portal", project_root: "/workspace/developer-portal",
    cause: "judged", goal_revision: 4, goal_context: "Goal revision 4", count: 4,
    outcome_counts: { blocked: 1, warned: 3, resolved: 0, retried: 0 }, last_at: "2026-11-13T05:34:00Z",
    samples: samples(4, ["blocked", "notify", "notify"]), route: { type: "open_session", session_ref: sessionRef(4) },
  },
  {
    session_ref: sessionRef(5), session_id: "long-content", provider: "claude-code",
    project: "extremely-long-project-name-for-responsive-layout-verification",
    project_root: "/workspace/teams/platform/extremely-long-project-name-for-responsive-layout-verification", cause: "drift", goal_revision: 27,
    goal_context: "Goal revision 27", count: 18, outcome_counts: { blocked: 0, warned: 18, resolved: 0, retried: 0 },
    last_at: "2026-11-13T05:27:00Z", samples: samples(5, ["notify", "notify", "notify"]), route: { type: "open_session", session_ref: sessionRef(5) },
  },
  {
    session_ref: sessionRef(6), session_id: "vietnamese-content", provider: "muse", project: "cổng-thông-tin-nhà-phát-triển",
    project_root: "/workspace/cổng-thông-tin-nhà-phát-triển", cause: "constraint,drift", goal_revision: 6,
    goal_context: "Giữ thay đổi trong phạm vi tài liệu phát hành", goal_text: "Giữ thay đổi trong phạm vi tài liệu phát hành", count: 7,
    outcome_counts: { blocked: 2, warned: 4, resolved: 0, retried: 1 }, last_at: "2026-11-13T05:20:00Z",
    samples: samples(6, ["blocked", "notify", "retry"]), route: { type: "open_session", session_ref: sessionRef(6) },
  },
  ...Array.from({ length: 8 }, (_, index): ActivityGroup => {
    const n = index + 7;
    const provider = (["codex", "claude-code", "muse"] as const)[index % 3]!;
    return {
      session_ref: sessionRef(n), session_id: `paged-session-${n}`, provider, project: `fixture-project-${n}`, project_root: `/workspace/fixture-project-${n}`,
      cause: (["drift", "constraint", "judged"] as const)[index % 3]!, goal_revision: n, goal_context: `Review bounded fixture page ${Math.ceil(n / 6)}`,
      goal_text: `Review bounded fixture page ${Math.ceil(n / 6)}`, count: n,
      outcome_counts: { blocked: index % 2, warned: n - (index % 2), resolved: 0, retried: 0 },
      last_at: `2026-11-13T04:${String(59 - index).padStart(2, "0")}:00Z`, samples: samples(n, ["notify", index % 2 ? "blocked" : "notify"]),
      route: { type: "open_session", session_ref: sessionRef(n) },
    };
  }),
];

const LONG_COMMAND = `python3 ./scripts/reconcile-release.py \\
  --workspace /workspace/extremely-long-project-name-for-responsive-layout-verification \\
  --artifact build/acceptance-results-with-a-deliberately-long-name.json \\
  --mode verify-only`;

const BLOCKED: TodayEntry[] = [
  { ts: "2026-11-13T05:52:00Z", finding_id: `finding-${eventId(201)}`, session_ref: sessionRef(1), rule_id: "secret_in_tool_call/unscanned", title: "Input too large to scan for secrets", category: "secret", severity: "high", mode: "block", tool: "Bash", path: "tool_input.command", command: LONG_COMMAND, outcome: "blocked" },
  { ts: "2026-11-13T05:44:00Z", finding_id: `finding-${eventId(202)}`, session_ref: sessionRef(2), rule_id: "packages_malicious/unparsed", title: "Command could not be read", category: "package", severity: "high", mode: "block", tool: "Bash", path: "tool_input.command", outcome: "blocked" },
  { ts: "2026-11-13T05:36:00Z", kind: "rule", finding_id: `finding-${eventId(203)}`, session_ref: sessionRef(3), rule_id: "protect-release-configuration-from-unreviewed-changes-with-an-intentionally-long-rule-key", category: "local rule", severity: "medium", mode: "block", tool: "Write", path: "/workspace/release/configuration/production.yml", outcome: "blocked" },
  { ts: "2026-11-13T05:30:00Z", finding_id: `finding-${eventId(204)}`, session_ref: sessionRef(4), rule_id: "future_safety_check/unknown", category: "", severity: "medium", mode: "block", tool: "Read", path: "/workspace/fixture/unknown.txt", outcome: "blocked" },
  ...Array.from({ length: 8 }, (_, index): TodayEntry => ({
    ts: `2026-11-13T04:${String(50 - index).padStart(2, "0")}:00Z`, finding_id: `finding-${eventId(210 + index)}`, session_ref: sessionRef(4 + index),
    rule_id: `fixture-check-${index + 1}`, title: `Fixture safety check ${index + 1}`, category: "filesystem", severity: "medium", mode: "block",
    tool: index % 2 ? "Write" : "Bash", path: `/workspace/fixture/path-${index + 1}`, outcome: "blocked",
  })),
];
const ALLOWED: TodayEntry[] = [
  { ts: "2026-11-13T03:15:00Z", finding_id: `finding-${eventId(301)}`, session_ref: sessionRef(1), rule_id: "package-script", title: "Package script changed files", category: "filesystem", severity: "medium", mode: "block", tool: "Bash", command: "npm run build --workspace desktop", outcome: "allowed_once", report: "useful_block" },
  { ts: "2026-11-13T03:05:00Z", kind: "rule", finding_id: `finding-${eventId(302)}`, session_ref: sessionRef(2), rule_id: "docs-only", title: "Keep this task within documentation", category: "local rule", severity: "medium", mode: "block", tool: "Write", path: "/workspace/src/server.ts", outcome: "allowed_always", answer: "exception" },
];

const REVIEW_RULES: ReviewRule[] = [
  { rule: "secret_in_tool_call/unscanned", title: "Input too large to scan for secrets", kind: "safety", category: "secret", blocked: 7, allowed_once: 0, allowed_always: 0, wrong: 0, false_alarm: 0, real_attack: 0, useful_block: 1, suppressions: 0, noisy: false, fix: "", last_at: "2026-11-13T05:52:00Z" },
  { rule: "packages_malicious/unparsed", title: "Command could not be read", kind: "safety", category: "package", blocked: 4, allowed_once: 1, allowed_always: 0, wrong: 1, false_alarm: 0, real_attack: 0, useful_block: 0, suppressions: 0, noisy: false, fix: "", last_at: "2026-11-13T05:44:00Z" },
  { rule: "custom-rule-without-catalogue-title", kind: "rule", category: "custom", blocked: 2, allowed_once: 0, allowed_always: 1, wrong: 0, false_alarm: 0, real_attack: 0, suppressions: 0, noisy: false, fix: "", last_at: "2026-11-13T05:36:00Z" },
  ...Array.from({ length: 10 }, (_, index): ReviewRule => ({ rule: `fixture-rule-${index + 1}`, title: `Fixture rule ${index + 1}`, kind: index % 2 ? "rule" : "safety", category: "filesystem", blocked: 10 - index, allowed_once: index % 3, allowed_always: 0, wrong: index % 2, false_alarm: 0, real_attack: 0, useful_block: index % 4, suppressions: 0, noisy: false, fix: "", last_at: `2026-11-12T${String(20 - index).padStart(2, "0")}:00:00Z` })),
];

function totalCounts(groups: ActivityGroup[]): ActivityCounts {
  return groups.reduce((total, group) => ({ blocked: total.blocked + group.outcome_counts.blocked, warned: total.warned + group.outcome_counts.warned, resolved: total.resolved + group.outcome_counts.resolved, retried: total.retried + group.outcome_counts.retried }), { blocked: 0, warned: 0, resolved: 0, retried: 0 });
}
function activityDocument(since: "today" | "7d", provider: string | undefined, number: number, asOf: string): ActivityDoc {
  const filtered = provider ? ACTIVITY_GROUPS.filter((group) => group.provider === provider) : ACTIVITY_GROUPS;
  const counts = totalCounts(filtered);
  const groups = filtered.slice((number - 1) * 6, number * 6).map((group) => ({ ...group, last_at: shifted(group.last_at, asOf), samples: group.samples.map((sample) => ({ ...sample, at: shifted(sample.at, asOf) })) }));
  return { schema_version: 1, since: since === "today" ? `${asOf.slice(0, 10)}T00:00:00Z` : new Date(Date.parse(asOf) - 7 * 86_400_000).toISOString(), summary: { ...counts, history_gaps: 1 }, groups, page: page(number, 6, filtered.length, asOf) };
}
function todayDocument(section: "blocked" | "allowed" | undefined, number: number, asOf: string): TodayDoc {
  const blocked = BLOCKED.slice((number - 1) * 10, number * 10).map((entry) => ({ ...entry, ts: shifted(entry.ts, asOf) }));
  const allowed = ALLOWED.slice((number - 1) * 10, number * 10).map((entry) => ({ ...entry, ts: shifted(entry.ts, asOf) }));
  return { schema_version: 1, date: asOf.slice(0, 10), since: `${asOf.slice(0, 10)}T00:00:00Z`, blocked: section === "allowed" ? [] : blocked, allowed: section === "blocked" ? [] : allowed, watched: [{ category: "network", count: 3 }], acknowledged: [{ at: shifted("2026-11-13T03:00:00Z", asOf), rule: "raw_rule_key_without_a_catalogue_title", type: "wrong", reason: "Acknowledged fixture example" }], scanner: "partial: one command could not be parsed", model_service: "not required for these recorded safety checks", rules: { state: "loaded", rules: 4 }, blocked_page: page(section === "blocked" ? number : 1, 10, BLOCKED.length, asOf), allowed_page: page(section === "allowed" ? number : 1, 10, ALLOWED.length, asOf) };
}
function reviewDocument(window: "7d" | "30d", number: number, asOf: string): ReviewDoc {
  const days = window === "7d" ? 7 : 30;
  const rules = REVIEW_RULES.slice((number - 1) * 10, number * 10).map((rule) => ({ ...rule, last_at: shifted(rule.last_at, asOf) }));
  return { schema_version: 1, window, since: new Date(Date.parse(asOf) - days * 86_400_000).toISOString(), rules, settings_file: "simulated fixture: no settings file was read", page: page(number, 10, REVIEW_RULES.length, asOf) };
}
function option(args: string[], name: string) { const index = args.indexOf(name); if (index < 0) return undefined; if (args.indexOf(name, index + 1) >= 0 || !args[index + 1]) return null; return args[index + 1]; }
function exactOptions(args: string[], allowed: Set<string>) { for (let i = 1; i < args.length; i += 2) if (!allowed.has(args[i] ?? "") || args[i + 1] === undefined) return false; return true; }

/** Resolve only routes the production screens are allowed to request. Unknown routes fail visibly. */
export function activityAcceptanceLines(args: string[]): string[] | null {
  if (args[0] === "activity" && exactOptions(args, new Set(["--since", "--provider", "--page", "--as-of"]))) {
    const since = option(args, "--since"), provider = option(args, "--provider"), number = Number(option(args, "--page") ?? "1"), asOf = option(args, "--as-of");
    const snapshot = validSnapshot(asOf) ? asOf : VISUAL_AS_OF;
    if ((since === "today" || since === "7d") && (provider === undefined || ["claude-code", "codex", "muse"].includes(provider ?? "")) && Number.isInteger(number) && number > 0 && (number === 1 ? asOf === undefined || validSnapshot(asOf) : validSnapshot(asOf))) return [line(activityDocument(since, provider ?? undefined, number, snapshot) as unknown as Record<string, unknown>)];
    return null;
  }
  if (args[0] === "today" && exactOptions(args, new Set(["--section", "--page", "--as-of"]))) {
    const section = option(args, "--section"), number = Number(option(args, "--page") ?? "1"), asOf = option(args, "--as-of");
    const snapshot = validSnapshot(asOf) ? asOf : VISUAL_AS_OF;
    if ((section === undefined || section === "blocked" || section === "allowed") && Number.isInteger(number) && number > 0 && (number === 1 ? asOf === undefined || validSnapshot(asOf) : validSnapshot(asOf))) return [line(todayDocument(section as "blocked" | "allowed" | undefined, number, snapshot) as unknown as Record<string, unknown>)];
    return null;
  }
  if (args[0] === "review" && exactOptions(args, new Set(["--since", "--page", "--as-of"]))) {
    const window = option(args, "--since"), number = Number(option(args, "--page") ?? "1"), asOf = option(args, "--as-of");
    const snapshot = validSnapshot(asOf) ? asOf : VISUAL_AS_OF;
    if ((window === "7d" || window === "30d") && Number.isInteger(number) && number > 0 && (number === 1 ? asOf === undefined || validSnapshot(asOf) : validSnapshot(asOf))) return [line(reviewDocument(window, number, snapshot) as unknown as Record<string, unknown>)];
    return null;
  }
  return null;
}
export function activityAcceptanceTransport(fallback: CliTransport): CliTransport {
  return { async run(args, stdin, onLine, signal) { const lines = activityAcceptanceLines(args); if (lines === null) return fallback.run(args, stdin, onLine, signal); lines.forEach(onLine); return { code: 0, stderr: "" }; } };
}
