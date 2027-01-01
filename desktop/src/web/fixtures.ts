// `?data=fixtures`: the simulated visual-acceptance data (formerly visual-acceptance.html). Rendering
// evidence only, never live provider evidence; every URL parameter the old page took still works:
// section, scenario, tab, session, q, ruleState, taskSuggestion, finopsAutomatic, finopsFail,
// preservation, ruleModel, notify, mode, onboarding and signedOut; hooks, move, backup and protection are this page's own. Its storage is the in-memory shim, so
// nothing it saves (setup, an uninstall it begins, appearance) reaches the live page.
import "./sim/storage-shim";
import { simulatedWorkspace } from "./sim/workspace";
import { createBridge, type CliTransport } from "../cli/bridge";
import { NO_INGEST, noIngestTransport } from "../cli/index-freshness";
import { directReadTransport } from "../cli/store-read";
import { type OnboardingStep, clearOnboardingProgress, markOnboardingComplete } from "../onboarding-progress";
import { SECTIONS, type Section } from "../ui/sections";
import { HELP_TARGET, tourTarget } from "../ui/tours";
import { activityAcceptanceTransport } from "../testing/visual-acceptance-fixtures";
import { ruleRecoveryTransport } from "../testing/rule-recovery-fixtures";
import { hooksScenarioOf, hooksTransport } from "../testing/hooks-fixtures";
import { demoVideoTransport } from "../testing/demo-video-fixtures";
import { sampleResources } from "./sim/sample-resources";
import { sampleStorage } from "./sim/sample-storage";
import { sampleVault } from "./sim/sample-vault";
import finopsItems from "../cli/testdata/finops-items.json";
import finopsOutcome from "../cli/testdata/finops-outcome.json";
import finopsReceipt from "../cli/testdata/finops-receipt.json";
import finopsSummary from "../cli/testdata/finops-summary.json";
import reviewGolden from "../cli/__fixtures__/checks__review.json.golden?raw";
import scanFindings from "../cli/__fixtures__/scan__findings.json.golden?raw";
import previewRules from "../cli/__fixtures__/desktop-transfer__preview-rules.json.golden?raw";
import { PREVIEW_SESSION_COUNT, previewTimelineLines } from "../testing/timeline-preview-fixtures";
import { evidenceArchive } from "../testing/evidence-archive-fixtures";
import { isTimeline } from "../cli/timeline-types";
import { isStatus, type CheckerOption } from "../cli/types";
import type { BackupPreview, BackupTransfer, SetupPrerequisites } from "../platform/types";
import { freshTransport } from "./fresh-history";
import { sampleWorkspace } from "./sample-workspace";
import { type WebMode, openFirstSession, openSection, openView, waitFor } from "./mode";
import { browserPlatform, standIn } from "./platform";
import { stringsFor } from "../platform/strings";

const asOf = "2026-11-13T06:00:00Z";
const documentLine = (value: Record<string, unknown>) => JSON.stringify({ schema_version: 1, ...value });
const page = (total: number, size: number) => ({ number: 1, size, total, pages: Math.ceil(total / size), as_of: asOf });
const sessionRef = (index: number) => `sref1_${index.toString(16).padStart(64, "0")}`;
const providers = ["claude-code", "codex", "muse"];

const sessions = Array.from({ length: 10 }, (_, index) => ({
  session_id: `session-${String(index + 1).padStart(2, "0")}`,
  session_ref: sessionRef(index + 1),
  tool: providers[index % providers.length],
  project_root: `/workspace/${["openbox", "billing-api", "developer-portal", "desktop-app"][index % 4]}`,
  updated_at: `2026-11-13T${String(12 - index).padStart(2, "0")}:15:00Z`,
  goal: { authority: "accepted", source: "hook", text: ["Refine desktop protection UX", "Fix token refresh", "Document the SDK", "Add bounded activity paging"][index % 4], status: "active", revision: 2 },
  active_constraints: index % 4,
  pending_extraction: false,
  pending_question: index < 4,
  recent_blocks: index % 5 === 0 ? 2 : 0,
  drifted: index % 4 === 1,
}));

