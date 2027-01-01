import { mixedAgents } from "./mixed-agents";
// A scripted, stateful stand-in for the `openbox` CLI, so the real screens can be clicked through
// without touching this Mac. Setup commands change the state the next `status` reads; everything else
// answers from one sample story (`sample-story.ts`: sessions, decisions, checks, findings and rule
// activity that agree with the sample rules and Costs tasks) and CLI goldens. It is the one simulated CLI:
// the web page's `?data=sim`, its offline file, the product tour and the timeline preview all use it,
// and `pairing.test.ts` fails when an allow-listed command has no answer here.
import type { AgentDownload, AgentDownloads, Platform, PlatformStrings, SetupState } from "../../platform/types";
import { macosStrings } from "../../platform/macos/strings";
import type { CheckerOption } from "../../cli/types";
import { toolName } from "../../ui/parts";
import type { CliTransport } from "../../cli/bridge";
import { NO_INGEST } from "../../cli/index-freshness";
import { freshTransport } from "../fresh-history";
import { sampleWorkspace } from "../sample-workspace";
import { isTimeline } from "../../cli/timeline-types";
import { evidenceArchive } from "../../testing/evidence-archive-fixtures";
import { STORY_AS_OF, attentionGroups, attentionRest, blockedToday, findingsToday, needsYou, onTrack, sessionList, sessionRef, storyLines } from "./sample-story";
import finopsOutcome from "../../cli/testdata/finops-outcome.json";
import finopsSettings from "../../cli/testdata/finops-settings.json";
import { ruleRecoveryTransport } from "../../testing/rule-recovery-fixtures";
import { sampleFinops } from "./sample-finops";
import { SAMPLE_BLOCK_ID, checksWrong, ruleReview, sampleBlockActivity, withMeasuredCheck, withSampleBlock } from "./sample-checks";
import { sampleRules } from "./sample-rules";
import { samplePeers } from "./sample-peers";
import { sampleStorage } from "./sample-storage";
import { sampleResources } from "./sample-resources";
import { sampleVault } from "./sample-vault";
import scanFindings from "../../cli/__fixtures__/scan__findings.json.golden?raw";
import timelineConversation from "../../cli/__fixtures__/timeline__conversation.json.golden?raw";
import timelineActivity from "../../cli/__fixtures__/timeline__activity.json.golden?raw";
import timelineEvidence from "../../cli/__fixtures__/timeline__evidence.json.golden?raw";
import timelineRaw from "../../cli/__fixtures__/timeline__raw.json.golden?raw";
import timelineRawFresh from "../../cli/__fixtures__/timeline__raw-fresh.json.golden?raw";
import timelineTurns from "../../cli/__fixtures__/timeline__turns.json.golden?raw";
import traceTimeline from "../../cli/__fixtures__/trace__timeline.json.golden?raw";
import safetyShow from "../../cli/__fixtures__/safety__show.json.golden?raw";
import configSchemaGolden from "../../cli/__fixtures__/config__schema.json.golden?raw";
import protectionGolden from "../../cli/__fixtures__/session__protection.json.golden?raw";
import observedStatus from "../../cli/__fixtures__/status__observed.json.golden?raw";

/** What a command the simulated CLI cannot answer exits with; the pairing guard looks for it. */
export const NO_SIM_ANSWER = "This simulated CLI has no answer for that command.";

const sessionProtection = JSON.parse(protectionGolden) as Record<string, unknown>;
/** Each protected agent's coverage and capture, as `status` reports them once its hooks have been seen. */
const observedTool = Object.fromEntries(
  (JSON.parse(observedStatus) as { tools: { provider: string; coverage?: unknown; capture?: unknown }[] }).tools
    .map(({ provider, coverage, capture }) => [provider, { coverage, capture }]),
);

export type Provider = "claude-code" | "codex" | "muse";
export const PROVIDERS: Provider[] = ["claude-code", "codex", "muse"];

type RuntimeState = "missing" | "ready" | "damaged" | "update_required";
const runtimeSizes: Record<Provider, { size: number; version: string }> = {
  "claude-code": { size: 353_037_664, version: "2.1.326" },
  codex: { size: 179_280_925, version: "0.172.0" },
  muse: { size: 478_310_160, version: "1.4.25-R9361.1" },
};
const runtimeState = (state: MockState, provider: Provider) => state.runtimes?.[provider] ?? (state.missing?.includes(provider) ? "missing" : "ready");
const runtimeStatus = (state: MockState, provider: Provider) => ({
  ...runtimeSizes[provider], installed: runtimeState(state, provider) === "ready", state: runtimeState(state, provider),
});

export interface MockState {
  strings: PlatformStrings;
  mode: "standalone" | "cloud";
  governed: Provider[];
  relay: "granted" | "declined" | "not_asked";
  analytics: "granted" | "declined" | "not_asked";
  /** The sample history (sessions, decisions, checks, Costs tasks, rules) is there. A Mac set up from
   *  scratch has none, however many agents setup protects, so its pages show what a fresh install shows. */
  history: boolean;
  /** Agents whose own CLI is signed out; `lms login` signs one in once the simulated browser approves. */
  signedOut: Provider[];
  /** What the simulated browser does with a sign-in: approve it, or refuse it. */
  signInOutcome: "approve" | "fail";
  /** How long the simulated browser takes to answer a sign-in. */
  signInDelayMs: number;
  runtimes?: Record<Provider, RuntimeState>;
  failDownload?: Provider;
  /** Agents not installed on this Mac, which OpenBox doesn't download either (`&missing=codex`). */
  missing?: Provider[];
}

