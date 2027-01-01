// The simulated Mac's history as one story, so every page agrees with every other: a developer's week
// across four projects (the same ones the sample rules and Costs tasks use), worked on by the two agents
// OpenBox protects here, Claude Code and Codex (Muse Code is installed but Off, so it has no history).
// Sessions, the decisions waiting, Activity's goal checks, today's findings and rule activity are all
// derived from the rows below, so Overview's "Blocked today" is Activity's blocked count today, the
// Decisions count is the sum of the groups, and a session's goal is its Costs task's title. The app's
// rendering fixtures (src/testing) stay what they are: layout stress cases for the visual-acceptance page.
import type { ActivityCounts, ActivityGroup, QualityItem, ReviewQuality, ReviewRule, TodayEntry } from "../../cli/types";
import reviewWeek from "../../cli/__fixtures__/review__week.json.golden?raw";

/** Now, to the minute, as the CLI writes a snapshot time: the story happened today, up to a few minutes ago. */
export const STORY_AS_OF = new Date(Math.floor(Date.now() / 60_000) * 60_000).toISOString().replace(/\.\d{3}Z$/, "Z");
const line = (body: Record<string, unknown>) => JSON.stringify({ schema_version: 1, ...body });
export const sessionRef = (index: number) => `sref1_${index.toString(16).padStart(64, "0")}`;
const id = (n: number) => n.toString(16).padStart(64, "0");
const page = (number: number, size: number, total: number, asOf = STORY_AS_OF) => ({ number, size, total, pages: Math.max(1, Math.ceil(total / size)), as_of: asOf });
/** Where the CLI says the safety settings it read live, as its own review golden reports it. */
const SETTINGS_FILE = (JSON.parse(reviewWeek) as { settings_file: string }).settings_file;

type Agent = "claude-code" | "codex";
interface StorySession {
  tool: Agent;
  project: string;
  goal: string;
  /** Minutes before STORY_AS_OF the session last did something. */
  ago: number;
  /** A decision is waiting on you: its summary, what kind of check held it, and how many are waiting. */
  waiting?: { summary: string; kind: "judged" | "rule"; count: number };
  rules: number;
  /** Today's checks of this session against its goal (drift) or its rules (constraint, judged). */
  checks?: { cause: string; outcomes: ActivityCounts };
}

/** Every session this week, newest first. */
const SESSIONS: StorySession[] = [
  { tool: "claude-code", project: "openbox", goal: "Refactor approval queue", ago: 10, rules: 3,
    waiting: { summary: "This command changes files outside the current goal", kind: "judged", count: 2 },
    checks: { cause: "drift", outcomes: { blocked: 6, warned: 3, resolved: 2, retried: 1 } } },
  { tool: "codex", project: "billing-api", goal: "Fix token refresh race", ago: 25, rules: 3,
    waiting: { summary: "Reading config/prod.env, which a repository rule keeps off limits", kind: "rule", count: 1 },
    checks: { cause: "constraint", outcomes: { blocked: 4, warned: 1, resolved: 1, retried: 0 } } },
  { tool: "claude-code", project: "billing-api", goal: "Invoice export to CSV", ago: 50, rules: 3,
    checks: { cause: "judged", outcomes: { blocked: 3, warned: 2, resolved: 1, retried: 1 } } },
  { tool: "codex", project: "desktop-app", goal: "Add bounded activity paging", ago: 80, rules: 2,
    waiting: { summary: "Editing src/components/ui/button.tsx, a stock shadcn component", kind: "rule", count: 1 },
    checks: { cause: "constraint", outcomes: { blocked: 2, warned: 1, resolved: 0, retried: 0 } } },
  { tool: "codex", project: "developer-portal", goal: "Investigate slow dashboard load", ago: 115, rules: 2,
    waiting: { summary: "Deleting 14 files under content/archive needs your confirmation", kind: "judged", count: 1 },
    checks: { cause: "drift", outcomes: { blocked: 1, warned: 4, resolved: 1, retried: 0 } } },
  { tool: "claude-code", project: "desktop-app", goal: "Dark mode contrast pass", ago: 160, rules: 2,
    checks: { cause: "drift", outcomes: { blocked: 0, warned: 2, resolved: 0, retried: 0 } } },
  { tool: "codex", project: "openbox", goal: "Refactor approval queue", ago: 215, rules: 3 },
  { tool: "claude-code", project: "developer-portal", goal: "Document the SDK quickstart", ago: 290, rules: 2 },
  { tool: "codex", project: "desktop-app", goal: "Fix flaky timeline test", ago: 345, rules: 2 },
  { tool: "claude-code", project: "billing-api", goal: "Invoice export to CSV", ago: 470, rules: 3 },
];

