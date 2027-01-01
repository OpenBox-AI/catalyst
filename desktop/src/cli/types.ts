// TypeScript mirrors of the `openbox <verb> --json` shapes the app reads.
// The CLI owns these shapes (cmd/openbox); each guard checks the fields the
// app relies on, so a document from another verb or a drifted CLI is refused
// instead of rendered half-empty. Optional fields mirror Go's `omitempty`.

export interface Versioned {
  schema_version: number;
}

export * from "./timeline-types";
import { timelineKinds, timelineSources } from "./timeline-types";

/**
 * What `openbox timeline` narrows the conversation by, keyed by flag name (`--kind`, `--verdict`, …),
 * with exactly the values `timeline.Filters.Normalize` (internal/timeline/query.go) accepts; any other
 * value is refused. Result has no `started` or `result_received`: the CLI files those under
 * `not_observed` and `unreported`.
 */
export const timelineFilterChoices = {
  kind: timelineKinds,
  verdict: ["allow", "warn", "block", "hold", "halt", "unknown"],
  result: ["succeeded", "failed", "cancelled", "unreported", "not_observed", "prevented"],
  "evidence-state": ["complete", "partial", "unknown"],
  source: timelineSources,
} as const;
/** The records behind one number of the decision summary, as `--outcome` takes them. */
export const timelineOutcomes = ["asked", "corrected", "stopped"] as const;
export type TimelineFilterName = keyof typeof timelineFilterChoices;
/** The flag names in the order the app sends them. */
export const timelineFilterNames = Object.keys(timelineFilterChoices) as TimelineFilterName[];
/** A value the CLI accepts for one filter. */
export type TimelineFilterValue<K extends TimelineFilterName> = (typeof timelineFilterChoices)[K][number];
/** The conversation's filters: at most one value per flag; an absent flag is no filter. */
export type TimelineFilters = { [K in TimelineFilterName]?: TimelineFilterValue<K> };

// ---- envelope events (init, auth, uninstall, config set, admin-finalize, ...)

export interface StepEvent extends Versioned {
  event: "step";
  name: string;
  status: string;
  detail?: string;
  /** An uninstall step's item (its path), shared by the plan's step and the removal's. */
  item?: string;
  /** What the item is: hooks, plugin, credentials, directory, app_data, home, ... */
  kind?: string;
  /** planned (the plan, `uninstall --dry-run` included), then removed, retained or failed. */
  outcome?: "planned" | "removed" | "retained" | "failed";
  [extra: string]: unknown;
}

/** `openbox auth --review --json`: what the organization asks of this developer, read with their login before
 *  any agent is linked. `available` is false (reason `not_supported_by_server`) until the server offers it; the
 *  lists are then empty, not unknown entries. */
export interface OrganizationReviewEvent extends Versioned {
  event: "organization_review";
  organization: string;
  available: boolean;
  reason?: string;
  required_rules: { id: string; title: string; action: "block" | "warn" | "observe" | string }[];
  reviewer: { name: string; email?: string } | null;
  locks: { key: string; value: unknown }[];
}

export function isOrganizationReview(v: unknown): v is OrganizationReviewEvent {
  if (!isObj(v) || v.event !== "organization_review" || typeof v.organization !== "string" || typeof v.available !== "boolean") return false;
  const rules = Array.isArray(v.required_rules) && v.required_rules.every((r) => isObj(r) && typeof r.id === "string" && typeof r.title === "string" && typeof r.action === "string");
  const locks = Array.isArray(v.locks) && v.locks.every((l) => isObj(l) && typeof l.key === "string");
  const reviewer = v.reviewer === null || (isObj(v.reviewer) && typeof v.reviewer.name === "string");
  return rules && locks && reviewer;
}

export interface ResultEvent extends Versioned {
  event: "result";
  ok: boolean;
  [field: string]: unknown;
}

export interface ErrorEvent extends Versioned {
  event: "error";
  code: string;
  message: string;
  [field: string]: unknown;
}

export interface OtherEvent extends Versioned {
  event: string;
  [field: string]: unknown;
}

/** A line with no `event` field: the whole output of a single-document verb. */
export interface DocumentEvent {
  event: "document";
  body: Versioned & Record<string, unknown>;
}

export type CliEvent = StepEvent | ResultEvent | ErrorEvent | DocumentEvent | OtherEvent;

/** Any streamed event other than a document, with its fields open for reading. */
export type EventLine = OtherEvent;

// ---- documents

/** One bounded page of a paged list; each command owns its page size. */
export interface PageInfo {
  number: number;
  size: number;
  total: number;
  pages: number;
  /** The snapshot time page 1 returned; pages 2+ send it back as --as-of. */
  as_of: string;
}

export interface VersionDoc extends Versioned {
  version: string;
  commit?: string;
  build_channel: string;
  os: string;
  arch: string;
  helper_team_id: boolean;
}

/**
 * A coding tool's own CLI sign-in, the CLI OpenBox lists models and runs checks through. Absent when the
 * CLI is not installed or its sign-in cannot be read; only a signed-out CLI is offered Sign in….
 */
export type SignInState = "signed_in" | "signed_out";

/** A `sign_in` this app knows; any other value a newer CLI sends reads as no state. */
export const signInOf = (v: unknown): SignInState | undefined => (v === "signed_in" || v === "signed_out" ? v : undefined);

// Any string passes: a state this app does not know must never make the whole document unreadable.
const signInState = (o: Obj) => o.sign_in === undefined || typeof o.sign_in === "string";

export interface RuntimeStatus {
  installed: boolean;
  version: string;
  size: number;
  state: "missing" | "ready" | "damaged" | "update_required";
}

export function runtimeStatusOf(value: Record<string, unknown>): RuntimeStatus | null {
  const { installed, version, size, state } = value;
  if (typeof installed !== "boolean" || typeof version !== "string" || !version
    || typeof size !== "number" || !Number.isSafeInteger(size) || size <= 0
    || !(state === "missing" || state === "ready" || state === "damaged" || state === "update_required")
    || installed !== (state === "ready")) return null;
  return { installed, version, size, state };
}

/**
 * Whether a desktop build runs this agent under its pin: OpenBox's verified download ("bundled"), or the
 * developer's own install that passed the same signing-team check and is at least the pinned version
 * ("external-verified").
 */
export const pinnedRuntime = (source: unknown): boolean => source === "bundled" || source === "external-verified";

/** An agent's own install, found outside OpenBox's verified copies (desktop setup prerequisites only). */
export interface DetectedInstall {
  path: string;
  /** Present only when verified. */
  version?: string;
  /** OpenBox Desktop runs this install in place of its own download. */
  verified?: boolean;
  /** Why it does not. */
  reason?: string;
}