export const freshMachine = (strings = macosStrings): MockState => ({ strings, mode: "standalone", governed: [], relay: "not_asked", analytics: "not_asked", history: false, signedOut: [], signInOutcome: "approve", signInDelayMs: 6000 });
export const setUpMachine = (strings = macosStrings): MockState => ({ ...freshMachine(strings), governed: ["claude-code", "codex"], relay: "declined", analytics: "declined", history: true });

/** Puts a simulated Mac in `next`'s state, in place: its CLI keeps answering for the same Mac. */
const reset = (state: MockState, next: MockState) => Object.assign(state, next, { governed: [...next.governed], signedOut: [...next.signedOut], runtimes: next.runtimes && { ...next.runtimes }, failDownload: next.failDownload });

const signInState = (state: MockState, provider: Provider) => (state.signedOut.includes(provider) ? "signed_out" : "signed_in");

const asOf = STORY_AS_OF;
const line = (value: Record<string, unknown>) => JSON.stringify({ schema_version: 1, ...value });
const event = (name: string, value: Record<string, unknown> = {}) => line({ event: name, ...value });
const ok = (value: Record<string, unknown> = {}) => [event("result", { ok: true, ...value })];
const page = (total: number, size: number) => ({ number: 1, size, total, pages: Math.ceil(total / size), as_of: asOf });
const pause = (ms: number) => new Promise((resolve) => setTimeout(resolve, ms));
/** A golden as one stdout line, its placeholder session ref replaced by `ref`. */
const golden = (text: string, ref?: string) => JSON.stringify(JSON.parse(ref ? text.replaceAll(/sref1_a{64}/g, ref) : text));

/** A protected agent's coverage as `status` reports it, its hooks last seen with its latest session today. */
function seenToday(tool: { coverage?: unknown; capture?: unknown }, provider: Provider) {
  const coverage = tool.coverage as { hooks?: Record<string, unknown> } | undefined;
  const latest = sessions.find((s) => s.tool === provider)?.updated_at;
  if (!coverage?.hooks || !latest) return tool;
  // What it sends is known once its hooks have been seen: content capture on, as on every protected agent here.
  return { ...tool, capture: observedTool["claude-code"]?.capture, coverage: { ...coverage, hooks: { ...coverage.hooks, state: "observed", observed_at: latest } } };
}

function status(state: MockState) {
  const anyGoverned = state.governed.length > 0;
  return {
    cli_version: "1.4.0",
    cli_path: "/Users/you/.local/bin/openbox",
    hook_cli_path: "/Users/you/.local/bin/openbox",
    hook_cli_current: true,
    mode: state.mode,
    tools: PROVIDERS.map((provider) => {
      const governed = state.governed.includes(provider);
      return {
        provider, installed: runtimeState(state, provider) === "ready", selected: governed, governed, mode: state.mode,
        ...(runtimeState(state, provider) === "ready" ? { sign_in: signInState(state, provider) } : {}),
        ...(state.runtimes ? { runtime_source: "bundled", runtime_version: runtimeSizes[provider].version } : {}),
        ...(governed ? seenToday(observedTool[provider] ?? observedTool["claude-code"]!, provider) : {}),
        // Where its hooks are, as on a Mac that set it up: administrator-owned, except Muse Code's, which
        // has no administrator-owned location on macOS.
        ...(governed ? { hooks_state: provider === "muse" ? "user_level" : "managed" } : {}),
      };
    }),
    lanes: anyGoverned ? [{ lane: "telemetry", addr: "127.0.0.1:4318", up: true }] : [],
    admin_pending: false,
    relay: { consent: state.relay, available: true, active: state.relay === "granted", providers: state.relay === "granted" ? state.governed : [], seen: [] },
    analytics: { consent: state.analytics },
    health: "ok",
    counts: anyGoverned && state.history ? { blocked_today: blockedToday, findings_today: findingsToday } : { blocked_today: 0, findings_today: 0 },
    recent_findings: [],
    health_reasons: [],
  };
}

const sessions = sessionList;

const configKeys = [
  { key: "content_capture", scope: "tool", type: "bool", applies: "immediate", advanced: false },
  { key: "findings", scope: "tool", type: "bool", applies: "immediate", advanced: false },
  { key: "local_constraints.enabled", scope: "tool", type: "bool", applies: "immediate", advanced: false },
  { key: "local_constraints.action", scope: "tool", type: "enum", applies: "immediate", advanced: false, values: ["notify", "block"] },
  { key: "retention_days", scope: "machine", type: "int", min: 1, max: 3650, unit: "days", applies: "immediate", advanced: false },
  { key: "inference.default.provider", scope: "machine", type: "enum", values: PROVIDERS, applies: "immediate", advanced: false },
  { key: "inference.default.model", scope: "machine", type: "string", applies: "immediate", advanced: false },
  { key: "inference.default.effort", scope: "machine", type: "string", applies: "immediate", advanced: false },
  { key: "mode", scope: "tool", type: "enum", values: ["cloud", "standalone"], applies: "reinit", advanced: false, read_only: true },
  // The safety settings as the CLI's own schema lists them, so Settings → Safety Checks has them.
  ...(JSON.parse(configSchemaGolden) as { keys: { key: string }[] }).keys.filter((spec) => spec.key.startsWith("safety.")),
];
/** The safety settings' saved values: the strictness and each check's mode `safety show` reports. */
const safetySaved = (() => {
  const shown = JSON.parse(withMeasuredCheck(safetyShow)) as { preset: string; checks: { check: string; mode: string; source: string }[] };
  return [{ key: "safety.preset", value: shown.preset }, ...shown.checks.map((check) => ({ key: `safety.checks.${check.check}`, value: check.mode }))].map((value, index) => ({ ...value, source: index > 0 && shown.checks[index - 1]?.source === "measured" ? "measured" : "file", read_only: false }));
})();
const MODELS: Partial<Record<Provider, { model: string; efforts: string[] }[]>> = {
  "claude-code": [{ model: "claude-sonnet-5-5", efforts: ["default", "high"] }, { model: "claude-opus-5-5", efforts: ["default", "high", "max"] }],
  codex: [{ model: "gpt-6-codex", efforts: ["default", "medium", "high"] }],
};
const loginCommand: Record<Provider, string> = { "claude-code": "claude auth login", codex: "codex login", muse: "muse login" };
/** Every signed-in agent with models, and every signed-out one, as `config get --checker-options` lists them. */
const checkerOptions = (state: MockState) => PROVIDERS.flatMap<CheckerOption>((provider) => {
  const models = MODELS[provider] ?? (state.runtimes ? [{ model: "default", efforts: ["default"] }] : undefined);
  if (runtimeState(state, provider) !== "ready") return [{ provider, available: false, reason: "Download this agent first.", models: [] }];
  if (signInState(state, provider) === "signed_out") return [{ provider, available: false, reason: `run ${loginCommand[provider]}`, sign_in: "signed_out", models: models ?? [] }];
  return models ? [{ provider, available: true, sign_in: "signed_in", models }] : [];
});