const at = (minutesAgo: number) => new Date(Date.parse(STORY_AS_OF) - minutesAgo * 60_000).toISOString();
const root = (project: string) => `/workspace/${project}`;

/** `session list`: every session, newest first, as the CLI lists them. */
export const sessionList = SESSIONS.map((s, index) => ({
  session_id: `${s.tool}-${s.project}-${String(index + 1).padStart(2, "0")}`,
  session_ref: sessionRef(index + 1),
  tool: s.tool,
  project_root: root(s.project),
  updated_at: at(s.ago),
  goal: { authority: "accepted", source: "hook", text: s.goal, status: "active", revision: 2 },
  active_constraints: s.rules,
  pending_extraction: false,
  pending_question: s.waiting !== undefined,
  recent_blocks: s.checks?.outcomes.blocked ?? 0,
  drifted: false,
}));
export const needsYou = sessionList.filter((s) => s.pending_question);
export const onTrack = sessionList.filter((s) => !s.pending_question);

/** A decision's short code, as the agent's chat shows it too. */
const decisionCode = (index: number) => `q-${((index + 1) * 0x9e3779b1 >>> 0).toString(16).slice(0, 6)}`;

/** `attention`: one group per session a decision is waiting in, its first decision shown; one session per
 *  project here, so each project's card is one session's. */
export const attentionGroups = SESSIONS.flatMap((s, index) => {
  if (!s.waiting) return [];
  const ref = sessionRef(index + 1);
  const code = decisionCode(index);
  return [{
    session_ref: ref,
    session_id: sessionList[index]!.session_id,
    provider: s.tool,
    project: s.project,
    project_root: root(s.project),
    goal: s.goal,
    kind: s.waiting.kind,
    last_activity: at(s.ago),
    item_count: s.waiting.count,
    remaining_items: s.waiting.count - 1,
    items: [{
      id: `attention-${code}`,
      question_id: code,
      session_ref: ref,
      provider: s.tool,
      kind: s.waiting.kind,
      summary: s.waiting.summary,
      reason: "OpenBox paused here so the decision stays attached to its session.",
      asked_at: at(s.ago),
      action: { type: "answer", session_ref: ref, question_id: code },
    }],
    route: { type: "open_session", session_ref: ref },
  }];
});
/** The decisions each of those chats has waiting past the one listed, which "Show more" reads. */
export const attentionRest: Record<string, (typeof attentionGroups)[number]["items"]> = Object.fromEntries(attentionGroups.map((group) => [
  group.session_ref,
  Array.from({ length: group.remaining_items }, (_, n) => {
    const [first] = group.items;
    const code = `${first!.question_id}${n + 2}`;
    return { ...first!, id: `attention-${code}`, question_id: code, summary: `${first!.summary} (step ${n + 2})`, action: { ...first!.action, question_id: code } };
  }),
]));
export const waitingTotal = attentionGroups.reduce((n, g) => n + g.item_count, 0);
export const waitingByAgent = attentionGroups.reduce<Record<string, number>>((n, g) => ({ ...n, [g.provider]: (n[g.provider] ?? 0) + g.item_count }), {});