/**
 * A well-formed `detected`, or undefined; a malformed one reads as nothing found. Only a verified install
 * has a version: OpenBox never runs an unverified one to read it.
 */
export function detectedOf(tool: StatusTool): DetectedInstall | undefined {
  const d = tool.detected as Record<string, unknown> | undefined;
  if (!d || typeof d !== "object" || typeof d.path !== "string" || !d.path) return undefined;
  return {
    path: d.path,
    ...(d.verified === true && typeof d.version === "string" && d.version ? { version: d.version } : {}),
    ...(d.verified === true ? { verified: true } : {}),
    ...(typeof d.reason === "string" && d.reason ? { reason: d.reason } : {}),
  };
}

export interface StatusTool {
  coverage?: unknown;
  capture?: unknown;
  provider: string;
  installed: boolean;
  selected: boolean;
  governed: boolean;
  /** A SignInState; read it through signInOf. */
  sign_in?: string;
  mode?: string;
  runtime_source?: string;
  runtime_version?: string;
  runtime_path?: string;
  /** Read it through detectedOf. */
  detected?: unknown;
  auth_mode?: string;
  needs_registration?: boolean;
  /** Where the tool's OpenBox hooks are, as a HooksState; read it through hooksStateOf. */
  hooks_state?: string;
  /** The sentence behind hooks_state, as doctor prints it (paths included). */
  hooks_detail?: string;
}

export type HealthDestination = "overview" | "attention" | "sessions" | "activity" | "rules" | "protection" | "settings";

export type StatusHealthAction =
  | { type: "navigate"; destination: HealthDestination }
  | { type: "cli"; argv: string[]; needs_admin?: boolean; plan_path?: string; needs_user?: string };

export interface StatusHealthReason {
  code: string;
  severity: "attention" | "danger";
  subject: string;
  summary: string;
  action: StatusHealthAction;
}

/**
 * Where an agent's OpenBox hooks are. `managed`: in the agent's administrator-owned settings, which
 * the agent cannot change. `needs_migration`: still in the developer's own settings from an older
 * install; they run, and moving them takes one administrator prompt. `user_level`: in the developer's
 * own settings because the agent has no administrator-owned location here (Muse Code on macOS).
 * `missing`: nowhere.
 */
export type HooksState = "managed" | "needs_migration" | "user_level" | "missing";

/**
 * An agent's hook state, for every agent: `missing` when it is not protected. Undefined for a
 * protected agent whose CLI sends no state, or one this app does not know (an older or newer CLI):
 * nothing more is said about it then.
 */
export function hooksStateOf(tool: Pick<StatusTool, "governed" | "hooks_state">): HooksState | undefined {
  if (!tool.governed) return "missing";
  switch (tool.hooks_state) {
    case "managed":
    case "needs_migration":
    case "user_level":
      return tool.hooks_state;
    default:
      return undefined;
  }
}

export interface StatusLane {
  lane: string;
  addr: string;
  up: boolean;
}

export interface StatusFinding {
  id: string;
  verdict: string;
  source: string;
  at: string;
  summary?: string;
  model_only?: boolean;
}

/** An open question from the selected model; present once the CLI supports asking. */
export interface StatusQuestion {
  desktop_approval?: boolean;
  id: string;
  session_id: string;
  tool: string;
  kind?: "drift";
  target: string;
  rule_text: string;
  reason: string;
  at: string;
}

/** The relay lane as `openbox status` reports it. */
export interface RelayStatus {
  /** The developer's answer: `openbox relay enable` or `disable`. */
  consent: "granted" | "declined" | "not_asked";
  /** This OS has a system proxy the relay can be reached by. */
  available: boolean;
  /** Absent when the platform or CLI cannot determine VPN state. */
  vpn_active?: boolean;
  pending?: boolean;
  problem?: string;
  last_capture?: string;
  last_source?: string;
  /** The live proxy, certificate and relay script were verified. */
  active: boolean;
  providers: string[];
  /** Tools whose calls the relay has actually recorded since the system proxy was set. */
  seen?: string[];
}

/** The developer's answer to sharing usage data with OpenBox: `openbox analytics enable` or `disable`. */
export type AnalyticsConsent = "granted" | "declined" | "not_asked";

export interface StatusDoc extends Versioned {
  protection_lifecycle?: string;
  retention?: unknown;
  cli_version: string;
  cli_path: string;
  hook_cli_path: string;
  /** The hooks run this app's own current CLI (the stable copy, or the plugin bundle's identical copy). */
  hook_cli_current?: boolean;
  mode: string;
  tools: StatusTool[];
  lanes: StatusLane[];
  admin_pending: boolean;
  /** The optional relay lane; absent from an older CLI. */
  relay?: RelayStatus;
  /** Sharing usage data with OpenBox; absent from an older CLI. */
  analytics?: { consent: AnalyticsConsent; disclosure_version?: number };
  health: string;
  counts: { blocked_today: number; findings_today: number };
  recent_findings: StatusFinding[];
  questions?: StatusQuestion[];
  health_reasons: StatusHealthReason[];
  /** One sentence per degraded protection behind a health other than ok. */
  problems?: string[];
}

export interface FindingFix {
  argv?: string[];
  needs_admin: boolean;
  plan_path?: string;
  needs_user?: string;
  /**
   * The coding tool whose own sign-in (`lms login --provider`) repairs the finding. Unchecked by the
   * guard, so a newer CLI's value never makes doctor unreadable; read it as a string at the use site.
   */
  sign_in?: unknown;
}

export interface DoctorFinding {
  id: string;
  severity: string;
  /** A lifecycle state such as pending, separate from severity. */
  state?: string;
  area: string;
  summary: string;
  detail?: string;
  fix?: FindingFix;
}

export interface DoctorDoc extends Versioned {
  findings: DoctorFinding[];
}

export interface ConfigKey {
  key: string;
  scope: string;
  type: string;
  values?: string[];
  /** Inclusive bounds and unit of an int key, when the CLI declares them. */
  min?: number;
  max?: number;
  unit?: string;
  applies: string;
  advanced: boolean;
  read_only?: boolean;
  changed_by?: string;
}

export interface ConfigSchemaDoc extends Versioned {
  keys: ConfigKey[];
}

export interface ConfigValue {
  provider?: string;
  key: string;
  value: unknown;
  source: string;
  read_only: boolean;
  reason?: string;
}

export interface ModelOption {
  model: string;
  efforts: string[];
  /** The provider whose model this is, where several providers' models are listed. */
  provider?: string;
}

/**
 * A provider OpenBox can check with or run the default model on. Every provider is listed: an
 * unavailable one says why (`reason`) and whether signing in would fix it (`sign_in`), and lists models
 * only while a saved choice names it.
 */
export interface CheckerOption {
  provider: string;
  available: boolean;
  reason?: string;
  /** A SignInState; read it through signInOf. */
  sign_in?: string;
  models: ModelOption[];
}