const attentionGroups = Array.from({ length: 5 }, (_, index) => {
  const ref = sessionRef(index + 1);
  const project = ["openbox", "billing-api", "developer-portal", "desktop-app", "release-tools"][index];
  return {
    session_ref: ref,
    session_id: sessions[index]?.session_id ?? `session-${index + 1}`,
    provider: providers[index % providers.length],
    project,
    project_root: `/workspace/${project}`,
    goal: sessions[index]?.goal.text ?? "Keep work aligned",
    kind: index % 2 === 0 ? "judged" : "rule",
    last_activity: `2026-11-13T${String(12 - index).padStart(2, "0")}:30:00Z`,
    item_count: index === 0 ? 3 : index === 1 ? 2 : 1,
    remaining_items: index === 0 ? 1 : 0,
    items: [{
      id: `attention-${index}`,
      question_id: `decision-${index}`,
      session_ref: ref,
      provider: providers[index % providers.length],
      kind: "judged",
      summary: ["This command changes files outside the current goal", "The branch does not match the project workflow", "A destructive command needs confirmation", "The requested file is outside this checkout", "This action would lower a safety setting"][index],
      target: ["Edit billing/invoice.go", "Switch branch", "Remove a directory", "Read workspace file", "Change protection settings"][index],
      reason: ["The billing file is outside the current login-page task.", "The project rule requires a feature branch.", "Recursive removal needs confirmation.", "The requested path is outside the project.", "The action would disable a required check."][index],
      asked_at: `2026-11-13T${String(12 - index).padStart(2, "0")}:30:00Z`,
      action: { type: "answer", session_ref: ref, question_id: `decision-${index}` },
    }],
    route: { type: "open_session", session_ref: ref },
  };
});
// A goal-drift pause waiting beside the first session's decision: Allow Once (this Mac can confirm) and Open Session.
attentionGroups[0]!.items.unshift({
  id: "attention-drift",
  question_id: "D-7A3F19C2B4E60D18",
  session_ref: sessionRef(1),
  provider: providers[0]!,
  kind: "drift",
  target: "billing/invoice.go",
  paths: ["billing/invoice.go"],
  summary: "Goal drift",
  reason: "billing/invoice.go is outside the login-page goal. Is editing billing part of this task?",
  asked_at: "2026-11-13T12:40:00Z",
  action: { type: "allow_drift_once", session_ref: sessionRef(1), question_id: "D-7A3F19C2B4E60D18", goal_revision: 3 },
} as unknown as (typeof attentionGroups)[number]["items"][number]);
attentionGroups[0]!.kind = "drift";

/** Representative resolved decisions for visual acceptance. */
const resolvedGroups = [
  {
    outcome: "autonomous_allow", actor: "model", execution: "not_observed", kind: "rule", summary: "Keep generated files unchanged",
    reason: "The proposed edit targets a generated file.",
    decision_reason: "The edit updates the checked-in example for the current task.",
    adjudication: { rule_scope: "repo", configured_action: "block", checker_provider: "codex", checker_model: "gpt-6-codex", checker_effort: "medium" },
    id: "R-1", path: "Edit docs/examples/settings.json", at: "13:15",
  },
  {
    outcome: "autonomous_deny", actor: "model", execution: "not_observed", kind: "rule", summary: "Ask before replacing a report",
    reason: "The proposed edit replaces the report.",
    adjudication: { rule_scope: "user", configured_action: "require_approval", checker_provider: "codex", checker_model: "gpt-6-codex", checker_effort: "medium", fallback_reason: "checker timed out" },
    id: "R-2", path: "Edit reports/summary.md", at: "13:03",
  },
  {
    outcome: "agent_proceed_once", actor: "agent", execution: "succeeded", kind: "rule", summary: "Possible credential in the configuration",
    reason: "The configuration check detected a value that resembles a production credential.",
    decision_reason: "The example uses a published placeholder.",
    id: "W-1", path: "Edit config/example.toml", at: "12:52",
  },
  {
    outcome: "agent_stopped", actor: "agent", execution: "prevented", kind: "security", summary: "Action would remove tracked source files",
    reason: "The command would recursively remove a directory of tracked files.",
    decision_reason: "The directory contains source files the task needs to keep.",
    id: "W-2", path: "Remove the authentication source directory", at: "12:20",
  },
  {
    outcome: "harness_denied", actor: "harness", execution: "prevented", kind: "security", summary: "Permission denied for a protected path",
    reason: "The action targeted a path outside the writable workspace.",
    id: "W-4", path: "Write workspace configuration", at: "11:10",
  },
  {
    outcome: "decline", actor: "human", execution: "prevented", kind: "drift", summary: "Goal drift",
    reason: "This change is outside the active session goal.", decision_reason_state: "withheld",
    id: "Q-5", path: "Edit scripts/release.sh", at: "10:45",
  },
  {
    outcome: "once", execution: "not_observed", kind: "drift", summary: "Goal drift",
    reason: "The file is outside the documentation task.",
    id: "D-7A3F19C2B4E60D15", path: "Edit web/admin/page.tsx", at: "09:30",
  },
].reduce<Record<string, unknown>[]>((groups, decision, index) => {
  const g = attentionGroups[Math.floor(index / 4)]!;
  const item = {
    id: `resolved-${index}`, question_id: decision.id, session_ref: g.session_ref, provider: g.provider, kind: decision.kind,
    target: decision.path, summary: decision.summary, reason: decision.reason,
    actor: decision.actor, execution: decision.execution, decision_reason: decision.decision_reason, decision_reason_state: decision.decision_reason_state,
    ...decision.adjudication,
    asked_at: `2026-11-13T${decision.at}:00Z`, outcome: decision.outcome, resolved_at: `2026-11-13T${decision.at}:30Z`,
    action: { type: "open_session", session_ref: g.session_ref },
  };
  const existing = groups.find((candidate) => candidate.session_ref === g.session_ref);
  if (existing) {
    const items = existing.items as unknown[];
    items.push(item);
    existing.item_count = items.length;
  } else {
    groups.push({ ...g, kind: "drift", last_activity: item.resolved_at, item_count: 1, remaining_items: 0, items: [item] });
  }
  return groups;
}, []);