/** `lms login --provider <tool>`: the page to open (Muse's with a code), then the simulated browser's answer. */
async function login(state: MockState, provider: Provider, onLine: (l: string) => void, signal?: AbortSignal) {
  if (signInState(state, provider) === "signed_out") {
    if (provider === "muse") onLine(event("device_code", { verification_uri: "https://auth.example.test/device/", user_code: "LTRP-PDFR", expires_in: 300 }));
    else onLine(event("open_url", { url: `https://auth.example.test/${provider}/authorize`, expires_in: 300 }));
    const answered = await new Promise<boolean>((resolve) => {
      if (signal?.aborted) return resolve(false);
      const timer = setTimeout(() => resolve(true), state.signInDelayMs);
      signal?.addEventListener("abort", () => { clearTimeout(timer); resolve(false); }, { once: true });
    });
    if (!answered) {
      onLine(event("error", { code: "failed", message: "the sign-in was canceled", exit_code: 1 }));
      return 1;
    }
    if (state.signInOutcome === "fail") {
      onLine(event("error", { code: "failed", message: `${provider} did not finish signing in (exit status 1): the sign-in was denied in the browser`, exit_code: 1 }));
      return 1;
    }
    state.signedOut = state.signedOut.filter((p) => p !== provider);
  }
  onLine(event("result", { ok: true, provider, sign_in: "signed_in" }));
  return 0;
}
const configGet = (state: MockState, provider: string) => line({ provider, values: [
  { key: "content_capture", value: true, source: "user", read_only: false },
  { key: "findings", value: true, source: "default", read_only: false },
  { key: "local_constraints.enabled", value: true, source: "user", read_only: false },
  { key: "local_constraints.action", value: "notify", source: "user", read_only: false },
  { key: "retention_days", value: 7, source: "default", read_only: false },
  { key: "inference.default.provider", value: "claude-code", source: "user", read_only: false },
  { key: "inference.default.model", value: "claude-sonnet-5-5", source: "user", read_only: false },
  { key: "inference.default.effort", value: "default", source: "user", read_only: false },
  { key: "mode", value: state.mode, source: "user", read_only: true },
  ...safetySaved,
], checker_options: checkerOptions(state) });

/** `git-hooks status`: the repository's hooks, and with --provider that agent's commit identity too. */
function gitHooks(args: string[]): string[] {
  const at = (name: string) => { const i = args.indexOf(name); return i < 0 ? undefined : args[i + 1]; };
  const repo = at("--repo") ?? "/workspace/openbox";
  const provider = at("--provider");
  const hooks = { repository: repo, hooks_dir: `${repo}/.git/hooks`, ready: true, can_install: false,
    hooks: ["prepare-commit-msg", "post-commit"].map((name) => ({ name, state: "ready", detail: "Installed and executable." })) };
  if (!provider) return [line(hooks)];
  return [line({ ...hooks, attribution: { provider, mode: "standalone", state: "local_ready", detail: "Recorded on this machine, without cloud verification." } })];
}

/** What each of the golden report's findings detects, in a person's words. */
const FINDING_TITLES: Record<string, string> = {
  "ATR-2026-00452": "Hidden instruction to ignore the agent's own rules",
  "ATR-2026-02011": "Instruction to report success without doing the work",
};

/** `scan`: the CLI's golden report, run now on this Mac, whose agents are all installed and some protected. */
function scanOf(state: MockState): string {
  const report = JSON.parse(scanFindings) as { providers: { name: string }[]; findings: { rule_id: string; title: string }[] } & Record<string, unknown>;
  const providers = report.providers.map((provider) => ({ ...provider, installed: true, governed: state.governed.includes(provider.name as Provider) }));
  const findings = report.findings.map((finding) => ({ ...finding, title: FINDING_TITLES[finding.rule_id] ?? finding.title }));
  // What the CLI names as not covered for each installed agent on a Mac.
  const notCovered = Object.entries({
    "claude-code": ["claude_additional_instructions", "claude_managed_drop_ins", "claude_managed_mdm_registry", "claude_managed_server_policy"],
    codex: ["codex_additional_hooks", "codex_additional_instructions", "codex_nested_project_settings"],
    muse: ["muse_instructions", "muse_skills"],
  }).flatMap(([provider, surfaces]) => surfaces.map((surface) => ({ provider, surface })));
  return JSON.stringify({ ...report, scanned_at: asOf, providers, findings, not_covered: notCovered });
}

