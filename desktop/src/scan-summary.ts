import type { ScanDoc, ScanSeverity } from "./cli/scan";

export const SCAN_SUMMARY_STORAGE_KEY = "openbox.last-scan-summary.v1";
const SEVERITIES: readonly ScanSeverity[] = ["critical", "high", "medium", "low", "info"];
const COUNT_KEYS = ["scanned", "skipped", "truncated", "unavailable", "findings"] as const;

export interface LastScanSummary {
  schema_version: 1;
  /** The report's run number, when its CLI numbers runs. */
  run?: number;
  scanned_at: string;
  outcome: "complete" | "partial";
  counts: Record<typeof COUNT_KEYS[number], number>;
  severity_counts: Partial<Record<ScanSeverity, number>>;
  max_severity?: ScanSeverity;
  corpus_version: string;
}

function storageOf(storage?: Storage): Storage | null {
  if (storage) return storage;
  try {
    return globalThis.localStorage;
  } catch {
    return null;
  }
}

function nonNegativeInteger(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

function exactKeys(value: Record<string, unknown>, keys: readonly string[]): boolean {
  const actual = Object.keys(value).sort();
  const expected = [...keys].sort();
  return actual.length === expected.length && actual.every((key, index) => key === expected[index]);
}

function validSummary(value: unknown): value is LastScanSummary {
  if (typeof value !== "object" || value === null || Array.isArray(value)) return false;
  const summary = value as Record<string, unknown>;
  const allowed = ["schema_version", "run", "scanned_at", "outcome", "counts", "severity_counts", "max_severity", "corpus_version"];
  const present = allowed.filter((key) => (key !== "max_severity" || summary.max_severity !== undefined) && (key !== "run" || summary.run !== undefined));
  if (summary.run !== undefined && !nonNegativeInteger(summary.run)) return false;
  if (!exactKeys(summary, present) || summary.schema_version !== 1 ||
    typeof summary.scanned_at !== "string" || !Number.isFinite(Date.parse(summary.scanned_at)) ||
    (summary.outcome !== "complete" && summary.outcome !== "partial") ||
    typeof summary.corpus_version !== "string" || summary.corpus_version.trim() === "") return false;
  if (typeof summary.counts !== "object" || summary.counts === null || Array.isArray(summary.counts) ||
    !exactKeys(summary.counts as Record<string, unknown>, COUNT_KEYS) ||
    !COUNT_KEYS.every((key) => nonNegativeInteger((summary.counts as Record<string, unknown>)[key]))) return false;
  if (typeof summary.severity_counts !== "object" || summary.severity_counts === null || Array.isArray(summary.severity_counts)) return false;
  const severityCounts = summary.severity_counts as Record<string, unknown>;
  if (Object.keys(severityCounts).some((key) => !SEVERITIES.includes(key as ScanSeverity) || !nonNegativeInteger(severityCounts[key]))) return false;
  const counts = summary.counts as LastScanSummary["counts"];
  if (Object.values(severityCounts).reduce<number>((total, count) => total + Number(count), 0) !== counts.findings) return false;
  const maxSeverity = SEVERITIES.find((severity) => Number(severityCounts[severity] ?? 0) > 0);
  return summary.max_severity === maxSeverity;
}

export function summaryOf(report: ScanDoc): LastScanSummary {
  const { summary } = report;
  return {
    schema_version: 1,
    ...(report.run !== undefined ? { run: report.run } : {}),
    scanned_at: report.scanned_at,
    outcome: report.outcome,
    counts: {
      scanned: summary.scanned,
      skipped: summary.skipped,
      truncated: summary.truncated,
      unavailable: summary.unavailable,
      findings: summary.findings,
    },
    severity_counts: { ...summary.severity_counts },
    ...(summary.max_severity ? { max_severity: summary.max_severity } : {}),
    corpus_version: report.corpus.version,
  };
}

/** Whether summary `a` comes from a scan started before `b`'s: by run number when both have one, else
 *  by when each finished. */
export function summaryIsOlder(a: Pick<LastScanSummary, "run" | "scanned_at">, b: Pick<LastScanSummary, "run" | "scanned_at">): boolean {
  if (a.run !== undefined && b.run !== undefined) return a.run < b.run;
  return Date.parse(a.scanned_at) < Date.parse(b.scanned_at);
}

/** Saves `report`'s summary for Overview, unless the one saved (by another window, say) is newer: that
 *  one is returned instead, so the last scan to start wins, not the last to finish. */
export function persistScanSummary(report: ScanDoc, storage?: Storage): LastScanSummary {
  const summary = summaryOf(report);
  const saved = readScanSummary(storage);
  if (saved && summaryIsOlder(summary, saved)) return saved;
  try {
    storageOf(storage)?.setItem(SCAN_SUMMARY_STORAGE_KEY, JSON.stringify(summary));
  } catch {
    // The in-memory result remains authoritative when browser storage is unavailable.
  }
  return summary;
}

export function readScanSummary(storage?: Storage): LastScanSummary | null {
  const target = storageOf(storage);
  if (!target) return null;
  try {
    const raw = target.getItem(SCAN_SUMMARY_STORAGE_KEY);
    if (!raw) return null;
    const value: unknown = JSON.parse(raw);
    if (validSummary(value)) return value;
    target.removeItem(SCAN_SUMMARY_STORAGE_KEY);
  } catch {
    try {
      target.removeItem(SCAN_SUMMARY_STORAGE_KEY);
    } catch {
      // Storage is unavailable; there is nothing else to discard.
    }
  }
  return null;
}

export function clearScanSummary(storage?: Storage): void {
  const target = storageOf(storage);
  if (!target) throw new Error("Browser storage is unavailable.");
  target.removeItem(SCAN_SUMMARY_STORAGE_KEY);
}