export interface ConfigGetDoc extends Versioned {
  inference_destination?: string;
  /** Models of the provider that checks this tool's sessions. */
  models?: ModelOption[] | null;
  /** Present with --provider or --checker-options. */
  checker_options?: CheckerOption[];
  /** True when another vendor checks this tool's sessions. */
  checker_cross_vendor?: boolean;
  provider: string;
  env_visibility: string;
  values: ConfigValue[];
}

export interface TodayEntry {
  ts: string;
  /** "rule" for an action one of your or your organization's rules stopped, "catalyst" for one
   *  Catalyst's own checks stopped; absent for a safety finding. */
  kind?: string;
  finding_id: string;
  session_ref: string;
  rule_id: string;
  /** Readable title from the CLI rule catalogue, when available. */
  title?: string;
  category: string;
  severity: string;
  mode: string;
  tool: string;
  path?: string;
  /** The action's command, secrets removed; kept only while "Save command text with findings" is on. */
  command?: string;
  outcome: string;
  /** An earlier report on this finding. */
  report?: "false_alarm" | "real_attack" | "useful_block";
  /** Your answer to a rule block: exception, wrong or feedback. */
  answer?: string;
}

export interface AlignmentReviewEntry {
  id: string;
  at: string;
  session_id: string;
  provider: string;
  cause: string;
  outcome: "blocked" | "notify" | "resolved" | "retry";
  question_id?: string;
  goal_revision?: number;
  policy?: string;
  form?: string;
  recovery_ms?: number;
}

export interface AlignmentSummary {
  since: string;
  blocked: number;
  notified: number;
  resolved: number;
  retried: number;
  entries?: AlignmentReviewEntry[];
  history_gap?: boolean;
}

export interface TodayDoc extends Versioned {
  date: string;
  since: string;
  blocked: TodayEntry[];
  allowed: TodayEntry[];
  watched: { category: string; count: number }[];
  acknowledged: { at: string; rule: string; type: string; reason: string }[];
  scanner: string;
  model_service: string;
  /** Only in standalone mode, where rules come from local files. */
  rules?: { state: string; rules: number; file?: string; reason?: string };
  alignment?: AlignmentSummary;
  blocked_page: PageInfo;
  allowed_page: PageInfo;
}

export interface ReviewRule {
  rule: string;
  title?: string;
  kind: string;
  category: string;
  blocked: number;
  allowed_once: number;
  allowed_always: number;
  wrong: number;
  false_alarm: number;
  real_attack: number;
  useful_block?: number;
  suppressions: number;
  noisy: boolean;
  fix: string;
  /** The latest finding, block or answer counted into this row. */
  last_at: string;
}

/** What one row behind the weekly quality card is: an interruption (stopped, asked, noted), an answer
 *  (marked_wrong), a restore, or a check the developer's answers moved (promoted, demoted). */
export const qualityKinds = ["stopped", "asked", "noted", "marked_wrong", "restored", "promoted", "demoted"] as const;
export type QualityKind = typeof qualityKinds[number];
/** One row behind a count, newest first. `kind` stays a string so a newer CLI's kind is shown, not refused. */
export interface QualityItem {
  kind: QualityKind | (string & {});
  at: string;
  /** Opens that session's timeline, when the record carried one. */
  session_ref?: string;
  check?: string;
  rule?: string;
  occurrence_id?: string;
  /** What happened to a restore or a mode change, in a sentence. */
  text?: string;
}
/** The window's quality card (`review --since`): what the checks stopped, asked and noted, and what the
 *  developer answered. Absent from the document when nothing was checked or stopped in the window. */
export interface ReviewQuality {
  since: string;
  calls_checked: number;
  stopped: number;
  asked: number;
  noted: number;
  marked_wrong: number;
  restored: number;
  promoted: number;
  demoted: number;
  items: QualityItem[];
  /** The Catalyst calls by check group, and the undecided and repeated-hold hints, over the days the trace
   *  still covers. Absent when no Catalyst call was recorded in the window. */
  activity?: CheckActivity;
}

/** The days the activity figures actually cover: from `from`, `days` of them. `short` is set when the
 *  window asked for (`requested_days`) is longer than the trace keeps (`retained_days`); the days before
 *  `from` are not counted. */
export interface CheckActivityWindow {
  from: string;
  days: number;
  requested_days: number;
  retained_days: number;
  short: boolean;
}
/** One check group's calls: checked, then held or denied, noted (a finding reached the agent), or nothing
 *  said. `group` stays a string so a newer CLI's group is shown, not refused. */
export interface CheckActivityGroup {
  group: "all" | "rules" | "goal" | "security" | "org_policy" | (string & {});
  checked: number;
  nothing_said: number;
  noted: number;
  held: number;
}
/** A rule or check with a hint: evaluations that could not decide, split by what the call did instead, and
 *  holds of an action it had already held in the same session. Hints change no check. */
export interface CheckActivityRule {
  check: string;
  rule: string;
  evaluated: number;
  undecided: number;
  undecided_passed: number;
  undecided_asked: number;
  undecided_blocked: number;
  often_undecided: boolean;
  repeated: number;
}
export interface UndecidedAnswers {
  group: string;
  tool_kind: string;
  insufficient: number;
  compliant_mid: number;
  compliant_low: number;
  violating_mid: number;
  violating_low: number;
}
export interface CheckActivity {
  undecided_answers?: UndecidedAnswers[];
  gaps?: Record<string, number>;
  window: CheckActivityWindow;
  flag: { min_evaluated: number; undecided_percent: number };
  groups: CheckActivityGroup[];
  rules: CheckActivityRule[];
}

export interface ReviewDoc extends Versioned {
  window: string;
  since: string;
  rules: ReviewRule[];
  settings_file: string;
  alignment?: AlignmentSummary;
  quality?: ReviewQuality;
  page: PageInfo;
}

export interface SafetyCheck {
  check: string;
  mode: string;
  /** Where the mode came from: a preset, a file, the environment, a lock, or "measured" (the developer's
   *  own answers moved it). */
  source: string;
  evaluated: boolean;
  /** The catalogue's name and one-line description, shown on the check's Settings row. */
  title?: string;
  description?: string;
  /** A managed or server lock sets the mode; nothing on this device changes it. */
  locked?: boolean;
  /** How the developer's answers moved this check, in a sentence; only a check whose source is "measured". */
  measured?: string;
  /** What each preset would give this check; only for a check the preset sets. */
  presets?: Record<string, { mode: string }>;
}

export interface SafetyShowDoc extends Versioned {
  enabled: boolean;
  enabled_source: string;
  preset: string;
  preset_source: string;
  file: string;
  file_state: string;
  checks: SafetyCheck[];
  rules_not_evaluated: { rule: string; not_evaluated: string }[];
  proxy_secret_enforce: boolean;
  proxy_secret_enforce_effect: string;
  ignored: unknown[];
}