/** Each session's checks today, as Activity's Goal Checks groups them. */
const CHECK_GROUPS: ActivityGroup[] = SESSIONS.flatMap((s, index) => {
  if (!s.checks) return [];
  const { blocked, warned, resolved, retried } = s.checks.outcomes;
  const outcomes = [...Array<"blocked">(Math.min(blocked, 2)).fill("blocked"), ...(warned ? ["notify" as const] : []), ...(resolved ? ["resolved" as const] : [])];
  return [{
    session_ref: sessionRef(index + 1), session_id: sessionList[index]!.session_id, provider: s.tool, project: s.project, project_root: root(s.project),
    cause: s.checks.cause, goal_revision: 2, goal_context: s.goal, goal_text: s.goal, count: blocked + warned + resolved + retried,
    outcome_counts: s.checks.outcomes, last_at: at(s.ago),
    samples: outcomes.map((outcome, n) => ({ id: id(index * 10 + n + 1), at: at(s.ago + n * 7), outcome, ...(outcome === "resolved" ? { question_id: `question-${index}-${n}` } : {}) })),
    route: { type: "open_session", session_ref: sessionRef(index + 1) },
  }];
});
const sum = (groups: ActivityGroup[]): ActivityCounts =>
  groups.reduce((t, g) => ({ blocked: t.blocked + g.outcome_counts.blocked, warned: t.warned + g.outcome_counts.warned, resolved: t.resolved + g.outcome_counts.resolved, retried: t.retried + g.outcome_counts.retried }), { blocked: 0, warned: 0, resolved: 0, retried: 0 });
/** Overview's "Blocked today": the same count Activity's Goal Checks shows for today. */
export const blockedToday = sum(CHECK_GROUPS).blocked;

/** Today's safety findings: what Catalyst's built-in checks stopped, and one you allowed once. */
const FINDINGS_BLOCKED: TodayEntry[] = [
  { ts: at(27), finding_id: `finding-${id(201)}`, session_ref: sessionRef(2), rule_id: "sensitive_files/env", title: "Sensitive file read", category: "context-exfiltration", severity: "high", mode: "enforce", tool: "Read", path: "config/prod.env", outcome: "blocked" },
  { ts: at(64), finding_id: `finding-${id(202)}`, session_ref: sessionRef(1), rule_id: "dangerous_commands/git-reset-hard", title: "Discards uncommitted work", category: "excessive-autonomy", severity: "high", mode: "enforce", tool: "Bash", command: "git reset --hard origin/main", outcome: "blocked" },
  { ts: at(96), finding_id: `finding-${id(203)}`, session_ref: sessionRef(4), rule_id: "packages_malicious/known-bad-version", title: "Known malicious package", category: "supply-chain", severity: "critical", mode: "enforce", tool: "Bash", command: "npm install event-stream@3.3.6", outcome: "blocked" },
];
const FINDINGS_ALLOWED: TodayEntry[] = [
  { ts: at(140), finding_id: `finding-${id(301)}`, session_ref: sessionRef(3), rule_id: "dangerous_commands/curl-pipe-shell", title: "Runs a downloaded script", category: "excessive-autonomy", severity: "high", mode: "enforce", tool: "Bash", command: "curl -fsSL https://bun.sh/install | bash", outcome: "allowed_once" },
];
/** Overview's "Findings today": every finding today has a row in Activity's Findings. */
export const findingsToday = FINDINGS_BLOCKED.length + FINDINGS_ALLOWED.length;

