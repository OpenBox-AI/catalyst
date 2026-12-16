import { Fragment, useId, useState } from "react";
import { cn } from "cn";
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { useScanController } from "../app-context";
import type { ScanEvidence, ScanFinding, ScanLocation, ScanProviderName } from "../cli/scan";
import { Callout } from "../ui/callout";
import { Button } from "../ui/controls";
import { Disclosure } from "../ui/disclosure";
import { DataTable, FIT_CELL, Heading, Note, Row, Stack, Sub } from "../ui/layout";
import { Badge, Card, humanize, toolName } from "../ui/parts";
import { scanGuidance } from "./scan-guidance";

type Occurrence = {
  location: ScanLocation;
  providers: Set<ScanProviderName>;
  finding: ScanFinding;
};

type Group = {
  key: string;
  finding: ScanFinding;
  providers: Set<ScanProviderName>;
  occurrences: Map<string, Occurrence>;
};

const severityRank = ["critical", "high", "medium", "low", "info"];

function groupKey(finding: ScanFinding) {
  return JSON.stringify([finding.rule_id, finding.title, finding.category, finding.severity]);
}

function occurrenceKey(finding: ScanFinding, location: ScanLocation) {
  // Exact paths identify shared sources; legacy labels cannot establish identity.
  const source = location.path
    ? [location.path, location.selector ?? "", finding.kind]
    : [location.provider, location.scope, location.root_ordinal ?? 0, location.selector ?? location.label, finding.kind];
  return JSON.stringify(source);
}

function groupFindings(findings: ScanFinding[]) {
  const groups = new Map<string, Group>();
  for (const finding of findings) {
    const key = groupKey(finding);
    let group = groups.get(key);
    if (!group) {
      group = { key, finding, providers: new Set(), occurrences: new Map() };
      groups.set(key, group);
    }
    for (const location of finding.locations) {
      if (location.provider) group.providers.add(location.provider);
      const id = occurrenceKey(finding, location);
      const occurrence = group.occurrences.get(id);
      if (occurrence) {
        if (location.provider) occurrence.providers.add(location.provider);
      } else {
        group.occurrences.set(id, { location, finding, providers: new Set(location.provider ? [location.provider] : []) });
      }
    }
  }
  return [...groups.values()].sort((a, b) =>
    severityRank.indexOf(a.finding.severity) - severityRank.indexOf(b.finding.severity) ||
    a.finding.title.localeCompare(b.finding.title));
}

function providerNames(providers: Set<ScanProviderName>) {
  return [...providers].sort().map(toolName).join(", ") || "Project";
}

function lineRange(evidence?: ScanEvidence) {
  if (!evidence?.line) return "";
  const end = evidence.end_line !== evidence.line ? `–${evidence.end_line}` : "";
  return ` · Line ${evidence.line}${end}`;
}

function CopyButton({ text, children }: { text: string; children: string }) {
  const [status, setStatus] = useState("");
  async function copy() {
    try {
      if (!navigator.clipboard) throw new Error("Clipboard unavailable");
      await navigator.clipboard.writeText(text);
      setStatus("Copied");
    } catch {
      setStatus("Could not copy. Select and copy the text manually.");
    }
  }
  return <span className="inline-flex flex-col items-start gap-1">
    <Button variant="secondary" size="sm" onClick={() => void copy()}>{children}</Button>
    <span role="status" className="text-xs text-muted-foreground">{status}</span>
  </span>;
}

function Evidence({ evidence }: { evidence?: ScanEvidence }) {
  return <Stack gap="sm">
    <Note>Representative match; the file may contain additional matching text.</Note>
    {evidence?.excerpt
      ? <blockquote className="border-l-3 border-ring bg-secondary p-3 whitespace-pre-wrap wrap-anywhere text-foreground select-text">{evidence.excerpt}</blockquote>
      : <p>{evidence?.redacted ? "Matched text is hidden because it contains sensitive content." : "This report does not include a matched excerpt. Inspect the source in your editor."}</p>}
    {evidence?.mapping === "normalized" && <Note>Matched after text normalization or decoding. An exact source line could not be verified.</Note>}
    {evidence?.mapping === "extracted" && <Note>Matched in extracted text, or text repeated in the source. An exact source line could not be verified.</Note>}
    {evidence?.redacted && <Note>Detected secrets were hidden before this evidence was displayed.</Note>}
    {evidence?.truncated && <Note>The evidence excerpt was shortened.</Note>}
  </Stack>;
}