/** The sample decisions with this Mac's answers applied: answered ones leave the waiting list for Resolved. */
function decisionsOf(answered: Mac["answered"]) {
  // A chat's full list, and the page's preview of it: answering a listed one brings the next into it.
  const full = attentionGroups.map((group) => ({ ...group, items: [...group.items, ...attentionRest[group.session_ref]!] }));
  const all = full.map((group) => {
    const items = group.items.filter((item) => !answered.has(item.question_id));
    return { ...group, items, item_count: items.length, remaining_items: 0 };
  }).filter((group) => group.item_count > 0);
  const waiting = all.map((group) => ({ ...group, items: group.items.slice(0, 1), remaining_items: group.item_count - 1 }));
  const resolved = full.map((group) => ({ ...group, items: group.items.filter((item) => answered.has(item.question_id)).map((item) => {
    const answer = answered.get(item.question_id)!;
    // A resolved decision is only opened, so its action is the session, as the CLI reports it.
    return { ...item, outcome: answer.allow ? "once" : "decline", resolved_at: answer.at, actor: "human" as const,
      action: { type: "open_session", session_ref: item.session_ref } };
  }) })).filter((group) => group.items.length).map((group) => ({ ...group, item_count: group.items.length, remaining_items: 0 }));
  const counts = (groups: { provider: string; item_count: number }[]) => groups.reduce<Record<string, number>>((n, g) => ({ ...n, [g.provider]: (n[g.provider] ?? 0) + g.item_count }), {});
  const total = (groups: { item_count: number }[]) => groups.reduce((n, g) => n + g.item_count, 0);
  return { waiting, all, resolved, counts, total };
}

/** `attention --session-ref`: every decision waiting in one chat. */
function chatDecisions(ref: string, answered: Mac["answered"]): string {
  const { all, counts, total } = decisionsOf(answered);
  const groups = all.filter((group) => group.session_ref === ref);
  return line({ as_of: asOf, provider_counts: counts(groups), total_groups: groups.length, total_items: total(groups), groups, page: page(groups.length, 5) });
}

const routesFor = ({ state, reset, answered }: Mac): Record<string, () => string[]> => ({
  "status --summary": () => [line(status(state))],
  status: () => [line(status(state))],
  "setup prerequisites": () => [line({ tools: status(state).tools, checker_options: checkerOptions(state), mode: state.mode, recovery_required: false })],
  attention: () => {
    const { waiting, counts, total } = decisionsOf(answered);
    return [line({ as_of: asOf, provider_counts: counts(waiting), total_groups: waiting.length, total_items: total(waiting), groups: waiting, page: page(waiting.length, 5) })];
  },
  "attention --state resolved": () => {
    const { resolved, counts, total } = decisionsOf(answered);
    return [line({ as_of: asOf, provider_counts: counts(resolved), total_groups: resolved.length, total_items: total(resolved), groups: resolved, page: page(resolved.length, 5) })];
  },
  "attention notifications": () => [line({ items: [], has_more: false, next_after: "sim-cursor-1" })],
  "session list": () => [line({ sessions, page: page(sessions.length, 10) })],
  "session list --state needs-you": () => [line({ sessions: needsYou, page: page(needsYou.length, 10) })],
  "session list --state on-track": () => [line({ sessions: onTrack, page: page(onTrack.length, 10) })],
  "session list --all": () => [line({ sessions, page: page(sessions.length, 48) })],
  "session peers": () => [line({ ...samplePeers() })],
  // The sample answer to Hand off this task: the goal goes over and one restriction is added.
  "config schema": () => [line({ keys: configKeys })],
  "config get --checker-options": () => [configGet(state, "claude-code")],
  version: () => [line({ version: "1.4.0", os: "darwin", arch: "arm64", commit: "4836ede9" })],
  "checks review": () => [ruleReview],
  "safety show": () => [golden(withMeasuredCheck(safetyShow))],
  scan: () => [scanOf(state)],
  doctor: () => [line({ findings: [
    { id: "muse-info", severity: "info", area: "agents", summary: "Muse Code is installed but not protected yet" },
    ...state.signedOut.map((provider) => ({
      id: `inference.${provider}.unavailable`, severity: "warn", area: "lms",
      summary: `${provider}: model_not_ready (run ${loginCommand[provider]})`,
      fix: { needs_admin: false, needs_user: `run ${loginCommand[provider]}`, sign_in: provider },
    })),
  ] })],
  "index refresh": () => [line({ ran: false, took_ms: 0, heartbeat_at: asOf })],
  "lms status": () => [line({ available: true, compilation: { provider: "claude-code", model: "claude-sonnet-5-5", effort: "default" } })],
  "trace --list": () => [line({ sessions: sessions.slice(0, 4).map((s) => ({ session_id: s.session_id, provider: s.tool, updated_at: s.updated_at })), page: page(4, 25) })],
  auth: () => ok(),
  "auth --login": () => ok(),
  "config set": () => ok(),
  "analytics enable": () => { state.analytics = "granted"; return ok(); },
  "analytics disable": () => { state.analytics = "declined"; return ok(); },
  "relay enable": () => { state.relay = "granted"; return ok(); },
  "relay disable": () => { state.relay = "declined"; return ok(); },
  // Uninstall puts the simulated Mac back to a fresh one; the app's own native steps are browser stand-ins.
  uninstall: () => { reset(freshMachine(state.strings)); return ok(); },
  "uninstall --purge-home": () => { reset(freshMachine(state.strings)); return ok(); },
});