const status = {
  cli_version: "1.4.0",
  cli_path: "/usr/local/bin/openbox",
  hook_cli_path: "/usr/local/bin/openbox",
  mode: "standalone",
  tools: [
    { provider: "claude-code", installed: true, selected: true, governed: true, hooks_state: "managed" },
    { provider: "codex", installed: true, selected: true, governed: true, hooks_state: "managed" },
    { provider: "muse", installed: true, selected: false, governed: false },
  ],
  lanes: [],
  admin_pending: false,
  health: "ok",
  counts: { blocked_today: 16, findings_today: 4 },
  recent_findings: [],
  health_reasons: [],
};

/** Commit stamping's repository check: hooks once for the repository, then each agent's identity. */
function gitHooksRoutes(repo: string): Record<string, string[]> {
  const hooks = { repository: repo, hooks_dir: `${repo}/.git/hooks`, ready: true, can_install: false,
    hooks: ["prepare-commit-msg", "post-commit"].map((name) => ({ name, state: "ready", detail: "Installed and executable." })) };
  const identity = (provider: string) => documentLine({ ...hooks, attribution: { provider, mode: "standalone", state: "local_ready", detail: "Recorded on this machine, without cloud verification." } });
  return {
    [`git-hooks status --repo ${repo}`]: [documentLine(hooks)],
    ...Object.fromEntries(providers.map((p) => [`git-hooks status --repo ${repo} --provider ${p}`, [identity(p)]])),
  };
}

/** `attention --session-ref`: one chat's group with nothing left out. */
function chatDecisions(ref: string): string {
  const groups = attentionGroups.filter((group) => group.session_ref === ref).map((group) => ({
    ...group, remaining_items: 0,
    items: [...group.items, ...Array.from({ length: group.remaining_items }, (_, n) => {
      const last = group.items.at(-1)!;
      const id = `${last.question_id}-more-${n + 1}`;
      return { ...last, id: `attention-${id}`, question_id: id, summary: `${last.summary} (again)`, action: { ...last.action, question_id: id } };
    })],
  }));
  return documentLine({ as_of: asOf, provider_counts: {}, total_groups: groups.length, total_items: groups[0]?.item_count ?? 0, groups, page: page(groups.length, 5) });
}

