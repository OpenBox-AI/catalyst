// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { beforeEach, describe, expect, it } from "vitest";
import type { ScanDoc } from "./cli/scan";
import { SCAN_SUMMARY_STORAGE_KEY, clearScanSummary, persistScanSummary, readScanSummary } from "./scan-summary";

const report = JSON.parse(readFileSync(join(__dirname, "cli/__fixtures__/scan__findings.json.golden"), "utf8")) as ScanDoc;

describe("last scan summary persistence", () => {
  beforeEach(() => window.localStorage.clear());

  it("persists only the versioned allowlist and never finding or location details", () => {
    const withEvidence = structuredClone(report);
    withEvidence.findings[0]!.locations[0]!.path = "/Users/example/private-project/AGENTS.md";
    withEvidence.findings[0]!.locations[0]!.selector = "private-entry";
    withEvidence.findings[0]!.evidence = { mapping: "source", line: 4, end_line: 4, excerpt: "private-excerpt", redacted: false, truncated: false };
    const summary = persistScanSummary(withEvidence);
    expect(summary).toEqual({
      schema_version: 1,
      run: report.run,
      scanned_at: report.scanned_at,
      outcome: report.outcome,
      counts: { scanned: 1, skipped: 0, truncated: 0, unavailable: 0, findings: 1 },
      severity_counts: { medium: 1 },
      max_severity: "medium",
      corpus_version: report.corpus.version,
    });
    const raw = window.localStorage.getItem(SCAN_SUMMARY_STORAGE_KEY) ?? "";
    expect(raw).not.toMatch(/AGENTS\.md|ATR-2026|PWNED|rule_id|locations|providers|skips|private-project|private-entry|private-excerpt|excerpt|selector/);
    expect(readScanSummary()).toEqual(summary);
  });

  it.each([
    { schema_version: 2 },
    { schema_version: 1, scanned_at: "not-a-date", outcome: "complete", counts: {}, severity_counts: {}, corpus_version: "x" },
    { schema_version: 1, scanned_at: report.scanned_at, outcome: "complete", counts: { scanned: 0, skipped: 0, truncated: 0, unavailable: 0, findings: 1 }, severity_counts: { urgent: 1 }, corpus_version: "x" },
  ])("discards an invalid or future summary", (value) => {
    window.localStorage.setItem(SCAN_SUMMARY_STORAGE_KEY, JSON.stringify(value));
    expect(readScanSummary()).toBeNull();
    expect(window.localStorage.getItem(SCAN_SUMMARY_STORAGE_KEY)).toBeNull();
  });

  it("keeps the summary of the scan that started last, whichever finished last", () => {
    const later = { ...structuredClone(report), run: 200, scanned_at: "2026-11-11T00:00:00Z" };
    const earlier = { ...structuredClone(report), run: 100, scanned_at: "2026-11-11T00:00:00Z" };
    persistScanSummary(later);
    // The earlier scan's report arrives after, with the same scanned_at: it does not replace the newer one.
    expect(persistScanSummary(earlier).run).toBe(200);
    expect(readScanSummary()?.run).toBe(200);
  });

  it("orders by finish time when either summary has no run number (an older CLI)", () => {
    const { run: _run, ...unnumbered } = structuredClone(report);
    persistScanSummary({ ...unnumbered, scanned_at: "2026-11-12T00:00:00Z" });
    expect(persistScanSummary({ ...structuredClone(report), run: 5, scanned_at: "2026-11-11T00:00:00Z" }).scanned_at).toBe("2026-11-12T00:00:00Z");
    expect(persistScanSummary({ ...structuredClone(report), run: 6, scanned_at: "2026-11-13T00:00:00Z" }).run).toBe(6);
  });

  it("clears the exact storage key", () => {
    window.localStorage.setItem("unrelated", "keep");
    persistScanSummary(report);
    clearScanSummary();
    expect(window.localStorage.getItem(SCAN_SUMMARY_STORAGE_KEY)).toBeNull();
    expect(window.localStorage.getItem("unrelated")).toBe("keep");
  });
});