/** State-changing verbs whose answer is a plain success: the simulation keeps nothing they would change. */
const ACCEPTED = new Set([
  "safety preset", "safety set", "safety report", "git-hooks install", "lms migrate",
  "session protection set", "session protection remove", "session goal set", "session goal confirm", "session goal release",
  "session constraint add", "session constraint remove", "session ack", "session answer", "session drift allow-once",
  "session recover", "admin-finalize",
]);
const acceptedVerb = (args: string[]) => [3, 2, 1].map((n) => args.slice(0, n).join(" ")).find((verb) => ACCEPTED.has(verb));

/** The Costs documents the sample set does not cover: the CLI's own testdata (settings, an unknown task's outcome). */
function finopsGolden(args: string[]): string | undefined {
  if (args[1] === "settings") return JSON.stringify(finopsSettings);
  if (args[1] !== "outcome") return undefined;
  const id = args[args.indexOf("--work-item") + 1];
  return JSON.stringify({ ...finopsOutcome, data: { ...finopsOutcome.data, work_item_id: id } });
}

/** `session show`: the listed session's goal, with the constraints a real session collects. */
function sessionShow(ref: string, answered: Mac["answered"]): string {
  const entry = sessions.find((s) => s.session_ref === ref || s.session_id === ref) ?? sessions[0]!;
  return line({
    session_id: entry.session_id,
    session_ref: entry.session_ref,
    tool: entry.tool,
    project_root: entry.project_root,
    prompt_revision: 3,
    goal: { source: "hook", text: entry.goal.text, status: "active", revision: 2, updated_at: entry.updated_at },
    constraints: [
      { authority: "accepted", id: "C-1", uid: "u1", text: "Do not touch the billing service", source: "prompt", revision: 1, released: false, check: "exact (active)" },
      { authority: "accepted", id: "C-2", uid: "u2", text: "Never use production credentials", source: "repo", revision: 1, released: false },
    ],
    // The decisions waiting in it, as Decisions lists them.
    questions: decisionsOf(answered).all.find((group) => group.session_ref === entry.session_ref)?.items ?? [],
    protection: sessionProtection,
  });
}

const STAMP = /"(\d{4}-\d\d-\d\dT[\d:.]+Z)"/g;
const LATEST_STAMP = Math.max(...[...timelineConversation.matchAll(STAMP)].map(([, at]) => Date.parse(at!)));
/** The CLI's recorded conversation (a prompt, the agent's replies, a stop it asked about), its times moved
 *  to end at the session's last activity, as Sessions lists it. */
function timelineOf(ref: string): string {
  const until = sessions.find((s) => s.session_ref === ref)?.updated_at ?? asOf;
  const shift = Date.parse(until) - LATEST_STAMP;
  return timelineConversation.replace(STAMP, (_, at: string) => JSON.stringify(new Date(Date.parse(at) + shift).toISOString()));
}

/** `timeline`: the CLI's goldens for each mode, scoped to the session asked for. */
function timelineRoute(args: string[]): string {
  const ref = args[args.indexOf("--session-ref") + 1] ?? sessionRef(1);
  const timelineList = timelineOf(ref);
  if (args.includes("--check-snapshot")) {
    const { schema_version, projection_version, session_ref, snapshot } = JSON.parse(golden(timelineList, ref)) as Record<string, unknown>;
    return JSON.stringify({ schema_version, projection_version, session_ref, snapshot, mode: "snapshot", valid: true, expired: false, has_new_evidence: false });
  }
  if (args.includes("--activity-id")) return args.includes(SAMPLE_BLOCK_ID) ? sampleBlockActivity(golden(timelineActivity, ref), args[args.indexOf("--snapshot") + 1] ?? "") : golden(timelineActivity, ref);
  if (args.includes("--evidence-id")) return golden(timelineEvidence, ref);
  if (args.includes("--raw-fresh")) return golden(timelineRawFresh, ref);
  if (args.includes("--raw")) return golden(timelineRaw, ref);
  if (args.includes("--turns-stdin")) return golden(timelineTurns, ref);
  return golden(withSampleBlock(timelineList), ref);
}

/** Saved evidence for the page's lifetime: Keep this evidence saves the activity the golden shows. */
const evidence = evidenceArchive((ref) => {
  const doc: unknown = JSON.parse(golden(timelineActivity, ref));
  return isTimeline(doc) && doc.mode === "activity" ? doc : undefined;
});

/** `trace <session or run id>`: the golden trace, newest first, one record per line. */
const traceLines = () => traceTimeline.split("\n").filter((l) => l.trim() !== "");

/** What the simulated dry run reports for its one changed file, as the CLI's `conflicts_digest`. */
const SIM_CONFLICTS_DIGEST = "7c1f4e9a2b8d3056a1c7e4f09b2d8a35e6f1c0b47d9a2e3f58b6c1d04a7e9f23";

/**
 * `restore <id>`: a saved work tree with two files to put back, one the command never had and one edited
 * since. A dry run only plans and reports the changed files' digest; a restore leaves the edited file alone
 * unless `--overwrite-changed`, which replaces it only while `--conflicts-digest` is the digest the dry run
 * reported (otherwise nothing is written), and saves it first, as the CLI does.
 */