const routes: Record<string, string[]> = {
  "status --summary": [documentLine(status)],
  "attention": [documentLine({ as_of: asOf, provider_counts: { "claude-code": 12, codex: 14, muse: 8 }, total_groups: 24, total_items: 34, groups: attentionGroups, page: page(24, 5) })],
  "attention --state resolved": [documentLine({ as_of: asOf, provider_counts: { "claude-code": 4, codex: 3 }, total_groups: 2, total_items: 7, groups: resolvedGroups, page: page(2, 5) })],
  "session list": [documentLine({ sessions, page: page(48, 10) })],
  "session list --state needs-you": [documentLine({ sessions: sessions.slice(0, 5), page: page(9, 10) })],
  "session list --state on-track": [documentLine({ sessions: sessions.slice(5), page: page(39, 10) })],
  "session list --all": [documentLine({ sessions: sessions.slice(0, 4), page: page(48, 48) })],
  "rules show --local --repo /workspace/openbox": [documentLine({ mode: "standalone", repo: "/workspace/openbox", agent_id: "", files: [], rules: [], suppressions: [] })],
  "config schema": [documentLine({ keys: [
    { key: "content_capture", scope: "tool", type: "bool", applies: "immediate", advanced: false },
    { key: "findings", scope: "tool", type: "bool", applies: "immediate", advanced: false },
    { key: "local_constraints.enabled", scope: "tool", type: "bool", applies: "immediate", advanced: false },
    { key: "local_constraints.action", scope: "tool", type: "enum", applies: "immediate", advanced: false, values: ["notify", "block"] },
    { key: "local_constraints.autonomous_judging", scope: "machine", type: "bool", applies: "immediate", advanced: false },
    { key: "inference.provider", scope: "tool", type: "enum", applies: "immediate", advanced: false, values: ["same", ...providers] },
    { key: "inference.model", scope: "tool", type: "string", applies: "immediate", advanced: false },
    { key: "inference.effort", scope: "tool", type: "string", applies: "immediate", advanced: false },
    { key: "retention_days", scope: "machine", type: "int", min: 1, max: 3650, unit: "days", applies: "immediate", advanced: false },
    { key: "inference.default.provider", scope: "machine", type: "enum", values: providers, applies: "immediate", advanced: false },
    { key: "inference.default.model", scope: "machine", type: "string", applies: "immediate", advanced: false },
    { key: "inference.default.effort", scope: "machine", type: "string", applies: "immediate", advanced: false },
    { key: "safety.preset", scope: "machine", type: "enum", values: ["relaxed", "recommended", "lockdown"], applies: "immediate", advanced: false },
    { key: "mode", scope: "tool", type: "enum", values: ["cloud", "standalone"], applies: "reinit", advanced: false, read_only: true },
  ] })],
  version: [documentLine({ version: "1.4.0", os: "darwin", arch: "arm64", commit: "01bd317d" })],
  ...gitHooksRoutes("/workspace/openbox"),
  "checks review": [reviewGolden.trim()],
  "safety show": [documentLine({ enabled: true, preset: "recommended", checks: [] })],
  "config get --provider claude-code": [documentLine({ provider: "claude-code", values: [
    { key: "content_capture", value: true, source: "user", read_only: false },
    { key: "findings", value: true, source: "default", read_only: false },
    { key: "local_constraints.enabled", value: true, source: "user", read_only: false },
    { key: "local_constraints.action", value: "notify", source: "user", read_only: false },
    { key: "local_constraints.autonomous_judging", value: false, source: "default", read_only: false },
    { key: "inference.provider", value: "same", source: "default", read_only: false },
    { key: "inference.model", value: "claude-sonnet-5-5", source: "default", read_only: false },
    { key: "inference.effort", value: "default", source: "default", read_only: false },
    { key: "retention_days", value: 7, source: "default", read_only: false },
    { key: "inference.default.provider", value: "claude-code", source: "user", read_only: false },
    { key: "inference.default.model", value: "claude-sonnet-5-5", source: "user", read_only: false },
    { key: "inference.default.effort", value: "default", source: "user", read_only: false },
    { key: "safety.preset", value: "recommended", source: "user", read_only: false },
    { key: "mode", value: "standalone", source: "user", read_only: true },
  ], checker_options: [
    { provider: "claude-code", available: true, models: [{ model: "claude-sonnet-5-5", efforts: ["default", "high"] }, { model: "claude-opus-5-5", efforts: ["default", "high", "max"] }] },
    { provider: "codex", available: true, models: [{ model: "gpt-6-codex", efforts: ["default", "medium", "high"] }] },
  ] })],
  "finops status": [JSON.stringify({ schema_version: 1, finops_version: 1, kind: "status", data: {
    version: 1, epoch: 1, revision: 1, sequence: 1, bytes: 3145728, capacity_warning: false, maintenance_due: false, partial: false, health: "ok",
    observations: 42, pending_jobs: 0, pending_collections: 0,
    settings: { enabled: true, suggestions: true, retention_days: 7, budget_bytes: 536870912, timezone: "Local" },
  } })],
  "finops receipt --query-stdin": [JSON.stringify(finopsReceipt)],
  scan: [scanFindings.trim()],
  doctor: [documentLine({ findings: [
    { id: "relay-admin", severity: "warning", summary: "The browser relay is waiting for administrator approval", fix: { type: "admin", plan: "relay" } },
    { id: "muse-info", severity: "info", summary: "Muse is installed but not selected" },
  ] })],
};

/** The approved timeline preview's three sessions, opened from the first three Claude Code sessions
 *  in the list (for the design-parity screenshots); every other session repeats one of them. */
const PREVIEW_FOR_SESSION: Record<string, number> = { [sessionRef(1)]: 0, [sessionRef(4)]: 1, [sessionRef(7)]: 2 };
function timelineLines(args: string[], stdin: string | undefined): string[] | undefined {
  const ref = args[2] ?? "";
  const index = PREVIEW_FOR_SESSION[ref] ?? (parseInt(ref.slice("sref1_".length), 16) || 0) % PREVIEW_SESSION_COUNT;
  const root = sessions.find((s) => s.session_ref === ref)?.project_root ?? "/workspace/openbox";
  return previewTimelineLines(args, stdin, { index, root });
}
/** Saved evidence for the page's lifetime: an activity's Keep this evidence saves what its detail
 *  shows, and Settings → Privacy lists, reads and deletes it. */
const evidence = evidenceArchive((ref, snapshot, activityId) => {
  const [first] = timelineLines(["timeline", "--session-ref", ref, "--snapshot", snapshot, "--activity-id", activityId], undefined) ?? [];
  const doc: unknown = first ? JSON.parse(first) : undefined;
  return isTimeline(doc) && doc.mode === "activity" ? doc : undefined;
});

/**
 * `?taskSuggestion=<kind>` gives the Costs task that status suggestion (an `active_again` task starts
 * completed). A status set on the page sticks until reload and, as in the CLI, clears the suggestion.
 */
