import { SCHEMA_MAJOR } from "./bridge";
import type { Versioned } from "./types";

const PROVIDERS = ["claude-code", "codex", "muse"] as const;
const SCOPES = ["user", "managed", "project", "inventory", "provider", "system"] as const;
const ARTIFACT_KINDS = ["hook-command", "mcp-launch-command", "instruction", "skill", "project-source", "mcp-tool-definition"] as const;
const CHECKER_ADVICE = ["review_recommended", "no_additional_concern", "unavailable", "no_eligible_evidence"] as const;
const SKILL_RISK_LEVELS = ["LOW", "MEDIUM", "HIGH", "CRITICAL"] as const;
const SEVERITIES = ["critical", "high", "medium", "low", "info"] as const;
const SKIP_REASONS = [
  "absent", "unsupported_surface", "permission", "malformed", "oversize", "invalid_text", "symlink",
  "special_file", "vanished_or_raced", "artifact_budget", "root_budget", "entry_budget", "byte_budget",
  "time_budget", "evaluator_unavailable", "stored_definition_unavailable", "read_failed", "skill_deep_scan_unavailable", "project_deep_scan_unavailable",
] as const;

export type ScanProviderName = typeof PROVIDERS[number];
type ArtifactKind = typeof ARTIFACT_KINDS[number];
type SkipReason = typeof SKIP_REASONS[number];
export type ScanSeverity = typeof SEVERITIES[number];

const PROVIDER_COUNTS = ["discovered", "scanned", "skipped", "unavailable"] as const;
const SUMMARY_COUNTS = [
  ...PROVIDER_COUNTS, "truncated", "findings", "findings_omitted", "skips_omitted", "strings_truncated",
] as const;
const LIMIT_KEYS = [
  "roots", "artifacts", "directory_entries", "text_bytes", "structured_bytes", "tool_definition_bytes",
  "total_bytes", "finding_details", "skip_details", "report_bytes", "elapsed_ns", "regexp2_ns",
] as const;

export interface ScanLocation {
  provider: ScanProviderName | "";
  scope: typeof SCOPES[number];
  label: string;
  root_ordinal?: number;
  path?: string;
  selector?: string;
  details_unavailable?: boolean;
}

export interface ScanProvider extends Record<typeof PROVIDER_COUNTS[number], number> {
  /** This agent's items read only in part; absent from an older CLI, which counts them only in total. */
  truncated?: number;
  name: ScanProviderName;
  installed: boolean;
  governed: boolean;
  evidence_unknown: boolean;
}

export interface ScanEvidence {
  excerpt?: string;
  mapping: "source" | "extracted" | "normalized" | "unavailable";
  line?: number;
  end_line?: number;
  redacted: boolean;
  truncated: boolean;
}

export interface ScanFinding {
  evidence?: ScanEvidence;
  kind: ArtifactKind;
  locations: ScanLocation[];
  rule_id: string;
  title: string;
  category: string;
  severity: ScanSeverity;
  truncated: boolean;
  unavailable: boolean;
}

export interface ScanSkip extends ScanLocation {
  reason: SkipReason;
  detail?: string;
}

export interface ScanDoc extends Versioned {
  /** Orders this device's scans by when they started; absent from an older CLI. */
  run?: number;
  outcome: "complete" | "partial";
  scanned_at: string;
  corpus: { version: string; rule_count: number; skill_version?: string; skill_rule_count?: number; structural_rules?: { security_audit_sha256: string; secrets_sha256: string } };
  scope: {
    limits: Record<typeof LIMIT_KEYS[number], number>;
    coverage: "complete" | "partial" | "none";
    known_roots: number;
    roots_omitted: number;
    bytes_read: number;
    regexp2_exhausted: boolean;
  };
  providers: ScanProvider[];
  summary: Record<typeof SUMMARY_COUNTS[number], number> & {
    severity_counts: Partial<Record<ScanSeverity, number>>;
    max_severity?: ScanSeverity;
    unknown_severities?: number;
    skill_risk_score?: number;
    skill_risk_level?: typeof SKILL_RISK_LEVELS[number];
  };
  findings: ScanFinding[];
  skips: ScanSkip[];
  /** What this check never reads, for each installed agent; it leaves the check complete. Absent from an older CLI, which counts these as skipped. */
  not_covered?: { provider: ScanProviderName; surface: string }[];
  /** The kinds of item something was missed for; absent from an older CLI. */
  incomplete_kinds?: ArtifactKind[];
  checker_advice?: { provider: ScanProviderName; status: typeof CHECKER_ADVICE[number]; reviewed?: number }[];
}

function object(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}