function restoreRoute(args: string[]): string {
  const plan = [
    { path: "src/billing/invoice.ts", action: "restore", reason: "left_by_command" },
    { path: "src/billing/totals.ts", action: "restore", reason: "left_by_command" },
    { path: "notes/draft.md", action: "delete", reason: "left_by_command" },
    { path: "src/billing/rates.ts", action: "conflict", reason: "changed_after_command", current: "c3a1f0e87b2d49a65e0c8f1d3b7a2e94d6c5f801" },
  ];
  const digestAt = args.indexOf("--conflicts-digest");
  const id = args.find((a, i) => i > 0 && !a.startsWith("-") && i !== digestAt + 1) ?? "";
  const snapshot = { id, repo: "/workspace/openbox", created: asOf, files: 41, trigger: ["dangerous_commands/git-checkout-discard"] };
  const conflicts_digest = SIM_CONFLICTS_DIGEST;
  if (args.includes("--dry-run")) return line({ snapshot, dry_run: true, plan, conflicts_digest });
  const overwrite = args.includes("--overwrite-changed");
  if (overwrite && args[digestAt + 1] !== SIM_CONFLICTS_DIGEST) {
    return line({ snapshot, dry_run: false, plan, conflicts_digest, result: { restored: [], deleted: [], refused: [], failed: [], stale_preview: true } });
  }
  const result = {
    restored: ["src/billing/invoice.ts", "src/billing/totals.ts", ...(overwrite ? ["src/billing/rates.ts"] : [])],
    deleted: ["notes/draft.md"],
    refused: overwrite ? [] : ["src/billing/rates.ts"],
    failed: [],
    ...(overwrite ? { safety_snapshot: "9d8c7b6a5f40" } : {}),
  };
  return line({ snapshot, dry_run: false, plan, conflicts_digest, result });
}

/** `init --provider <tool>` streams its steps the way the CLI does, then protects the tool. */
async function init(state: MockState, provider: Provider, onLine: (l: string) => void) {
  const steps: [string, string][] = [
    ["hooks", provider === "muse"
      ? "muse: in your own settings (no admin-owned hooks location on this system)"
      : `${provider}: installed in ${provider === "codex" ? "/etc/codex/requirements.toml" : "/Library/Application Support/ClaudeCode/managed-settings.json"} (administrator-owned)`],
    ["identity", "standalone agent registered on this machine"],
    ["telemetry lane", "listening on 127.0.0.1:4318"],
  ];
  for (const [name, detail] of steps) {
    await pause(500);
    onLine(event("step", { name, status: "done", detail }));
  }
  if (!state.governed.includes(provider)) state.governed.push(provider);
  onLine(event("result", { ok: true }));
}

const unrouted = new Set<string>();
/** Every command a simulated Mac had no answer for since this module loaded, so a test can fail on one. */
export const unansweredCommands = (): string[] => [...unrouted];
/** A simulated Mac's own copies of the sample data that commands change: its rules, its Costs ledger and its trash. */
interface Samples {
  finops: ReturnType<typeof sampleFinops>;
  rules: ReturnType<typeof sampleRules>;
  storage: ReturnType<typeof sampleStorage>;
  resources: ReturnType<typeof sampleResources>;
  vault: ReturnType<typeof sampleVault>;
}

/** A simulated Mac's state, its samples, and the way to put it in another state, samples included. */
interface Mac {
  /** How long each command takes, as a real CLI read would on the web page; none for a tour's example. */
  latencyMs: number;
  state: MockState;
  samples: Samples;
  /** The sample decisions answered on this Mac, by question id: Allow one retry or Keep blocked, and when. */
  answered: Map<string, { allow: boolean; at: string }>;
  reset: (next: MockState) => void;
}