const taskSuggestion = new URLSearchParams(window.location.search).get("taskSuggestion");
let taskStatus = taskSuggestion === "active_again" ? "completed" : finopsItems.data.items[0]!.status;
let statusSet = false;
let writes = 0;
const SUGGESTIONS: Record<string, Record<string, unknown>> = {
  ready_to_close: { kind: "ready_to_close", since: "2026-11-12T09:00:00Z", bases: ["origin/main"] },
  idle: { kind: "idle", since: "2026-11-05T09:00:00Z" },
  idle_unmerged: { kind: "idle_unmerged", since: "2026-11-05T09:00:00Z", unmerged: 2 },
  active_again: { kind: "active_again", since: "2026-11-12T09:00:00Z" },
};
/** The task `?finopsAutomatic=1` adds: named by OpenBox, so it reads "Automatic" until the developer renames it. */
const AUTOMATIC_TASK = { ...finopsItems.data.items[0]!, id: "wi_visual_automatic", title: "Release notes draft", title_source: "model", provenance: "provisional" };
function finopsTaskRoute(key: string, stdin: string | undefined): string[] | undefined {
  // Each write moves the ledger's sequence, which is what makes rows read their outcome again.
  if (key === "finops summary --query-stdin") {
    return [JSON.stringify({ ...finopsSummary, data: { ...finopsSummary.data, sequence: finopsSummary.data.sequence + writes } })];
  }
  if (key === "finops items --query-stdin") {
    // The CLI keeps the tasks whose title contains the search text, ignoring case.
    const text = String((JSON.parse(stdin ?? "{}") as { text?: string }).text ?? "").toLowerCase();
    // `?finopsAutomatic=1` adds a task OpenBox named itself (provenance provisional), beside the developer's one.
    const extra = new URLSearchParams(window.location.search).get("finopsAutomatic") === "1" ? [AUTOMATIC_TASK] : [];
    const all: { title: string; [field: string]: unknown }[] = [...finopsItems.data.items, ...extra];
    const items = all.filter((i) => i.title.toLowerCase().includes(text)).map((i) => ({ ...i, status: taskStatus }));
    return [JSON.stringify({ ...finopsItems, data: { ...finopsItems.data, items, total: text ? items.length : finopsItems.data.total + extra.length } })];
  }
  if (key === "finops mutate --request-stdin") {
    taskStatus = (JSON.parse(stdin ?? "{}") as { status?: string }).status ?? taskStatus;
    statusSet = true;
    writes++;
    return [JSON.stringify({ schema_version: 1, finops_version: 1, kind: "mutate", data: { epoch: 1, revision: 2, work_item_id: finopsItems.data.items[0]!.id, duplicate: false } })];
  }
  if (key.startsWith("finops outcome --work-item ")) {
    const suggestion = !statusSet && taskSuggestion ? SUGGESTIONS[taskSuggestion] : undefined;
    return [JSON.stringify({ ...finopsOutcome, data: { ...finopsOutcome.data, ...(suggestion && { suggestion }) } })];
  }
  return undefined;
}

const fallbackTransport: CliTransport = {
  async run(args, stdin, onLine) {
    const key = args.join(" ");
    const saved = evidence(args, stdin);
    if (saved) {
      saved.lines.forEach(onLine);
      return { code: saved.code, stderr: "" };
    }
    const lines = finopsTaskRoute(key, stdin)
      ?? routes[key]
      ?? (args[0] === "attention" && args.includes("resolved") ? routes["attention --state resolved"] : undefined)
      ?? (key.startsWith("attention --session-ref ") ? [chatDecisions(args[2]!)] : undefined)
      ?? (key.startsWith("attention --provider ") ? routes["attention"] : undefined)
      ?? (key.startsWith("timeline --session-ref ") ? timelineLines(args, stdin) : undefined);
    if (!lines) return { code: 1, stderr: `visual fixture has no route for ${key}` };
    lines.forEach(onLine);
    return { code: 0, stderr: "" };
  },
};
// `?hooks=<scenario>` shows where each agent's OpenBox hooks are (see hooks-fixtures.ts): `managed` (every
// agent administrator-owned), `migrate` (Codex's still in the developer's own settings, with Move to
// Administrator Install; `&move=1` presses it), `user-level` (Muse Code in its own settings, as on macOS), and
// `needs-admin` / `declined` (Codex's Protect stops at the administrator step; the page presses it).
const hooksScenario = hooksScenarioOf(new URLSearchParams(window.location.search).get("hooks"));
const acceptanceTransport = hooksTransport(
  ruleRecoveryTransport(activityAcceptanceTransport(fallbackTransport), new URLSearchParams(window.location.search).get("ruleState")),
  hooksScenario,
  status,
);
/** The machine pages (Resources, Storage, Vault) answered from the simulated page's own samples, a copy
 *  for this page so their verbs change it; every other command goes to `inner`. */