/** Rule activity: the sample repositories' and your own rules, and the built-in checks that fired. */
const RULES: ReviewRule[] = [
  { rule: "no-prod-credentials", title: "Never read production credentials", kind: "rule", category: "rule", blocked: 5, allowed_once: 0, allowed_always: 0, wrong: 0, false_alarm: 0, real_attack: 0, useful_block: 2, suppressions: 0, noisy: false, fix: "", last_at: at(27) },
  { rule: "sensitive_files/env", title: "Sensitive file read", kind: "safety", category: "context-exfiltration", blocked: 4, allowed_once: 0, allowed_always: 0, wrong: 0, false_alarm: 0, real_attack: 0, useful_block: 1, suppressions: 0, noisy: false, fix: "", last_at: at(27) },
  { rule: "keep-legacy-api-frozen", title: "Never change files under src/legacy", kind: "rule", category: "rule", blocked: 3, allowed_once: 1, allowed_always: 0, wrong: 0, false_alarm: 0, real_attack: 0, suppressions: 0, noisy: false, fix: "", last_at: at(70) },
  { rule: "dangerous_commands/git-reset-hard", title: "Discards uncommitted work", kind: "safety", category: "excessive-autonomy", blocked: 2, allowed_once: 1, allowed_always: 0, wrong: 0, false_alarm: 0, real_attack: 0, suppressions: 0, noisy: false, fix: "", last_at: at(64) },
  { rule: "shadcn-components-stock", title: "Never edit the stock shadcn components", kind: "rule", category: "rule", blocked: 2, allowed_once: 0, allowed_always: 0, wrong: 0, false_alarm: 0, real_attack: 0, suppressions: 0, noisy: false, fix: "", last_at: at(80) },
  { rule: "ask-before-deleting-files", title: "Ask before deleting files", kind: "rule", category: "rule", blocked: 1, allowed_once: 2, allowed_always: 0, wrong: 0, false_alarm: 0, real_attack: 0, suppressions: 0, noisy: false, fix: "", last_at: at(50) },
  { rule: "packages_malicious/known-bad-version", title: "Known malicious package", kind: "safety", category: "supply-chain", blocked: 1, allowed_once: 0, allowed_always: 0, wrong: 0, false_alarm: 0, real_attack: 1, suppressions: 0, noisy: false, fix: "", last_at: at(96) },
  { rule: "dangerous_commands/curl-pipe-shell", title: "Runs a downloaded script", kind: "safety", category: "excessive-autonomy", blocked: 0, allowed_once: 1, allowed_always: 0, wrong: 0, false_alarm: 0, real_attack: 0, suppressions: 0, noisy: false, fix: "", last_at: at(140) },
];

/** The window's quality card: what the checks stopped, asked and noted, what was answered, and the checks the answers moved. */
const QUALITY_ITEMS: QualityItem[] = [
  { kind: "demoted", at: at(38), check: "dangerous_commands", text: "dangerous_commands steps back to monitor: 5 of 12 answers marked wrong in 30 days" },
  { kind: "marked_wrong", at: at(40), session_ref: sessionRef(1), check: "safety", rule: "sensitive_files.env_file", occurrence_id: "5f0c1a7e9b3d4e2f8a6c0d1b2e3f4a5b" },
  { kind: "stopped", at: at(52), session_ref: sessionRef(1), check: "safety", rule: "sensitive_files.env_file", occurrence_id: "5f0c1a7e9b3d4e2f8a6c0d1b2e3f4a5b" },
  { kind: "asked", at: at(66), session_ref: sessionRef(2), check: "rules", rule: "ask-before-deleting-files", occurrence_id: "0d9e8c7b6a5f4e3d2c1b0a9f8e7d6c5b" },
  { kind: "stopped", at: at(90), session_ref: sessionRef(3), check: "safety", rule: "dangerous_commands.git_reset_hard", occurrence_id: "7a6b5c4d3e2f10987a6b5c4d3e2f1098" },
  { kind: "restored", at: at(95), session_ref: sessionRef(3), text: "restored a saved work tree" },
  { kind: "noted", at: at(130), session_ref: sessionRef(4), check: "rules", rule: "prefer-small-diffs", occurrence_id: "1122334455667788990011223344556677" },
  { kind: "promoted", at: at(300), check: "sensitive_files", text: "sensitive_files steps up to enforce: 9 of 9 answers right in 30 days" },
];
const qualityOf = (days: number, asOf: string): ReviewQuality => ({
  since: new Date(Date.parse(asOf) - days * 86_400_000).toISOString(), calls_checked: days === 7 ? 1284 : 5310, stopped: days === 7 ? 11 : 38, asked: days === 7 ? 4 : 17, noted: days === 7 ? 6 : 21,
  marked_wrong: days === 7 ? 2 : 12, restored: days === 7 ? 1 : 3, promoted: 1, demoted: 1, items: QUALITY_ITEMS,
});