/** Why a file is in the plan. `left_by_command`: the command removed or rewrote it, so putting it back is
 *  not at odds with anything newer. `changed_after_command`: the command's own result was recorded and the file
 *  no longer matches it, so it was edited after the command ran. `unverified`: the command's result could not be
 *  recorded, so the file may be newer work or the command's own output. */
export type RestoreReason = "left_by_command" | "changed_after_command" | "unverified";

/** One file `openbox restore` would change: put back (`restore`), removed because it was not in the work tree
 *  when OpenBox saved it (`delete`), or different from what the command left (`conflict`, left alone unless
 *  overwriting is chosen; `current` is the git object id of what it holds now). */
export interface RestoreChange {
  path: string;
  action: "restore" | "delete" | "conflict";
  current?: string;
  reason?: RestoreReason;
}

/** What a restore did. `refused` are the conflicts left alone, `safety_snapshot` the saved state of the files
 *  that were overwritten (the restore can be undone with it). */
export interface RestoreResult {
  restored: string[];
  deleted: string[];
  refused: string[];
  failed: string[];
  safety_snapshot?: string;
  head_was?: string;
  /** The changed files were not the ones the developer was shown, so nothing at all was written. */
  stale_preview?: boolean;
}

/** `openbox restore <id> [--dry-run] [--overwrite-changed] --json`: the snapshot, the plan against the work
 *  tree as it is now, and (when it was not a dry run and there was something to do) the result. */
export interface RestoreDoc extends Versioned {
  snapshot: { id: string; repo: string; branch?: string; created: string; files: number; trigger?: string[] };
  dry_run: boolean;
  plan: RestoreChange[];
  /** Identifies the changed files and what each holds (64 lowercase hex); absent when there are none.
   *  Overwriting them passes it back as `--conflicts-digest`, so only the files shown are replaced. */
  conflicts_digest?: string;
  /** Files whose removal git still has staged (`git rm`): restoring puts them back in the work tree and leaves
   *  the removal staged. */
  staged_removals?: string[];
  result?: RestoreResult;
}

/** `openbox restore <id> --diff <path> --json`: what restoring would change in one planned file, from the file as
 *  it is now to the snapshot's version. It only reads. `diff` is a unified diff ("-" what the current file loses,
 *  "+" what comes back), absent when `binary` or `too_large` says why there is none, or when nothing differs. */
export interface RestoreDiffDoc extends Versioned {
  snapshot: RestoreDoc["snapshot"];
  path: string;
  action: RestoreChange["action"];
  reason?: RestoreReason;
  current_absent?: boolean;
  snapshot_absent?: boolean;
  binary?: boolean;
  too_large?: boolean;
  added: number;
  removed: number;
  diff?: string;
}

/** The session goal: the latest statement of intent, from a prompt (`extracted`) or set by you (`cli`). */
export interface GoalView {
  source?: string;
  text: string;
  /** active, complete, or released (no goal until a later prompt states a task). */
  status: string;
  revision: number;
  /** When the goal last changed. */
  updated_at?: string;
  op?: string;
  non_goals?: string[];
  requirements?: string[];
  area_paths?: string[];
}

export interface ConstraintView {
  authority: string;
  id: string;
  uid: string;
  text: string;
  source: string;
  revision: number;
  released: boolean;
  check?: string;
  check_detail?: Record<string, unknown>;
  /** The rule's open denial, present only while it is still answerable. */
  denial?: { at: string; paths: string[]; result: string };
}

export interface AlignmentPolicy {
  mode: "off" | "inactive" | "notify" | "block";
  source: string;
  observed_at: string;
  commit?: string;
}

export interface DriftQuestion {
  id: string;
  question: string;
  at: string;
  goal_revision: number;
  paths?: string[];
}

export interface DriftResolution {
  id: string;
  outcome: string;
  form: string;
  at: string;
}

export interface IntentCapture {
  status: "pending" | "applied" | "unavailable" | "missing_plan";
  source: "developer_prompt" | "developer_plan";
  prompt_revision: number;
}

/** Read-only observation. No request material or confirmation capability. */
export interface TransferReview {
  status: string;
  expires_at: string;
}

export interface SessionDoc extends Versioned {
  transfer_review?: TransferReview;
  tracked_rules?: {ref: string; rule_uid: string; mode: string; outcome: string; acknowledged?: boolean; delivered?: boolean}[];
  pending_handoff?: string;
  readiness_complete?: boolean;
  readiness_checked_at?: string;
  retired_violations?: { source: string; ref: string; checked_at?: string }[];
  rule_reviews?: RuleReview[];
  advisory_only?: boolean;
  archived?: boolean;
  backup_id?: string;
  protection?: unknown;
  desktop_approval?: boolean;
  drift_approval?: boolean;
  session_id: string;
  session_ref: string;
  tool: string;
  project_root: string;
  prompt_revision: number;
  goal: GoalView;
  goal_history?: GoalView[];
  /** The agent's own task list for this session (from its TodoWrite / update_plan calls): at most 12 items of at most 200 characters, already redacted. Absent or empty when the agent has none. */
  agent_plan?: string[];
  intent_capture?: IntentCapture;
  constraints: ConstraintView[];
  /** Unresolved desktop-answerable asks owned by this session, newest first. */
  questions?: AttentionItem[];
  pending_extraction?: { prompts: number; to_revision: number; last_error?: string };
  carried_from?: string;
  /** The checker pinned for the session's current prompt. */
  inference?: { provider: string; model: string; effort: string };
  recovery?: Record<string, unknown>;
  history_gap?: string;
  alignment_policy?: AlignmentPolicy;
  drift?: {
    status: string;
    segment: number;
    files_in_segment: number;
    confirmations: number;
    pending_question?: string;
    questions?: DriftQuestion[];
    resolutions?: DriftResolution[];
    deferred?: string[];
  };
  judged?: Record<string, unknown>;
  interruptions?: Record<string, unknown>;
  extraction_uncertainties?: string[];
  /** Blocks from your rule files or your organization's rules (O-n) this session showed. */
  org_blocks?: OrgBlock[];
}

export interface OrgBlock {
  id: string;
  label: string;
  result: string;
  path?: string;
  /** The answers it takes: exception, wrong. Empty: feedback only. */
  replies: string[];
  at: string;
  /** Your answer, once given. */
  answer?: string;
}

export const WORKSPACE_VIEWS = ["chats", "unconfirmed", "background", "all"] as const;
export type WorkspaceView = typeof WORKSPACE_VIEWS[number];
const ORIGIN_REASONS = [
  "provider_user", "verified_launch", "verified_adoption", "linked_child", "unlinked_child",
  "provider_background", "missing_evidence", "conflict",
] as const;