function machineSamples(inner: CliTransport): CliTransport {
  const resources = sampleResources(true);
  const storage = sampleStorage(true);
  const vault = sampleVault();
  return {
    async run(args, stdin, onLine, ...rest) {
      const stored = storage(args);
      if (stored) {
        stored.lines.forEach(onLine);
        return { code: stored.code, stderr: stored.stderr };
      }
      const kept = vault(args, stdin);
      if (kept) {
        if (!("lines" in kept)) return kept;
        kept.lines.forEach(onLine);
        return { code: 0, stderr: "" };
      }
      const lines = resources(args);
      if (!lines) return inner.run(args, stdin, onLine, ...rest);
      lines.forEach(onLine);
      return { code: 0, stderr: "" };
    },
  };
}
// The machine pages (Settings › Resources, Storage and Vault) read the simulated page's samples, so they
// can be reviewed here. `?demo=video` layers the fuller simulated data the product demo video
// (demo-video/) is captured from.
const machineTransport = machineSamples(acceptanceTransport);
const fixtureTransport = new URLSearchParams(window.location.search).get("demo") === "video" ? demoVideoTransport(machineTransport) : machineTransport;
// The fixture's read index is always fresh: reads take the app's --no-ingest and report nothing stale,
// and `index refresh` has nothing to ingest.
// `?finopsFail=1` makes the Costs summary and items reads fail, so the screen's Try Again shows.
// `?ruleModel=1` serves the rule-check model (`lms status`) with a Claude Opus compilation selection.
// `?empty=1` is a machine set up but not used yet: its agents are protected, and every history read
// (decisions, sessions, activity, Costs, rules, the day's counts) is empty, so each page shows its
// empty state.
// `?os=windows` shows the screens in Windows wording ("Scan This PC").
const fixtureFlags = new URLSearchParams(window.location.search);
const fixtureStrings = stringsFor(navigator.userAgent, fixtureFlags.get("os"));
const fixtureListTransport: CliTransport = {
  async run(args, stdin, onLine, signal) {
    if (args.join(" ") === "index refresh") {
      onLine(documentLine({ ran: false, took_ms: 0, heartbeat_at: asOf }));
      return { code: 0, stderr: "" };
    }
    const bare = args.filter((arg) => arg !== NO_INGEST);
    if (fixtureFlags.get("finopsFail") === "1" && /^finops (summary|items) /.test(bare.join(" "))) {
      return { code: 1, stderr: "Costs could not read its ledger. Try again." };
    }
    // `?preservation=1` reports saved evidence as available, so Settings → Privacy shows its Saved Evidence card.
    if (fixtureFlags.get("preservation") === "1" && bare.join(" ") === "status --summary") {
      const retention = { retain_days: 7, body_cap_bytes: 524288, soft_limit_bytes: 1073741824, store_bytes: 1048576, window_basis: "utc_calendar_days", estimated_cutoff: "2026-11-14T00:00:00Z", size_pressure: "within_budget", availability: "present", preservation_available: true };
      onLine(documentLine({ ...status, retention }));
      return { code: 0, stderr: "" };
    }
    if (fixtureFlags.get("ruleModel") === "1" && bare.join(" ") === "lms status") {
      onLine(documentLine({ available: true, compilation: { provider: "claude-code", model: "claude-opus-5-5", effort: "high" } }));
      return { code: 0, stderr: "" };
    }
    return fixtureTransport.run(bare, stdin, onLine, signal);
  },
};

// The app's own transport stack: with no app shell here the local store cannot be read, so every
// cached read takes the CLI fallback, as it does on a machine without a store.
const noStore = async () => ({ kind: "fallback" as const, reason: "store_missing" });
const transport = freshTransport(sampleWorkspace(fixtureListTransport), () => fixtureFlags.get("empty") === "1");
const bridge = createBridge(directReadTransport(noIngestTransport(transport), noStore));

// `?mode=cloud` makes the Mac an organization's: Settings shows Organization and offers Switch to Personal.
if (new URLSearchParams(window.location.search).get("mode") === "cloud") {
  for (const key of ["status --summary", "config get --provider claude-code"]) {
    routes[key] = routes[key]!.map((line) => line.replace(/"mode":"standalone"/g, '"mode":"cloud"').replace(/"key":"mode","value":"standalone"/, '"key":"mode","value":"cloud"'));
  }
}

// `?protection=paused` (or `pausing`, `resuming`) is a Mac whose protection is paused, or changing, from
// Settings → General. Its agents stay governed, as Pause leaves the administrator-owned hooks in place;
// a paused status reports health `paused` and no reasons, as `openbox status` does.
const protectionPhase = ["paused", "pausing", "resuming"].find((phase) => phase === fixtureFlags.get("protection"));
if (protectionPhase) {
  routes["status --summary"] = [documentLine(protectionPhase === "paused"
    ? { ...status, protection_lifecycle: protectionPhase, health: "paused", health_reasons: [] }
    : { ...status, protection_lifecycle: protectionPhase })];
}

