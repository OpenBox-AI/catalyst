import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { parseLine, splitLines } from "./bridge";
import { isScan } from "./scan";

function load(name: string) {
  const raw = readFileSync(join(__dirname, "__fixtures__", `scan__${name}.json.golden`), "utf8");
  const lines = splitLines(raw);
  expect(lines).toHaveLength(1);
  const event = parseLine(lines[0]!);
  expect(event.event).toBe("document");
  if (event.event === "document" && isScan(event.body)) return event.body;
  throw new Error(`Invalid Scan golden: ${name}`);
}

describe("isScan", () => {
  it.each(["clean", "findings", "partial", "no-providers"])("accepts the Go %s golden", (name) => {
    expect(isScan(load(name))).toBe(true);
  });

  it("validates local evidence and continues accepting legacy reports", () => {
    const scan = load("findings");
    const legacy = structuredClone(scan);
    for (const f of legacy.findings) {
      delete f.evidence;
      for (const location of f.locations) delete location.path;
    }
    expect(isScan(legacy)).toBe(true);
    for (const evidence of [
      { mapping: "source", line: 0, end_line: 1, redacted: false, truncated: false },
      { mapping: "source", line: 3, end_line: 2, redacted: false, truncated: false },
      { mapping: "normalized", line: 1, redacted: false, truncated: false },
      { mapping: "extracted", excerpt: "x".repeat(513), redacted: false, truncated: false },
      { mapping: "extracted", excerpt: "hidden\u202etext", redacted: false, truncated: false },
    ]) {
      const bad = structuredClone(scan) as unknown as { findings: { evidence: unknown }[] };
      bad.findings[0]!.evidence = evidence;
      expect(isScan(bad)).toBe(false);
    }
    for (const path of ["relative/file", "https://example.test/file", "/tmp/hidden\u202ename", "/" + "x".repeat(4096)]) {
      const bad = structuredClone(scan);
      bad.findings[0]!.locations[0]!.path = path;
      expect(isScan(bad)).toBe(false);
    }
  });

  it("reads what a check never covers, with or without it", () => {
    const { not_covered: _, incomplete_kinds: __, ...older } = load("partial");
    expect(isScan(older)).toBe(true);
    const clean = load("clean");
    expect(isScan({ ...clean, not_covered: [{ provider: "muse", surface: "muse_skills" }] })).toBe(true);
    for (const extra of [
      { not_covered: null }, { not_covered: [{ provider: "other", surface: "x" }] }, { not_covered: [{ provider: "muse", surface: "" }] },
      { incomplete_kinds: ["file"] }, { incomplete_kinds: ["skill"] },
    ]) expect(isScan({ ...clean, ...extra }), JSON.stringify(extra)).toBe(false);
  });

  it("rejects malformed document shapes and inconsistent totals", () => {
    const scan = load("findings");
    const bad = [
      { schema_version: 1 },
      { ...scan, schema_version: 1.5 },
      { ...scan, outcome: "ok" },
      { ...scan, scanned_at: "November" },
      { ...scan, corpus: { ...scan.corpus, rule_count: 0 } },
      { ...scan, scope: { ...scan.scope, limits: {} } },
      { ...scan, scope: { ...scan.scope, coverage: "unknown" } },
      { ...scan, scope: { ...scan.scope, coverage: "none" } },
      { ...scan, outcome: "partial", scope: { ...scan.scope, coverage: "partial" } },
      { ...scan, summary: { ...scan.summary, discovered: -1 } },
      { ...scan, summary: { ...scan.summary, scanned: 0.5 } },
      { ...scan, summary: { ...scan.summary, scanned: scan.summary.discovered + 1 } },
      { ...scan, summary: { ...scan.summary, findings: scan.summary.findings + 1 } },
      { ...scan, findings: null },
      { ...scan, skips: null },
      { ...scan, providers: [{ ...scan.providers[0], name: "unknown" }] },
      { ...scan, providers: [{ ...scan.providers[0], evidence_unknown: "false" }] },
      { ...scan, providers: [{ ...scan.providers[0], skipped: -1 }] },
      { ...scan, providers: [scan.providers[0], scan.providers[0]] },
      { ...scan, findings: [{ ...scan.findings[0], kind: "file" }, ...scan.findings.slice(1)] },
      { ...scan, findings: [{ ...scan.findings[0], locations: [] }, ...scan.findings.slice(1)] },
      { ...scan, findings: [{ ...scan.findings[0], title: 1 }, ...scan.findings.slice(1)] },
      { ...scan, findings: [{ ...scan.findings[0], severity: "urgent" }, ...scan.findings.slice(1)] },
      { ...scan, summary: { ...scan.summary, max_severity: "urgent" } },
      { ...scan, summary: { ...scan.summary, severity_counts: { ...scan.summary.severity_counts, urgent: 1 } } },
      { ...scan, summary: { ...scan.summary, severity_counts: null } },
      { ...scan, summary: { ...scan.summary, max_severity: "high" } },
    ];
    for (const doc of bad) expect(isScan(doc), JSON.stringify(doc)).toBe(false);
  });

  it.each(["/Users/dev/config", "file:///Users/dev/config", "C:\\Users\\dev\\config", "~/config", "../config", "skills/../config", "hooks\n.json", "あ".repeat(342)])(
    "rejects an unsafe artifact label %s in findings and skips",
    (label) => {
      const scan = load("findings");
      const partial = load("partial");
      const finding = scan.findings[0]!;
      const location = finding.locations[0]!;
      expect(isScan({ ...scan, findings: [{ ...finding, locations: [{ ...location, label }] }, ...scan.findings.slice(1)] })).toBe(false);
      expect(isScan({ ...partial, skips: [{ ...partial.skips[0], label }, ...partial.skips.slice(1)] })).toBe(false);
    },
  );

  it("refuses complete coverage if the report contains any gap or omitted detail", () => {
    const scan = load("findings");
    const partial = load("partial");
    const bad = [
      { ...partial, outcome: "complete", scope: { ...partial.scope, coverage: "complete" } },
      { ...scan, scope: { ...scan.scope, roots_omitted: 1 } },
      { ...scan, scope: { ...scan.scope, regexp2_exhausted: true } },
      { ...scan, summary: { ...scan.summary, truncated: 1 } },
      { ...scan, summary: { ...scan.summary, unavailable: 1 } },
      { ...scan, summary: { ...scan.summary, findings_omitted: 1 }, findings: scan.findings.slice(1) },
      { ...scan, summary: { ...scan.summary, skips_omitted: 1, skipped: 1 } },
      { ...scan, summary: { ...scan.summary, strings_truncated: 1 } },
    ];
    for (const doc of bad) expect(isScan(doc), JSON.stringify(doc)).toBe(false);
  });
});