export interface SessionListEntry {
  /** Main Git checkout for display grouping only. Session actions use project_root. */
  project_group_root?: string;
  origin?: "subagent" | "background" | "user" | "unknown";
  origin_reason?: typeof ORIGIN_REASONS[number];
  parent_session_ref?: string;
  archived?: boolean;
  backup_id?: string;
  session_id: string;
  session_ref: string;
  tool: string;
  project_root: string;
  updated_at: string;
  goal: GoalView;
  active_constraints: number;
  pending_extraction: boolean;
  pending_question: boolean;
  /** Actions blocked in this session in the last 24 hours. */
  recent_blocks?: number;
  /** The agent left its goal in the current task segment. */
  drifted?: boolean;
}

export interface SessionListDoc extends Versioned {
  workspace_view?: WorkspaceView;
  origin_version?: 1;
  ancestors?: SessionListEntry[];
  sessions: SessionListEntry[];
  page: PageInfo;
}

export interface RuleReview {
  applicability?: "applies" | "not_applicable" | "uncertain";
  verification?: "pending" | "verified" | "violated" | "unverified";
  source?: string;
  constraint_id?: string;
  applies_because?: string;
  title: string;
  reason: string;
  next_step: string;
  count: number;
  refs: string[];
  outstanding: boolean;
}

/** What the desktop can do with a decision: answer a rule ask, allow a drift review's exact action once (behind
 *  the signed macOS confirmation, at its goal revision), or open the session that owns it. */
export type AttentionAction =
  | { type: "review_handoff"; session_ref: string; question_id: string; reason_required?: never }
  | { type: "answer"; session_ref: string; question_id: string; reason_required?: true }
  | { type: "allow_drift_once"; session_ref: string; question_id: string; goal_revision: number; reason_required?: true }
  | { type: "open_session"; session_ref: string };

/** The two lists Decisions shows. */
export type AttentionState = "waiting" | "resolved";

export interface AttentionItem {
  rule_reviews?: RuleReview[];
  id: string;
  question_id: string;
  session_ref: string;
  provider: string;
  kind: string;
  target?: string;
  /** `target` is the whole action a cloud thread asks for, not a path. */
  cloud_action?: boolean;
  /** Every path a drift pause names; target is the first. */
  paths?: string[];
  summary: string;
  reason?: string;
  asked_at: string;
  /** A resolved decision's outcome, including an autonomous allow or deny. */
  outcome?: string;
  resolved_at?: string;
  decision_source?: "catalyst";
  final_decision?: "allow";
  actor?: "agent" | "harness" | "human" | "model";
  decision_reason?: string;
  decision_reason_state?: "withheld";
  check_id?: string;
  rule_scope?: string;
  configured_action?: string;
  checker_provider?: string;
  checker_model?: string;
  checker_effort?: string;
  fallback_reason?: string;
  execution?: string;
  activity_id?: string;
  action: AttentionAction;
}

export interface AttentionGroup {
  transfer_review?: TransferReview;
  session_ref: string;
  session_id: string;
  provider: string;
  project: string;
  project_root: string;
  goal: string;
  kind: string;
  last_activity: string;
  item_count: number;
  remaining_items: number;
  items: AttentionItem[];
  route: AttentionAction;
}

export interface AttentionDoc extends Versioned {
  history_snapshot?: string;
  as_of: string;
  provider_counts: Record<string, number>;
  total_groups: number;
  total_items: number;
  groups: AttentionGroup[];
  page: PageInfo;
}

export interface ActivityCounts {
  blocked: number;
  warned: number;
  resolved: number;
  retried: number;
}

export interface ActivityGroup {
  session_ref?: string;
  session_id: string;
  provider: string;
  project?: string;
  project_root?: string;
  cause: string;
  goal_revision: number;
  goal_context: string;
  /** Recorded goal text only when it matches this historical revision. */
  goal_text?: string;
  count: number;
  outcome_counts: ActivityCounts;
  last_at: string;
  samples: { id: string; at: string; outcome: "blocked" | "notify" | "resolved" | "retry"; question_id?: string }[];
  route?: { type: "open_session"; session_ref: string };
}

export interface ActivityDoc extends Versioned {
  since: string;
  summary: ActivityCounts & { history_gaps: number };
  groups: ActivityGroup[];
  page: PageInfo;
}

export interface Rule {
  rule_uid: string;
  rule_revision_uid: string;
  status_revision_uid: string;
  scope_type: string;
  scope_ref: string;
  label: string;
  status: string;
  instruction: string;
  trigger: unknown;
  check: unknown;
  check_kind: string;
  on_violation: string;
  on_timeout: string;
  reason_policy: string;
  owner: string;
  reference: string;
}

export interface Suppression {
  rule_uid: string;
  rule_revision_uid: string;
  path: string;
  check_kind: string;
  fingerprint: string;
}

export interface RulesDoc extends Versioned {
  provider: string;
  repo: string;
  agent_id: string;
  fetched_at: string;
  generation: number;
  rules: Rule[];
  suppressions: Suppression[];
}

export interface RuleModeSetting {
  mode?: "reminder" | "enforcement";
  moment?: "" | "every_prompt" | "first_change";
  scope?: "" | "all" | "changes";
  commands?: string[];
  chosen_by?: "suggested" | "developer";
  reconfirm?: boolean;
  text_hash?: string;
  states_prohibition?: boolean;
  /** Whether this version lets the developer confirm what a rule is about. */
  scope_review?: boolean;
  about?: string[];
  suggested_about?: string[];
}

/** What a rule's scope would do, from `rules scope --preview`. */
export interface RuleScopePreview {
  checked: string;
  skipped: string;
  unmatched?: string[];
}

export interface LocalRuleEntry extends Rule, RuleModeSetting {
  source_file: string;
  authority: string;
  /** How OpenBox checks the rule; `uncompiled` rules are not served yet and have no rule_uid. */
  method: "exact" | "judged" | "uncompiled";
  /** What the rule file itself says for `on_violation` ("" for nothing; the action in force is then the
   *  default for the method: exact blocks, anything else asks). Older CLIs leave it out. */
  on_violation_written?: string;
  /** Why the action in force differs from this file's own, e.g. a personal rule with the same id makes it stricter. */
  note?: string;
  explanation: string;
  corrected_by: string | null;
  /** Read-only: what compilation on this Mac said about where the rule applies. An AI-judged `workflow` rule is a
   *  reminder told to the agent, not checked against each action; the others are checked as usual. Older CLIs leave it out. */
  class?: RuleClass;
}

export const ruleClasses = ["action", "workflow", "unclear", "not classified yet"] as const;
export type RuleClass = typeof ruleClasses[number];