// `?onboarding=<step>` opens setup at that step, so each onboarding screen can be captured. Before the
// closing page the Mac is a fresh one: Claude Code and Codex installed, Muse Code not, nothing
// protected and no default model saved. `&signedOut=1` also picks Codex, which is signed out.
const ONBOARDING_STEPS: readonly OnboardingStep[] = ["beta", "welcome", "admin", "account", "agents", "settings", "done", "scan", "vault", "multiplayer", "ready"];
const onboardingStep = ONBOARDING_STEPS.find((step) => step === new URLSearchParams(window.location.search).get("onboarding"));
if (onboardingStep && onboardingStep !== "done") {
  const signedOut = new URLSearchParams(window.location.search).get("signedOut") === "1";
  routes["status --summary"] = [documentLine({ ...status, health: "ok", health_reasons: [], tools: [
    { provider: "claude-code", installed: true, selected: true, governed: false, sign_in: "signed_in" },
    { provider: "codex", installed: true, selected: signedOut, governed: false, sign_in: signedOut ? "signed_out" : "signed_in" },
    { provider: "muse", installed: false, selected: false, governed: false },
  ] })];
  routes["config get --checker-options"] = [documentLine({ provider: "", values: [], checker_options: [
    { provider: "claude-code", available: true, sign_in: "signed_in", models: [{ model: "claude-sonnet-5-5", efforts: ["default", "high"] }, { model: "claude-opus-5-5", efforts: ["default", "high", "max"] }] },
    signedOut
      ? { provider: "codex", available: false, reason: "run codex login", sign_in: "signed_out", models: [] }
      : { provider: "codex", available: true, sign_in: "signed_in", models: [{ model: "gpt-6-codex", efforts: ["default", "medium", "high"] }] },
  ] })];
}
routes["config set"] = [JSON.stringify({ schema_version: 1, event: "result", ok: true, changes: [] })];

// `?tour=product|overview` starts that tour the way a person does, from the sidebar's ? menu (Show
// Onboarding, whose Show Me Around runs the first-run tour, or Tour This Page on Overview); `&step=N` then
// presses Next until step N shows. `?help=1` opens the ? menu. Fixture-only flags: nothing in the app reads
// them. No tour starts by itself, so the other captures are never covered by one.
const TOUR_IDS: readonly ("product" | Section)[] = ["product", "overview"];
const tour = TOUR_IDS.find((id) => id === fixtureFlags.get("tour"));
if (onboardingStep) clearOnboardingProgress();
else markOnboardingComplete("standalone");

const query = new URLSearchParams(window.location.search);
const tourStep = Math.max(1, Number(query.get("step") ?? "1") || 1);
/** A section's name in the sidebar, which the fixture clicks to open it. */
const labelOf = (section: Section) => (section === "settings" ? "Settings" : SECTIONS.find((s) => s.key === section)?.label);
const tourPlace = tour === undefined ? undefined : labelOf(tour === "product" ? "overview" : tour);
const progress = () => document.querySelector(".driver-popover-progress-text")?.textContent ?? null;
/** Opens the sidebar's ? menu once the sidebar shows, as a person's click does (Radix opens on pointerdown). */
async function openHelp() {
  const help = await waitFor(() => document.querySelector<HTMLElement>(tourTarget(HELP_TARGET)));
  help?.dispatchEvent(new PointerEvent("pointerdown", { bubbles: true, cancelable: true, button: 0, isPrimary: true, pointerType: "mouse" }));
}
/** Chooses `item` from the ? menu. */
async function fromHelp(item: string) {
  await openHelp();
  (await waitFor(() => [...document.querySelectorAll<HTMLElement>('[role="menuitem"]')].find((i) => i.textContent === item) ?? null))?.click();
}
/** Starts `id` from the ? menu, then presses Next until step `step` shows. */
async function tourTo(id: (typeof TOUR_IDS)[number], step: number) {
  await fromHelp(id === "product" ? "Show Onboarding" : "Tour This Page");
  // Show Onboarding opens on its Welcome screen; its tours start from Show Me Around.
  if (id === "product") (await waitFor(() => [...document.querySelectorAll<HTMLElement>("button")].find((b) => b.textContent === "Show Me Around") ?? null))?.click();
  for (let n = 1; n < step; n++) {
    const shown = await waitFor(() => (progress() ? document.querySelector<HTMLElement>(".driver-popover-next-btn") : null), 8000);
    const before = progress();
    shown?.click();
    await waitFor(() => (progress() !== before ? document.body : null), 8000);
  }
}
const requested = tourPlace ?? (query.get("scenario") === "activity" ? "Activity" : query.get("section") ?? "Overview");
const requestedTab = query.get("tab");
/** Types into a search box the way a person would, so the screen's own debounce runs. */
function typeInto(label: string, text: string) {
  const input = document.querySelector<HTMLInputElement>(`input[aria-label="${CSS.escape(label)}"]`);
  if (!input) return;
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set?.call(input, text);
  input.dispatchEvent(new Event("input", { bubbles: true }));
}
/** Presses the button labelled `name` once it shows and is enabled. */
async function pressButton(name: string) {
  (await waitFor(() => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === name && !b.disabled) ?? null, 8000))?.click();
}
/** Walks Restore Backup to its review as a person would: choose, unlock with a fixture passphrase, review. */
async function openBackupReview() {
  await pressButton("Restore Backup");
  await pressButton("Choose Backup…");
  const field = await waitFor(() => document.querySelector<HTMLInputElement>('[role="dialog"] input[type="password"]'), 8000);
  if (!field) return;
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")?.set?.call(field, "fixture passphrase");
  field.dispatchEvent(new Event("input", { bubbles: true }));
  await pressButton("Review Backup");
}
const later = (ms: number, step: () => void) => new Promise<void>((resolve) => window.setTimeout(() => { step(); resolve(); }, ms));
// `?section=Sessions&session=1` opens the first listed session's timeline, and with `&q=<text>`
// searches it.
const searchText = query.get("q");
function afterRender() {
  window.setTimeout(() => {
    const opened = openSection(requested);
    const tabId = requestedTab && ({ session: "activity-tab-session", findings: "activity-tab-findings", rules: "activity-tab-rules" } as const)[requestedTab as "session" | "findings" | "rules"];
    if (requested === "Activity" && tabId) window.setTimeout(() => document.getElementById(tabId)?.click(), 150);
    if ((requested === "Sessions" || requested === "Workspace") && query.get("session") === "1") {
      void opened.then(() => openFirstSession())
        .then(() => openView(requestedTab ?? "Timeline"))
        .then(() => searchText === null ? undefined : later(400, () => typeInto("Search This Session", searchText)));
    }
    // `?section=Protection&tab=diagnostics` (or `scan`) opens that Protection tab.
    const protectionTab = requestedTab && ({ agents: "Agents", scan: "Scan", diagnostics: "Diagnostics" } as const)[requestedTab as "agents" | "scan" | "diagnostics"];
    if (requested === "Protection" && protectionTab) {
      void later(300, () => [...document.querySelectorAll<HTMLElement>('[role="tab"]')].find((tab) => tab.textContent === protectionTab)?.click());
    }
    // The hooks scenarios that show what a press does: Codex's Protect stopping at the administrator step,
    // and `&move=1` the administrator dialog that moves Codex's hooks.
    const press = hooksScenario === "needs-admin" || hooksScenario === "declined" ? "Set up"
      : hooksScenario === "migrate" && query.get("move") === "1" ? "Lock Catalyst’s checks" : null;
    // `?section=Settings&backup=review` opens Restore Backup's review of the fixture backup.
    if (requested === "Settings" && query.get("backup") === "review") void openBackupReview();
    if (requested === "Protection" && press) {
      void waitFor(() => [...document.querySelectorAll<HTMLButtonElement>("button")].find((b) => b.textContent === press && !b.disabled) ?? null, 8000)
        .then((button) => button?.click());
    }
  }, 100);
  if (tour) void later(600, () => undefined).then(() => tourTo(tour, tourStep));
  // Once the section asked for has opened.
  if (query.get("help") === "1") void later(400, () => undefined).then(openHelp);
}