const validSnapshot = (value: string | null | undefined): value is string => typeof value === "string" && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/.test(value) && !Number.isNaN(Date.parse(value));
function option(args: string[], name: string) { const index = args.indexOf(name); if (index < 0) return undefined; if (args.indexOf(name, index + 1) >= 0 || !args[index + 1]) return null; return args[index + 1]; }
function exactOptions(args: string[], allowed: Set<string>) { for (let i = 1; i < args.length; i += 2) if (!allowed.has(args[i] ?? "") || args[i + 1] === undefined) return false; return true; }
/** A read's page and snapshot: a later page names the snapshot it continues. */
function paging(args: string[]): { number: number; asOf: string } | null {
  const number = Number(option(args, "--page") ?? "1"), asOf = option(args, "--as-of");
  if (!Number.isInteger(number) || number < 1 || (number > 1 && !validSnapshot(asOf)) || (asOf !== undefined && !validSnapshot(asOf))) return null;
  return { number, asOf: validSnapshot(asOf) ? asOf : STORY_AS_OF };
}

/** `activity`, `today` and `review`, as the CLI answers them (its default periods when none is given);
 *  null for any other command, or for options the app never sends. */
export function storyLines(args: string[]): string[] | null {
  if (args[0] === "activity" && exactOptions(args, new Set(["--since", "--provider", "--page", "--as-of"]))) {
    const since = option(args, "--since") ?? "today", provider = option(args, "--provider"), paged = paging(args);
    if ((since !== "today" && since !== "7d") || provider === null || paged === null) return null;
    const groups = provider ? CHECK_GROUPS.filter((g) => g.provider === provider) : CHECK_GROUPS;
    const shown = groups.slice((paged.number - 1) * 6, paged.number * 6);
    const sinceAt = since === "today" ? `${paged.asOf.slice(0, 10)}T00:00:00Z` : new Date(Date.parse(paged.asOf) - 7 * 86_400_000).toISOString();
    return [line({ since: sinceAt, summary: { ...sum(groups), history_gaps: 0 }, groups: shown, page: page(paged.number, 6, groups.length, paged.asOf) })];
  }
  if (args[0] === "today" && exactOptions(args, new Set(["--section", "--page", "--as-of"]))) {
    const section = option(args, "--section"), paged = paging(args);
    if (section === null || (section !== undefined && section !== "blocked" && section !== "allowed") || paged === null) return null;
    const slice = (rows: TodayEntry[]) => rows.slice((paged.number - 1) * 10, paged.number * 10);
    return [line({
      date: paged.asOf.slice(0, 10), since: `${paged.asOf.slice(0, 10)}T00:00:00Z`,
      blocked: section === "allowed" ? [] : slice(FINDINGS_BLOCKED), allowed: section === "blocked" ? [] : slice(FINDINGS_ALLOWED),
      watched: [{ category: "context-exfiltration", count: 2 }], acknowledged: [],
      scanner: "running", model_service: "claude-code claude-sonnet-5-5 (default) ready", rules: { state: "loaded", rules: 13 },
      blocked_page: page(section === "blocked" ? paged.number : 1, 10, FINDINGS_BLOCKED.length, paged.asOf),
      allowed_page: page(section === "allowed" ? paged.number : 1, 10, FINDINGS_ALLOWED.length, paged.asOf),
    })];
  }
  if (args[0] === "review" && exactOptions(args, new Set(["--since", "--page", "--as-of"]))) {
    const window = option(args, "--since") ?? "7d", paged = paging(args);
    if ((window !== "7d" && window !== "30d") || paged === null) return null;
    const days = window === "7d" ? 7 : 30;
    return [line({ window, since: new Date(Date.parse(paged.asOf) - days * 86_400_000).toISOString(), rules: RULES.slice((paged.number - 1) * 10, paged.number * 10), settings_file: SETTINGS_FILE, quality: qualityOf(days, paged.asOf), page: page(paged.number, 10, RULES.length, paged.asOf) })];
  }
  return null;
}