function oneOf<T extends string>(value: unknown, options: readonly T[]): value is T {
  return typeof value === "string" && (options as readonly string[]).includes(value);
}

export function isScanProviderName(value: unknown): value is ScanProviderName {
  return oneOf(value, PROVIDERS);
}

function count(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

function counts<K extends string>(value: unknown, keys: readonly K[]): value is Record<string, unknown> & Record<K, number> {
  return object(value) && keys.every((key) => count(value[key]));
}

const utf8 = new TextEncoder();

function boundedText(value: unknown, bytes: number, allowEmpty = false): value is string {
  return typeof value === "string" && (allowEmpty || value.trim() !== "") &&
    value.length <= bytes && !/[\p{Cc}\p{Cs}\p{Bidi_Control}]/u.test(value) && utf8.encode(value).length <= bytes;
}

function location(value: unknown, knownRoots: number): value is ScanLocation {
  if (!object(value) || !oneOf(value.scope, SCOPES) || !boundedText(value.label, 1024)) return false;
  if (value.path !== undefined && (!boundedText(value.path, 4096) || !/^(?:\/|[a-z]:[\\/])/i.test(value.path))) return false;
  if (value.selector !== undefined && !boundedText(value.selector, 1024)) return false;
  if (value.details_unavailable !== undefined && typeof value.details_unavailable !== "boolean") return false;
  const label = value.label.trim();
  return !/^(?:\/|~|[a-z][a-z\d+.-]*:)|\\|(?:^|\/)\.\.(?:\/|$)|\s\//i.test(label) &&
    (value.provider === "" || isScanProviderName(value.provider)) &&
    (value.root_ordinal === undefined || (count(value.root_ordinal) && value.root_ordinal <= knownRoots));
}

function provider(value: unknown): value is ScanProvider {
  return object(value) && isScanProviderName(value.name) &&
    typeof value.installed === "boolean" && typeof value.governed === "boolean" &&
    typeof value.evidence_unknown === "boolean" && counts(value, PROVIDER_COUNTS) && value.scanned <= value.discovered &&
    (value.truncated === undefined || (count(value.truncated) && value.truncated <= value.discovered));
}

function evidence(value: unknown): value is ScanEvidence {
  if (!object(value) || !oneOf(value.mapping, ["source", "extracted", "normalized", "unavailable"]) ||
    typeof value.redacted !== "boolean" || typeof value.truncated !== "boolean" ||
    (value.excerpt !== undefined && !boundedText(value.excerpt, 512))) return false;
  if (value.mapping === "source") return count(value.line) && value.line > 0 && count(value.end_line) && value.end_line >= value.line;
  return value.line === undefined && value.end_line === undefined;
}

function finding(value: unknown, knownRoots: number): value is ScanFinding {
  return object(value) && (value.evidence === undefined || evidence(value.evidence)) && oneOf(value.kind, ARTIFACT_KINDS) &&
    Array.isArray(value.locations) && value.locations.length > 0 &&
    value.locations.every((loc) => location(loc, knownRoots) && (value.kind === "project-source" ? loc.provider === "" && loc.scope === "project" && (loc.root_ordinal ?? 0) > 0 : loc.provider !== "")) &&
    boundedText(value.rule_id, 128) && boundedText(value.title, 512) &&
    boundedText(value.category, 128, true) && oneOf(value.severity, SEVERITIES) &&
    typeof value.truncated === "boolean" && typeof value.unavailable === "boolean";
}

function skip(value: unknown, knownRoots: number): value is ScanSkip {
  return object(value) && oneOf(value.reason, SKIP_REASONS) &&
    (value.detail === undefined || boundedText(value.detail, 512, true)) && location(value, knownRoots);
}

function timestamp(value: unknown): boolean {
  return typeof value === "string" &&
    /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(?:\.\d{1,9})?(?:Z|[+-]\d{2}:\d{2})$/.test(value) &&
    Number.isFinite(Date.parse(value));
}

export function isScan(value: unknown): value is ScanDoc {
  if (!object(value) || value.schema_version !== SCHEMA_MAJOR || !timestamp(value.scanned_at)) return false;
  if (value.run !== undefined && !count(value.run)) return false;
  const { corpus, scope, summary, providers, findings, skips, outcome } = value;
  if (!object(corpus) || !boundedText(corpus.version, 128) || !count(corpus.rule_count) || corpus.rule_count === 0) return false;
  if (corpus.structural_rules !== undefined) {
    const packs = corpus.structural_rules;
    const digest = (v: unknown) => typeof v === "string" && /^[a-f0-9]{64}$/.test(v);
    if (!object(packs) || !digest(packs.security_audit_sha256) || !digest(packs.secrets_sha256)) return false;
  }
  if (corpus.skill_version !== undefined || corpus.skill_rule_count !== undefined) {
    if (!boundedText(corpus.skill_version, 128) || !count(corpus.skill_rule_count) || corpus.skill_rule_count === 0) return false;
  }
  if (!object(scope)) return false;
  const limits = scope.limits;
  if (!counts(limits, LIMIT_KEYS) || !LIMIT_KEYS.every((key) => limits[key] > 0) ||
    !count(scope.known_roots) || scope.known_roots > limits.roots ||
    !count(scope.roots_omitted) || !count(scope.bytes_read) || scope.bytes_read > limits.total_bytes ||
    typeof scope.regexp2_exhausted !== "boolean") return false;
  if (!counts(summary, SUMMARY_COUNTS) || summary.scanned > summary.discovered ||
    summary.truncated > summary.discovered) return false;
  if (!object(summary.severity_counts) || Object.keys(summary.severity_counts).some((key) => !oneOf(key, SEVERITIES)) ||
    Object.values(summary.severity_counts).some((value) => !count(value)) ||
    (summary.max_severity !== undefined && !oneOf(summary.max_severity, SEVERITIES)) ||
    (summary.unknown_severities !== undefined && !count(summary.unknown_severities))) return false;
  if (summary.skill_risk_score !== undefined || summary.skill_risk_level !== undefined) {
    const score = summary.skill_risk_score;
    if (typeof score !== "number" || !Number.isFinite(score) || score < 0 || score > 100 ||
      !oneOf(summary.skill_risk_level, SKILL_RISK_LEVELS)) return false;
  }
  const severityCounts = summary.severity_counts as Partial<Record<ScanSeverity, number>>;
  const severityTotal = Object.values(severityCounts).reduce<number>((total, value) => total + value, 0);
  if (severityTotal !== summary.findings) return false;
  const ranked = SEVERITIES.find((severity) => (severityCounts[severity] ?? 0) > 0);
  if (ranked !== summary.max_severity) return false;
  if (!Array.isArray(providers) || providers.length > PROVIDERS.length || !providers.every(provider) ||
    new Set(providers.map((p) => p.name)).size !== providers.length ||
    !providers.every((p) => PROVIDER_COUNTS.every((key) => p[key] <= summary[key]))) return false;
  const advice = value.checker_advice;
  if (advice !== undefined && (!Array.isArray(advice) || advice.length > providers.length ||
    !advice.every((row) => object(row) && providers.some((p) => p.name === row.provider) && oneOf(row.status, CHECKER_ADVICE) &&
      ((row.status === "unavailable" || row.status === "no_eligible_evidence")
        ? row.reviewed === undefined
        : count(row.reviewed) && row.reviewed >= 1 && row.reviewed <= 8)) ||
    new Set(advice.map((row) => row.provider)).size !== advice.length)) return false;
  const roots = scope.known_roots;
  if (!Array.isArray(findings) || findings.length > limits.finding_details ||
    !findings.every((row) => finding(row, roots)) || summary.findings - summary.findings_omitted !== findings.length ||
    !Array.isArray(skips) || skips.length > limits.skip_details ||
    !skips.every((row) => skip(row, roots)) || summary.skipped - summary.skips_omitted !== skips.length) return false;

  const { not_covered: notCovered, incomplete_kinds: incompleteKinds } = value;
  if (notCovered !== undefined && (!Array.isArray(notCovered) || notCovered.length > 64 ||
    !notCovered.every((row) => object(row) && isScanProviderName(row.provider) && boundedText(row.surface, 128)))) return false;
  if (incompleteKinds !== undefined && (!Array.isArray(incompleteKinds) || !incompleteKinds.every((kind) => oneOf(kind, ARTIFACT_KINDS)))) return false;

  const partial = summary.skipped > 0 || summary.truncated > 0 || summary.unavailable > 0 ||
    summary.findings_omitted > 0 || summary.skips_omitted > 0 || summary.strings_truncated > 0 ||
    (summary.unknown_severities ?? 0) > 0 ||
    scope.roots_omitted > 0 || scope.regexp2_exhausted;
  if (partial) return outcome === "partial" && scope.coverage === "partial";
  return outcome === "complete" && scope.coverage === (summary.scanned > 0 ? "complete" : "none") &&
    summary.discovered === summary.scanned &&
    providers.every((p) => !p.evidence_unknown && p.discovered === p.scanned) &&
    findings.every((row) => !row.truncated && !row.unavailable) && !incompleteKinds?.length;
}