export interface LocalRulesDoc extends Versioned {
  mode: string;
  repo: string;
  agent_id: string;
  files: Record<string, unknown>[];
  error?: string;
  rules: LocalRuleEntry[];
  suppressions: Suppression[];
}

export interface TraceRecord extends Versioned {
  ts: string;
  proc?: string;
  stage: string;
  provider?: string;
  session_id?: string;
  event_type?: string;
  lane?: string;
  summary?: string;
  outcome?: string;
  dur_ms?: number;
  err?: string;
  detail?: Record<string, unknown>;
}

export function isTraceRecord(v: unknown): v is TraceRecord {
  return versioned(v) && str(v, "ts") && str(v, "stage");
}

export interface TraceListEntry extends Versioned {
  session_id: string;
  first: string;
  last: string;
  count: number;
}

export interface LmsStatusDoc extends Versioned {
  available: boolean;
  state: string;
  reason?: string;
}

// ---- guards

type Obj = Record<string, unknown>;

function isObj(v: unknown): v is Obj {
  return typeof v === "object" && v !== null && !Array.isArray(v);
}

const str = (o: Obj, k: string) => typeof o[k] === "string";
const num = (o: Obj, k: string) => typeof o[k] === "number";
const bool = (o: Obj, k: string) => typeof o[k] === "boolean";
const arr = (o: Obj, k: string) => Array.isArray(o[k]);
const sessionRef = (value: unknown): value is string => typeof value === "string" && /^sref1_[0-9a-f]{64}$/.test(value);
const nonNegativeInt = (value: unknown): value is number => typeof value === "number" && Number.isSafeInteger(value) && value >= 0;

function every(o: Obj, k: string, item: (v: Obj) => boolean): boolean {
  const list = o[k];
  return Array.isArray(list) && list.every((v) => isObj(v) && item(v));
}

function versioned(v: unknown): v is Obj {
  return isObj(v) && num(v, "schema_version");
}

export function isPageInfo(v: unknown): v is PageInfo {
  return isObj(v) && num(v, "number") && num(v, "size") && num(v, "total") && num(v, "pages") && str(v, "as_of");
}

/** The trailing document of a paged `trace <id>` call. */
export function isTracePage(v: unknown): v is { page: PageInfo } {
  return isObj(v) && isPageInfo(v.page);
}

export function isVersion(v: unknown): v is VersionDoc {
  return versioned(v) && str(v, "version") && str(v, "os") && str(v, "arch") && (v.commit === undefined || str(v, "commit"));
}

export function isStatus(v: unknown): v is StatusDoc {
  return (
    versioned(v) &&
    str(v, "cli_version") &&
    str(v, "hook_cli_path") &&
    str(v, "mode") &&
    str(v, "health") &&
    bool(v, "admin_pending") &&
    isObj(v.counts) &&
    every(v, "tools", (t) => str(t, "provider") && bool(t, "installed") && bool(t, "selected") && bool(t, "governed") && signInState(t)) &&
    every(v, "lanes", (l) => str(l, "lane") && bool(l, "up")) &&
    every(v, "recent_findings", (f) => str(f, "id") && str(f, "verdict")) &&
    every(v, "health_reasons", isHealthReason)
  );
}

function isHealthReason(reason: Obj): boolean {
  if (!str(reason, "code") || !str(reason, "subject") || !str(reason, "summary") ||
    (reason.severity !== "attention" && reason.severity !== "danger") || !isObj(reason.action)) return false;
  const action = reason.action;
  if (action.type === "navigate") {
    return typeof action.destination === "string" &&
      ["overview", "attention", "sessions", "activity", "rules", "protection", "settings"].includes(action.destination);
  }
  return action.type === "cli" && Array.isArray(action.argv) && action.argv.every((arg) => typeof arg === "string");
}

export function isDoctor(v: unknown): v is DoctorDoc {
  return (
    versioned(v) &&
    every(v, "findings", (f) => str(f, "id") && str(f, "severity") && str(f, "summary") && (f.fix === undefined || isObj(f.fix)))
  );
}

export function isConfigSchema(v: unknown): v is ConfigSchemaDoc {
  return versioned(v) && every(v, "keys", (k) =>
    str(k, "key") && str(k, "type") && str(k, "applies") && bool(k, "advanced") &&
    (k.min === undefined || num(k, "min")) && (k.max === undefined || num(k, "max")) && (k.unit === undefined || str(k, "unit")));
}

export function isConfigGet(v: unknown): v is ConfigGetDoc {
  return versioned(v) && every(v, "values", (c) => str(c, "key") && "value" in c && str(c, "source") && bool(c, "read_only")) &&
    (v.checker_options === undefined || every(v, "checker_options", (o) => str(o, "provider") && bool(o, "available") && signInState(o)));
}

export function isToday(v: unknown): v is TodayDoc {
  return versioned(v) && str(v, "date") && every(v, "blocked", (e) => e.title === undefined || str(e, "title")) && every(v, "allowed", (e) => e.title === undefined || str(e, "title")) && arr(v, "watched") && (v.rules === undefined || isObj(v.rules)) && isPageInfo(v.blocked_page) && isPageInfo(v.allowed_page);
}

const counts = (o: Obj, keys: string[]) => keys.every((k) => nonNegativeInt(o[k]));

function isCheckActivity(v: unknown): v is CheckActivity {
  return isObj(v) && isObj(v.window) && str(v.window, "from") && counts(v.window, ["days", "requested_days", "retained_days"]) && bool(v.window, "short") &&
    (v.undecided_answers === undefined || every(v, "undecided_answers", (s) =>
      str(s, "group") && str(s, "tool_kind") && counts(s, ["insufficient", "compliant_mid", "compliant_low", "violating_mid", "violating_low"]))) &&
    (v.gaps === undefined || (isObj(v.gaps) && Object.values(v.gaps).every(nonNegativeInt))) &&
    isObj(v.flag) && counts(v.flag, ["min_evaluated", "undecided_percent"]) &&
    every(v, "groups", (g) => str(g, "group") && counts(g, ["checked", "nothing_said", "noted", "held"])) &&
    every(v, "rules", (r) => str(r, "check") && str(r, "rule") && bool(r, "often_undecided") &&
      counts(r, ["evaluated", "undecided", "undecided_passed", "undecided_asked", "undecided_blocked", "repeated"]));
}

function isQuality(v: unknown): v is ReviewQuality {
  return isObj(v) && str(v, "since") && counts(v, ["calls_checked", "stopped", "asked", "noted", "marked_wrong", "restored", "promoted", "demoted"]) &&
    every(v, "items", (i) => str(i, "kind") && str(i, "at") && ["session_ref", "check", "rule", "occurrence_id", "text"].every((k) => i[k] === undefined || str(i, k))) &&
    (v.activity === undefined || isCheckActivity(v.activity));
}