export function ScanFindings({ findings, reviewed, onReview }: {
  findings: ScanFinding[]; reviewed: ReadonlySet<string>; onReview: (key: string) => void;
}) {
  const scan = useScanController();
  const uid = useId();
  if (!findings.length) return null;
  const busy = scan.status === "running";
  return <Card title="Findings" label="Scan findings">
    {groupFindings(findings).map((group, index) => {
      const { finding } = group;
      const advice = scanGuidance(finding);
      const isReviewed = reviewed.has(group.key);
      const count = group.occurrences.size;
      const kinds = [...new Set([...group.occurrences.values()].map((o) => o.finding.kind))];
      return <article className={cn("flex flex-col gap-3 border-t px-6 py-4 first-of-type:border-t-0", isReviewed && "bg-secondary [--scroll-surface:var(--secondary)]")} key={group.key}>
        <Row wrap>
          <Heading level={4} className="min-w-3/5 flex-1">{finding.title}</Heading>
          <Badge tone={severityRank.indexOf(finding.severity) < 2 ? "err" : finding.severity === "medium" ? "warn" : "gray"}>{humanize(finding.severity)}</Badge>
          {isReviewed && <Badge tone="gray">Reviewed</Badge>}
        </Row>
        <Note>{humanize(finding.category || finding.kind)} · {finding.rule_id}</Note>
        <p>Affects {providerNames(group.providers)} · {count} {count === 1 ? "location" : "locations"}</p>
        <Callout tone="neutral" title="Why this matters">{advice.why}</Callout>
        <Note>A pattern match needs review. It does not prove the instruction ran or that data was disclosed.</Note>
        <Heading level={5} id={`${uid}-${index}`}>Where it was found</Heading>
        {/* Full-bleed in the card: the table's cells carry the card inset themselves. */}
        <div className="-mx-6 border-y">
          <DataTable aria-labelledby={`${uid}-${index}`}>
            <TableHeader><TableRow><TableHead>Location</TableHead><TableHead>Providers</TableHead><TableHead>Kind</TableHead><TableHead><span className="sr-only">Actions</span></TableHead></TableRow></TableHeader>
            <TableBody>{[...group.occurrences.entries()].map(([id, { location, providers, finding: occurrence }]) => <Fragment key={id}>
              {/* The evidence takes a full-width row under its location, unruled between the two. */}
              <TableRow className="border-b-0 hover:bg-transparent">
                <TableCell className="min-w-48">
                  <code className="font-mono text-sm whitespace-pre-wrap wrap-anywhere text-foreground select-text">{location.path || location.label}</code>
                  {location.selector && <code className="block font-mono text-xs whitespace-pre-wrap wrap-anywhere">{location.selector}</code>}
                  <Sub className="tabular-nums">{humanize(location.scope)}{lineRange(occurrence.evidence)}</Sub>
                  {!location.path && location.scope !== "inventory" && <Note>{location.details_unavailable ? "The exact path could not be safely displayed." : "This report has no exact file path. Run a fresh scan with the updated CLI."}</Note>}
                </TableCell>
                <TableCell className="min-w-28">{providerNames(providers)}</TableCell>
                <TableCell className={FIT_CELL}>{humanize(occurrence.kind)}</TableCell>
                <TableCell className={cn(FIT_CELL, "text-right")}>{location.path && <CopyButton text={location.path}>Copy path</CopyButton>}</TableCell>
              </TableRow>
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={4}>
                  {/* Mounted while closed, like the disclosure it replaces: the evidence stays in the page, hidden. */}
                  <Disclosure summary="View evidence" forceMount><Evidence evidence={occurrence.evidence} /></Disclosure>
                  {(occurrence.truncated || occurrence.unavailable) && <Note>{occurrence.truncated && "Only part of this artifact was checked. "}{occurrence.unavailable && "Some checks were unavailable."}</Note>}
                </TableCell>
              </TableRow>
            </Fragment>)}</TableBody>
          </DataTable>
        </div>
        <div className="flex max-w-3xl flex-col gap-2 text-secondary-foreground">
          <Heading level={5}>What to do</Heading>
          {kinds.map((kind) => <p key={kind}>{scanGuidance({ ...finding, kind }).action}</p>)}
          <p>{advice.repair}</p>
          <Heading level={5}>Prevent this from returning</Heading>
          <p>Review changes to agent instructions, skills, hooks, and MCP definitions before enabling them. Keep examples separate from active instructions and grant only the access each task needs.</p>
          <Heading level={5}>Verify your change</Heading>
          <p>Save your changes, then scan again. Check that the finding is absent and that the affected source was scanned. Missing files, skipped checks, or a failed scan do not prove a fix.</p>
          {kinds.includes("mcp-tool-definition") && <p>Stored tool evidence is a snapshot. A new scan checks that snapshot; it cannot verify an upstream correction until OpenBox observes the updated definition.</p>}
        </div>
        <Row wrap className="items-start">
          <Button variant="secondary" size="sm" disabled={busy} onClick={() => void scan.start()}>Rescan to verify</Button>
          <CopyButton text={`${humanize(finding.severity)} severity: ${finding.title} (${finding.rule_id})\n${advice.why}\n${advice.repair}\nRun a fresh scan to verify. Reviewed does not mean fixed.`}>Copy finding summary</CopyButton>
          <Button variant="secondary" size="sm" disabled={busy || isReviewed || scan.stale} onClick={() => onReview(group.key)}>{isReviewed ? "Marked Reviewed" : "Mark Reviewed"}</Button>
        </Row>
        <Note>Reviewed means acknowledged, not fixed. It does not change protection or hide this finding from future scans.</Note>
      </article>;
    })}
  </Card>;
}