/** Startup's setup check, read from the fixture's own status (and, before setup is done, its checker
 *  options), so the page opens past the check as a Mac that has finished setup does. */
async function setupPrerequisites(): Promise<SetupPrerequisites> {
  const read = async (args: string[]) => {
    const out = await bridge.runCli(args).done;
    return out.kind === "document" ? out.body : null;
  };
  const current = await read(["status", "--summary"]);
  if (!isStatus(current)) throw new Error("The fixture status could not be read.");
  const options = onboardingStep ? await read(["config", "get", "--checker-options"]) : null;
  const checker_options = Array.isArray(options?.checker_options) ? (options.checker_options as CheckerOption[]) : [];
  return { tools: current.tools, checker_options, mode: current.mode === "cloud" ? "cloud" : "standalone", setup_complete: !onboardingStep };
}

const DESKTOP_ONLY_BACKUP = "Desktop only: nothing was saved or restored in the browser.";
/** Settings → Restore from backup over the CLI's preview golden, which names the personal rules the
 *  restore removes, changes and adds. Choosing and reviewing work; saving and restoring are stand-ins. */
const backupTransfer: BackupTransfer = {
  status: async () => ({ historyAvailable: true, recoveryRequired: false }),
  recover: async () => ({ historyAvailable: true, recoveryRequired: false }),
  choose: async () => "selected",
  export: async () => {
    standIn("Export Backup", DESKTOP_ONLY_BACKUP);
    return "cancelled";
  },
  preview: async () => ({ ...(JSON.parse(previewRules) as Omit<BackupPreview, "handle">), handle: "fixture-preview" }),
  apply: async () => {
    standIn("Restore Backup", DESKTOP_ONLY_BACKUP);
    throw "transfer_failed";
  },
  cancel: async () => undefined,
};

/** The fixture page's services; `?notify=off` starts with notifications off. */
export function fixturesMode(): WebMode {
  return {
    runCli: bridge.runCli,
    platform: {
      ...browserPlatform({ setup: { setupPrerequisites }, runAdmin: () => bridge.runCli(["status", "--summary"]), chooseFolder: async () => null, notificationsOn: fixtureFlags.get("notify") !== "off", feedback: false, strings: fixtureStrings, backupTransfer }),
      workspaceSimulation: true,
      workspaceSession: simulatedWorkspace(sessions, setupPrerequisites),
    },
    setupStep: onboardingStep,
    label: "Simulated acceptance data · rendering evidence only · not live provider evidence",
    afterRender,
  };
}