export function isReview(v: unknown): v is ReviewDoc {
  return versioned(v) && str(v, "window") && every(v, "rules", (r) => str(r, "rule") && (r.title === undefined || str(r, "title")) && num(r, "blocked") && bool(r, "noisy") && str(r, "last_at")) && isPageInfo(v.page) &&
    (v.quality === undefined || isQuality(v.quality));
}

export function isSafetyShow(v: unknown): v is SafetyShowDoc {
  return versioned(v) && bool(v, "enabled") && str(v, "preset") && every(v, "checks", (c) => str(c, "check") && str(c, "mode"));
}

const strings = (o: Obj, k: string) => Array.isArray(o[k]) && (o[k] as unknown[]).every((s) => typeof s === "string");

export function isRestore(v: unknown): v is RestoreDoc {
  if (!versioned(v) || !isObj(v.snapshot) || !str(v.snapshot, "id") || !str(v.snapshot, "repo") || !bool(v, "dry_run")) return false;
  if (!every(v, "plan", (c) => str(c, "path") && (c.action === "restore" || c.action === "delete" || c.action === "conflict") &&
    (c.reason === undefined || c.reason === "left_by_command" || c.reason === "changed_after_command" || c.reason === "unverified"))) return false;
  if (v.staged_removals !== undefined && !strings(v, "staged_removals")) return false;
  if (v.conflicts_digest !== undefined && !(typeof v.conflicts_digest === "string" && /^[0-9a-f]{64}$/.test(v.conflicts_digest))) return false;
  if (v.result === undefined) return true;
  const r = v.result;
  return isObj(r) && strings(r, "restored") && strings(r, "deleted") && strings(r, "refused") && strings(r, "failed") &&
    (r.safety_snapshot === undefined || str(r, "safety_snapshot")) && (r.stale_preview === undefined || typeof r.stale_preview === "boolean");
}

export function isRestoreDiff(v: unknown): v is RestoreDiffDoc {
  const flag = (k: string) => isObj(v) && (v[k] === undefined || typeof v[k] === "boolean");
  return versioned(v) && isObj(v.snapshot) && str(v.snapshot, "id") && str(v, "path") &&
    (v.action === "restore" || v.action === "delete" || v.action === "conflict") &&
    typeof v.added === "number" && typeof v.removed === "number" && (v.diff === undefined || str(v, "diff")) &&
    ["current_absent", "snapshot_absent", "binary", "too_large"].every(flag);
}

export function isSessionList(v: unknown): v is SessionListDoc {
  if (!versioned(v)) return false;
  const projected = v.workspace_view !== undefined || v.origin_version !== undefined;
  if (projected && (v.origin_version !== 1 || !WORKSPACE_VIEWS.some(view => view === v.workspace_view))) return false;
  const entry = (s: Obj) => str(s, "session_id") && sessionRef(s.session_ref) && str(s, "tool") && isObj(s.goal) &&
    (!projected || (["user", "subagent", "background", "unknown"].some(origin => s.origin === origin) &&
      ORIGIN_REASONS.some(reason => s.origin_reason === reason) && bool(s, "pending_question"))) &&
    (s.parent_session_ref === undefined || sessionRef(s.parent_session_ref));
  return every(v, "sessions", entry) &&
    (v.ancestors === undefined || every(v, "ancestors", entry)) && isPageInfo(v.page);
}

function isAttentionAction(value: unknown): value is AttentionAction {
  if (!isObj(value) || !sessionRef(value.session_ref) || (value.reason_required !== undefined && value.reason_required !== true)) return false;
  if (value.type === "review_handoff") return typeof value.question_id === "string" && /^[a-f0-9]{64}$/.test(value.question_id);
  if (value.type === "allow_drift_once") {
    return typeof value.question_id === "string" && /^D-[0-9A-F]{16}$/.test(value.question_id) &&
      nonNegativeInt(value.goal_revision) && value.goal_revision > 0;
  }
  return value.type === "open_session" || (value.type === "answer" && str(value, "question_id"));
}

function validRuleReviews(doc: Obj): boolean {
  return doc.rule_reviews === undefined || every(doc, "rule_reviews", (review) =>
    str(review, "title") && str(review, "reason") && str(review, "next_step") &&
    ["source", "constraint_id", "applies_because"].every((key) => review[key] === undefined || str(review, key)) &&
    (review.applicability === undefined || ["applies", "not_applicable", "uncertain"].some((v) => v === review.applicability)) &&
    (review.verification === undefined || ["pending", "verified", "violated", "unverified"].some((v) => v === review.verification)) &&
    nonNegativeInt(review.count) && review.count > 0 && typeof review.outstanding === "boolean" &&
    Array.isArray(review.refs) && review.refs.length === review.count && review.refs.every((ref) => typeof ref === "string"));
}

function isAttentionItem(item: Obj): boolean {
  // A resolved decision is only opened. An old question retired in Personal mode has no answer time.
  const resolved = item.outcome !== undefined || item.resolved_at !== undefined;
  return str(item, "id") && str(item, "question_id") && sessionRef(item.session_ref) && str(item, "provider") &&
    str(item, "kind") && str(item, "summary") && str(item, "asked_at") && isAttentionAction(item.action) &&
    validRuleReviews(item) &&
    (item.decision_source === undefined || item.decision_source === "catalyst") &&
    (item.final_decision === undefined || item.final_decision === "allow") &&
    (item.actor === undefined || item.actor === "agent" || item.actor === "harness" || item.actor === "human" || item.actor === "model") &&
    (item.decision_reason === undefined || str(item, "decision_reason")) &&
    (item.decision_reason_state === undefined || item.decision_reason_state === "withheld") &&
    (item.check_id === undefined || str(item, "check_id")) &&
    ["rule_scope", "configured_action", "checker_provider", "checker_model", "checker_effort", "fallback_reason"].every(
      (key) => item[key] === undefined || str(item, key),
    ) &&
    (item.execution === undefined || str(item, "execution")) &&
    (item.activity_id === undefined || str(item, "activity_id")) &&
    (item.paths === undefined || (Array.isArray(item.paths) && item.paths.every((path) => typeof path === "string"))) &&
    (!resolved || (str(item, "outcome") && (str(item, "resolved_at") || (item.outcome === "advisory_only" && item.resolved_at === undefined)) && isObj(item.action) && item.action.type === "open_session"));
}

function optionalTransferReview(v: unknown): boolean {
  return v === undefined || (isObj(v) && str(v, "status") && str(v, "expires_at"));
}