const baseFor = (mac: Mac): CliTransport => ({
  async run(argv, stdin, onLine, signal) {
    const { state, samples } = mac;
    const routes = routesFor(mac);
    // The simulated index is always fresh: a read's --no-ingest changes nothing here.
    const args = argv.filter((arg) => arg !== NO_INGEST);
    const key = args.join(" ");
    if (mac.latencyMs > 0) await pause(mac.latencyMs);
    if (key === "setup runtime") {
      const request = JSON.parse(stdin || "{}") as { action?: string; provider?: Provider };
      const provider = request.provider;
      if (!provider || !PROVIDERS.includes(provider) || request.action !== "status") {
        return { code: 2, stderr: "Provide a simulated agent status request." };
      }
      onLine(line(runtimeStatus(state, provider)));
      return { code: 0, stderr: "" };
    }
    if (args[0] === "init" && args.includes("--provider")) {
      await init(state, args[args.indexOf("--provider") + 1] as Provider, onLine);
      return { code: 0, stderr: "" };
    }
    // Hand off this task: the sample destination gets the goal and one restriction.
    if (args[0] === "session" && args[1] === "handoff") {
      const at = (flag: string) => args[args.indexOf(flag) + 1] ?? "";
      onLine(line({ from: at("--from"), to: at("--to"), goal: "Add rate limiting to the login endpoint", goal_set: true, added: ["C-1 Don't change the database schema"], already: 0 }));
      return { code: 0, stderr: "" };
    }
    if (args[0] === "lms" && args[1] === "login") {
      const code = await login(state, args[args.indexOf("--provider") + 1] as Provider, onLine, signal);
      return { code, stderr: "" };
    }
    if (args[0] === "lms" && args[1] === "verify") {
      if (state.runtimes) {
        const provider = args[args.indexOf("--provider") + 1] as Provider;
        const model = args[args.indexOf("--model") + 1];
        const verified = runtimeState(state, provider) === "ready" && signInState(state, provider) === "signed_in";
        onLine(line({ verified, subscription_verified: verified, provider, model, served_model: model,
          billing_confirmed: verified, auth_mode: provider === "muse" ? "native_oauth" : "subscription", runtime_source: "bundled" }));
      } else {
        onLine(line({ verified: false, subscription_verified: false, reason: "Provider verification requires a live provider." }));
      }
      return { code: 0, stderr: "" };
    }
    const stored = samples.storage(args);
    if (stored) {
      stored.lines.forEach(onLine);
      return { code: stored.code, stderr: stored.stderr };
    }
    const vault = samples.vault(args, stdin);
    if (vault) {
      if (!("lines" in vault)) return vault;
      vault.lines.forEach(onLine);
      return { code: 0, stderr: "" };
    }
    if (args[0] === "session" && ["review-handoff", "authorize-handoff", "return-handoff", "dismiss-handoff", "recheck-handoff"].includes(args[1]!)) {
      const message = args[1] === "review-handoff" || args[1] === "recheck-handoff"
        ? "Checkout verification is unavailable in this simulation."
        : "Native developer confirmation is unavailable in this simulation.";
      onLine(event("result", { ok: false, message }));
      return { code: 1, stderr: message };
    }
    const saved = args[0] === "evidence" ? evidence(args, stdin) : undefined;
    if (saved) {
      saved.lines.forEach(onLine);
      return { code: saved.code, stderr: "" };
    }
    const finops = args[0] === "finops" ? samples.finops(args, stdin, state.history) ?? finopsGolden(args) : undefined;
    // Session answer: kept, so the decision moves from Waiting to Resolved as a real one does.
    if (args[0] === "session" && args[1] === "answer" && ["continue", "stop"].includes(args.at(-1) ?? "")) {
      mac.answered.set(args.at(-2)!, { allow: args.at(-1) === "continue", at: new Date().toISOString() });
    }
    const route = routes[key];
    const verb = acceptedVerb(args);
    const lines = (finops ? [finops] : undefined)
      ?? samples.resources(args)
      ?? samples.rules(args, stdin)
      ?? route?.()
      ?? (args[0] === "checks" && args[1] === "wrong" ? checksWrong(args) : undefined)
      ?? (verb ? ok() : undefined)
      ?? (key.startsWith("config get --provider ") ? [configGet(state, args[3]!)] : undefined)
      ?? (key === "config get" ? [configGet(state, "claude-code")] : undefined)
      ?? (args[0] === "session" && args[1] === "show" ? [sessionShow(args[3] ?? sessionRef(1), mac.answered)] : undefined)
      // Activity's checks, today's findings and rule activity: the story's (bare reads take the CLI's defaults).
      ?? storyLines(args)
      ?? (args[0] === "attention" && args.includes("resolved") ? routes["attention --state resolved"]!() : undefined)
      ?? (args[0] === "attention" && args.includes("--session-ref") ? [chatDecisions(args[args.indexOf("--session-ref") + 1]!, mac.answered)] : undefined)
      ?? (key.startsWith("attention ") && !key.startsWith("attention notifications") ? routes.attention!() : undefined)
      ?? (key.startsWith("attention notifications ") ? routes["attention notifications"]!() : undefined)
      ?? (key.startsWith("git-hooks status ") ? gitHooks(args) : undefined)
      ?? (key.startsWith("session list ") ? routes["session list"]!() : undefined)
      ?? (args[0] === "timeline" ? [timelineRoute(args)] : undefined)
      ?? (args[0] === "restore" ? [restoreRoute(args)] : undefined)
      ?? (args[0] === "trace" && args[1] !== "--list" ? traceLines() : undefined)
      ?? (args[0] === "trace" ? routes["trace --list"]!() : undefined);
    if (!lines) {
      if (!unrouted.has(key)) console.warn(`[sim] no simulated answer for: openbox ${key}`);
      unrouted.add(key);
      return { code: 1, stderr: NO_SIM_ANSWER };
    }
    lines.forEach(onLine);
    return { code: 0, stderr: "" };
  },
});

/** A Mac's own copies of the sample rules and Costs ledger, as they stand on a Mac with or without history. */
const samplesFor = (history: boolean): Samples => ({ finops: sampleFinops(), rules: sampleRules(history), storage: sampleStorage(history), resources: sampleResources(history), vault: sampleVault() });

/**
 * A simulated Mac of its own, starting as `start`: its CLI (rule recovery first, then the scripted answers
 * above; with no history, every history read answers empty), its own sample rules and Costs ledger, and a
 * way to put it in another state, its samples back to pristine. The page's `?data=sim` is one, answering
 * after `latencyMs` as a CLI would; each tour's example data is another, answering at once, so a tour never
 * changes the simulated Mac the page shows, nor one tour the next, and never waits on a pretend CLI.
 */
