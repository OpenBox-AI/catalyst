/** Optional status additions are decoded independently, preserving an older CLI's usable status. */
export interface ProviderCoverage {
  schema_version: 1;
  provider_version: string | null;
  capabilities: { key: string; supported: boolean }[];
  hooks: {
    state: "observed" | "pending" | "interrupted" | "stale" | "unknown";
    observed_at?: string;
    source: "local_trace";
  };
  goal: {
    state: "observed" | "unknown";
    mode?: "notify" | "block" | "off" | "inactive";
    source?: string;
    observed_at?: string;
    session_id?: string;
  };
  outcomes: { state: "structural" | "unreported" | "unknown"; source: "provider_capability_profile" };
  sandbox: { state: "unknown"; source: "not_recorded" };
}

/**
 * The local store keeps whole UTC days inside the window and never removes a
 * day early for size: past the soft limit the CLI only warns.
 */
export interface RetentionPolicy {
  retain_days: number;
  window_basis: "utc_calendar_days";
  estimated_cutoff: string;
  body_cap_bytes: number;
  soft_limit_bytes: number;
  /** The store's size on disk; 0 when it is missing or unknown. */
  store_bytes: number;
  /** over_budget is past the soft limit. */
  size_pressure: "within_budget" | "over_budget" | "unknown";
  availability: "present" | "missing" | "unknown";
  preservation_available: boolean;
}

type Obj = Record<string, unknown>;
const obj = (v: unknown): v is Obj => typeof v === "object" && v !== null && !Array.isArray(v);
const text = (v: unknown): v is string => typeof v === "string" && v.length > 0 && new TextEncoder().encode(v).length <= 4096;
const member = (v: unknown, values: string[]) => typeof v === "string" && values.includes(v);
const instant = (v: unknown) => typeof v === "string" && /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})$/.test(v) && Number.isFinite(Date.parse(v));
const optional = (o: Obj, key: string, guard: (v: unknown) => boolean) => o[key] === undefined || guard(o[key]);
const positive = (v: unknown) => typeof v === "number" && Number.isSafeInteger(v) && v > 0;
const nonNegative = (v: unknown) => typeof v === "number" && Number.isSafeInteger(v) && v >= 0;

export function coverageOf(value: unknown): ProviderCoverage | undefined {
  if (!obj(value) || value.schema_version !== 1 || !(value.provider_version === null || text(value.provider_version))) {
    return undefined;
  }

  const capabilities = value.capabilities;
  if (!Array.isArray(capabilities) || capabilities.length > 64 ||
    !capabilities.every((capability) => obj(capability) && text(capability.key) && typeof capability.supported === "boolean")) {
    return undefined;
  }

  const hooks = value.hooks;
  if (!obj(hooks) || !member(hooks.state, ["observed", "pending", "interrupted", "stale", "unknown"]) ||
    hooks.source !== "local_trace" || !optional(hooks, "observed_at", instant) ||
    (member(hooks.state, ["observed", "stale", "interrupted"]) && !instant(hooks.observed_at))) {
    return undefined;
  }

  const goal = value.goal;
  if (!obj(goal) || !member(goal.state, ["observed", "unknown"]) ||
    !optional(goal, "observed_at", instant) || !optional(goal, "mode", v => member(v, ["notify", "block", "off", "inactive"])) ||
    !optional(goal, "source", text) || !optional(goal, "session_id", text) ||
    (goal.state === "observed" && (!instant(goal.observed_at) || !text(goal.mode) || !text(goal.source) || !text(goal.session_id)))) {
    return undefined;
  }

  const outcomes = value.outcomes;
  const sandbox = value.sandbox;
  if (!obj(outcomes) || !member(outcomes.state, ["structural", "unreported", "unknown"]) || outcomes.source !== "provider_capability_profile" ||
    !obj(sandbox) || sandbox.state !== "unknown" || sandbox.source !== "not_recorded") {
    return undefined;
  }

  return value as unknown as ProviderCoverage;
}

export function captureStateOf(value: unknown): "enabled" | "disabled" | "unknown" {
  return obj(value) && (value.state === "enabled" || value.state === "disabled") ? value.state : "unknown";
}

export function retentionOf(value: unknown): RetentionPolicy | undefined {
  if (!obj(value) || !positive(value.retain_days) || !positive(value.body_cap_bytes) || !positive(value.soft_limit_bytes) ||
    !nonNegative(value.store_bytes) || value.window_basis !== "utc_calendar_days" || !instant(value.estimated_cutoff) ||
    !member(value.size_pressure, ["within_budget", "over_budget", "unknown"]) || !member(value.availability, ["present", "missing", "unknown"]) ||
    typeof value.preservation_available !== "boolean") {
    return undefined;
  }
  return value as unknown as RetentionPolicy;
}