export function isSession(v: unknown): v is SessionDoc {
  return versioned(v) && str(v, "session_id") && sessionRef(v.session_ref) && isObj(v.goal) &&
    optionalTransferReview(v.transfer_review) &&
    every(v, "constraints", (c) => str(c, "id") && str(c, "text")) &&
    (v.tracked_rules === undefined || every(v, "tracked_rules", (r) => str(r,"ref") && str(r,"rule_uid") && str(r,"mode") && str(r,"outcome"))) &&
    (v.readiness_complete === undefined || typeof v.readiness_complete === "boolean") &&
    (v.readiness_checked_at === undefined || str(v, "readiness_checked_at")) &&
    (v.retired_violations === undefined || every(v, "retired_violations", (item) =>
      str(item, "source") && str(item, "ref") && (item.checked_at === undefined || str(item, "checked_at")))) &&
    validRuleReviews(v) &&
    (v.pending_handoff === undefined || str(v, "pending_handoff")) &&
    (v.questions === undefined || every(v, "questions", isAttentionItem));
}

export function isAttention(v: unknown): v is AttentionDoc {
  return versioned(v) && str(v, "as_of") && nonNegativeInt(v.total_groups) && nonNegativeInt(v.total_items) &&
    (v.history_snapshot === undefined || (typeof v.history_snapshot === "string" && /^[A-Za-z0-9_-]{1,4096}$/.test(v.history_snapshot))) &&
    isObj(v.provider_counts) && Object.values(v.provider_counts).every(nonNegativeInt) &&
    every(v, "groups", (g) => sessionRef(g.session_ref) && str(g, "session_id") && str(g, "provider") &&
      optionalTransferReview(g.transfer_review) &&
      str(g, "project") && str(g, "project_root") && str(g, "goal") && str(g, "kind") && str(g, "last_activity") &&
      nonNegativeInt(g.item_count) && nonNegativeInt(g.remaining_items) && isAttentionAction(g.route) &&
      every(g, "items", isAttentionItem)) &&
    isPageInfo(v.page) && v.page.size === 5;
}

function isActivityCounts(value: unknown): value is ActivityCounts {
  return isObj(value) && ["blocked", "warned", "resolved", "retried"].every((key) => nonNegativeInt(value[key]));
}

export function isActivity(v: unknown): v is ActivityDoc {
  return versioned(v) && str(v, "since") && isActivityCounts(v.summary) && isObj(v.summary) && nonNegativeInt(v.summary.history_gaps) &&
    every(v, "groups", (g) => (g.session_ref === undefined || sessionRef(g.session_ref)) && str(g, "session_id") &&
      str(g, "provider") && str(g, "cause") && nonNegativeInt(g.goal_revision) && str(g, "goal_context") && (g.goal_text === undefined || str(g, "goal_text")) && nonNegativeInt(g.count) &&
      isActivityCounts(g.outcome_counts) && str(g, "last_at") && every(g, "samples", (sample) => str(sample, "id") && str(sample, "at") &&
        ["blocked", "notify", "resolved", "retry"].includes(String(sample.outcome))) &&
      (g.route === undefined || (isObj(g.route) && g.route.type === "open_session" && sessionRef(g.route.session_ref)))) &&
    isPageInfo(v.page) && v.page.size === 6;
}

export function isAlignmentPolicy(v: unknown): v is AlignmentPolicy {
  return (
    isObj(v) &&
    (v.mode === "off" || v.mode === "inactive" || v.mode === "notify" || v.mode === "block") &&
    str(v, "source") &&
    str(v, "observed_at") &&
    (v.commit === undefined || str(v, "commit"))
  );
}

export function isRules(v: unknown): v is RulesDoc {
  return versioned(v) && str(v, "provider") && arr(v, "rules") && arr(v, "suppressions");
}

export function isLocalRules(v: unknown): v is LocalRulesDoc {
  return versioned(v) && str(v, "mode") && arr(v, "files") && arr(v, "rules");
}

export function isTraceListEntry(v: unknown): v is TraceListEntry {
  return versioned(v) && str(v, "session_id") && num(v, "count");
}

export function isLmsStatus(v: unknown): v is LmsStatusDoc {
  return versioned(v) && bool(v, "available") && str(v, "state");
}

/** One live session in `session peers` (personal Multiplayer). */
export interface PeerSession {
  tool: string;
  provider: string;
  session_id: string;
  session_ref?: string;
  checkout: string;
  branch?: string;
  started_at: string;
  last_active_at: string;
  goal?: string;
  restrictions: string[];
  areas: string[];
  recent_edits: string[];
  /** The session's to-do list (its agent's plan); local only, never shared with teammates. */
  todo?: string[];
  /** Parts of the repository the session claimed in the room. */
  claims?: PeerClaim[];
  /** Exactly what team presence publishes for this session, when it is on. */
  shared?: { repo: string; branch?: string; areas: string[]; tool: string; goal_title?: string; audience_type: string };
}

/** A part of the repository a session claimed in the Multiplayer room. */
export interface PeerClaim {
  path: string;
  reason: string;
  at: string;
}

/** A question, reply or notice between two live sessions in the room. */
export interface RoomMessage {
  id: string;
  kind: "ask" | "reply" | "notice" | string;
  from_session_id: string;
  from_tool: string;
  /** Empty once the session it was sent to has ended. */
  to_session_id: string;
  in_reply_to?: string;
  text: string;
  /** Files the reply lets the asker change. */
  release: string[];
  at: string;
  /** A question that has been answered. */
  answered?: boolean;
}

/** A teammate's shared session in the same repository (team presence). */
export interface PeerTeammate {
  name: string;
  tool: string;
  branch?: string;
  goal_title?: string;
  areas: string[];
  last_seen_at: string;
}

/** One repository's live sessions: the Multiplayer room. */
export interface PeerRepo {
  repo: string;
  remote?: string;
  sessions: PeerSession[];
  teammates?: PeerTeammate[];
  /** The room's questions, replies and notices, oldest first (kept two hours). */
  messages?: RoomMessage[];
}

/** `openbox session peers --json`. */
export interface SessionPeersDoc {
  schema_version: number;
  enabled: boolean;
  /** Team presence: absent while it is off, "on", or "needs_plan" when the organization's plan does
   *  not include it (it is part of Catalyst's team plan). */
  team?: string;
  /** Where the organization changes its plan, while `team` is "needs_plan": the hosted billing page,
   *  and absent for a self-hosted organization, whose administrator changes it. */
  upgrade_url?: string;
  repos: PeerRepo[];
}

export function isSessionPeers(v: unknown): v is SessionPeersDoc {
  return versioned(v) && bool(v, "enabled") && every(v, "repos", (r) => str(r, "repo") &&
    every(r, "sessions", (s) => str(s, "session_id") && str(s, "provider") && str(s, "tool") && str(s, "checkout") &&
      str(s, "last_active_at") && strings(s, "restrictions") && strings(s, "areas") && strings(s, "recent_edits")));
}