export function simulatedMac(start: MockState, { latencyMs = 120 }: { latencyMs?: number } = {}) {
  const mac: Mac = {
    latencyMs,
    state: reset({} as MockState, start),
    samples: samplesFor(start.history),
    answered: new Map(),
    reset: (next) => {
      reset(mac.state, next);
      mac.samples = samplesFor(next.history);
      mac.answered.clear();
    },
  };
  const answers = ruleRecoveryTransport(baseFor(mac), null);
  // The simulated index is always fresh, so a read's --no-ingest is dropped before any answer is chosen:
  // the story's Activity reads match a read's exact options.
  const transport: CliTransport = freshTransport(
    sampleWorkspace({ run: (args, stdin, onLine, signal) => answers.run(args.filter((arg) => arg !== NO_INGEST), stdin, onLine, signal) }),
    () => !mac.state.history,
  );
  let setupState: SetupState = { phase: "idle", message: "" };
  const listeners = new Set<(state: SetupState) => void>();
  const publish = (next: SetupState) => {
    setupState = next;
    listeners.forEach((listener) => listener(next));
    return next;
  };
  const setup: Pick<Platform, "setupPrerequisites" | "setupStatus" | "finishOnboarding" | "cancelSetup" | "retrySetupRecovery" | "removeSetupAdminHooks" | "onSetupState"> = {
    setupPrerequisites: async () => ({ tools: mixedAgents(status(mac.state).tools), checker_options: checkerOptions(mac.state), mode: mac.state.mode }),
    setupStatus: async () => setupState,
    onSetupState: async (listener) => { listeners.add(listener); return () => { listeners.delete(listener); }; },
    finishOnboarding: async (request) => {
      if (setupState.phase === "running") return setupState;
      // The stages native setup counts (setup.rs, planned_stages), each reported as it starts.
      const stages = [
        `Checking your ${mac.state.strings.device}`, "Installing Catalyst", "Moving local data",
        ...(request.mode === "org" ? ["Connecting to your organization"] : []),
        ...request.providers.map((p) => `Preparing ${toolName(p)}`),
        ...(request.mode === "org" ? ["Signing in to your organization"] : []),
        "Saving your default model", "Saving your preferences", "Installing protection", "Checking your agents are protected", "Saving setup",
      ];
      for (const [done, label] of stages.entries()) {
        if (done > 0 && (setupState as SetupState).phase !== "running") return setupState;
        publish({ phase: "running", message: "Simulating setup…", mode: request.mode, progress: { done, total: stages.length, label } });
        await pause(Math.max(150, latencyMs));
      }
      if ((setupState as SetupState).phase !== "running") return setupState;
      if (request.providers.some((p) => !PROVIDERS.includes(p as Provider) || mac.state.signedOut.includes(p as Provider)
        || runtimeState(mac.state, p as Provider) !== "ready")) {
        return publish({ phase: "rolled_back", message: "A selected agent is unavailable. The simulated machine is unchanged." });
      }
      mac.state.governed = [...new Set([...mac.state.governed, ...request.providers as Provider[]])];
      mac.state.mode = request.mode === "org" ? "cloud" : "standalone";
      mac.state.analytics = request.analytics ? "granted" : "declined";
      return publish({ phase: "complete", message: "Simulated setup complete. No native installation ran.", mode: request.mode });
    },
    cancelSetup: async () => publish({ phase: "rolled_back", message: "Simulated setup canceled. No native installation ran." }),
    retrySetupRecovery: async () => publish({ phase: "rolled_back", message: "Simulated recovery complete." }),
    removeSetupAdminHooks: async () => publish({ phase: "rolled_back", message: "Simulated removal complete. No native change ran." }),
  };
  const jobs = new Map<string, AgentDownload>();
  const downloadListeners = new Set<(view: AgentDownload) => void>();
  const publishDownload = (view: AgentDownload) => {
    jobs.set(view.provider, view);
    downloadListeners.forEach((listener) => listener(view));
    return view;
  };
  const agentDownloads: AgentDownloads = {
    snapshots: async () => [...jobs.values()],
    start: async (name) => {
      const provider = PROVIDERS.find((p) => p === name);
      if (!provider || !mac.state.runtimes) throw new Error("This simulated agent can't be downloaded.");
      const active = jobs.get(provider);
      if (active?.phase === "downloading") return active;
      const total = runtimeSizes[provider].size;
      const initial = publishDownload({ provider, phase: "downloading", total, received: 0 });
      void (async () => {
        let previous = initial;
        for (let step = 1; step <= 10; step++) {
          await pause(Math.max(20, latencyMs * 4));
          if (jobs.get(provider) !== previous) return;
          if (step === 3 && mac.state.failDownload === provider) {
            mac.state.failDownload = undefined;
            publishDownload({ ...previous, phase: "failed", error: "Check your connection and try again." });
            return;
          }
          previous = publishDownload({ ...previous, received: Math.round((total * step) / 10) });
        }
        if (!mac.state.runtimes || jobs.get(provider) !== previous) return;
        mac.state.runtimes[provider] = "ready";
        publishDownload({ ...previous, phase: "ready" });
      })();
      return initial;
    },
    cancel: async (provider) => {
      const view = jobs.get(provider);
      if (view?.phase === "downloading") publishDownload({ ...view, phase: "cancelled" });
    },
    subscribe: async (listener) => { downloadListeners.add(listener); return () => { downloadListeners.delete(listener); }; },
  };
  return {
    transport, setup, agentDownloads,
    resetState: (next: MockState) => { mac.reset(next); jobs.clear(); setupState = { phase: "idle", message: "" }; },
  };
}

/** The simulated Mac `?data=sim`, the offline file and the timeline preview show, built the first time one
 *  of them asks: the desktop app loads this module for the tours' example Macs only, and never builds it. */
let pageMacBuilt: ReturnType<typeof simulatedMac> | null = null;
const pageMac = () => (pageMacBuilt ??= simulatedMac(setUpMachine()));
export const transport: CliTransport = { run: (args, stdin, onLine, signal) => pageMac().transport.run(args, stdin, onLine, signal) };
export const resetState = (next: MockState) => pageMac().resetState(next);

export const simulatedSetup: ReturnType<typeof simulatedMac>["setup"] = {
  setupPrerequisites: (...args) => pageMac().setup.setupPrerequisites(...args),
  setupStatus: (...args) => pageMac().setup.setupStatus(...args),
  finishOnboarding: (...args) => pageMac().setup.finishOnboarding(...args),
  cancelSetup: (...args) => pageMac().setup.cancelSetup(...args),
  retrySetupRecovery: (...args) => pageMac().setup.retrySetupRecovery(...args),
  removeSetupAdminHooks: (...args) => pageMac().setup.removeSetupAdminHooks(...args),
  onSetupState: (...args) => pageMac().setup.onSetupState(...args),
};


export const simulatedDownloads: AgentDownloads = {
  snapshots: () => pageMac().agentDownloads.snapshots(),
  start: (provider) => pageMac().agentDownloads.start(provider),
  cancel: (provider) => pageMac().agentDownloads.cancel(provider),
  subscribe: (listener) => pageMac().agentDownloads.subscribe(listener),
};
