import { Fragment, useId, useState } from "react";
import { cn } from "cn";
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { useScanController } from "../app-context";
import type { ScanEvidence, ScanFinding, ScanLocation, ScanProviderName } from "../cli/scan";
import { Callout } from "../ui/callout";
import { Button } from "../ui/controls";
import { Disclosure, TechnicalDetails } from "../ui/disclosure";
import { DataTable, FIT_CELL, Heading, Note, Row, Stack, Sub } from "../ui/layout";
import { Badge, Card, humanize, toolName } from "../ui/parts";
import { categoryName, scanGuidance } from "./scan-guidance";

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
      setStatus("Couldn’t copy. Select the text and copy it yourself.");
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
    {evidence?.mapping === "normalized" && <Note>Found after Catalyst tidied up the text, so it can’t point to the exact line.</Note>}
    {evidence?.mapping === "extracted" && <Note>Catalyst can’t point to the exact line for this one.</Note>}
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
  const groups = groupFindings(findings);
  // What needs a look first (critical, high, medium); low and informational findings fold into "Probably fine".
  const needsLook = groups.filter((group) => severityRank.indexOf(group.finding.severity) <= 2);
  const probablyFine = groups.filter((group) => severityRank.indexOf(group.finding.severity) > 2);
  const article = (group: (typeof groups)[number], index: number) => {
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
        <Note>{finding.category ? categoryName(finding.category, humanize) : humanize(finding.kind)}</Note>
        <p>Affects {providerNames(group.providers)} · {count} {count === 1 ? "location" : "locations"}</p>
        <Callout tone="neutral" title="Why this matters">{advice.why}</Callout>
        <Note>This text looks risky. It doesn’t mean anything ran or that data leaked.</Note>
        <Heading level={5} id={`${uid}-${index}`}>Where it was found</Heading>
        {/* Full-bleed in the card: the table's cells carry the card inset themselves. */}
        <div className="-mx-6 border-y">
          <DataTable aria-labelledby={`${uid}-${index}`}>
            <TableHeader><TableRow><TableHead>Location</TableHead><TableHead>Agents</TableHead><TableHead>Kind</TableHead><TableHead><span className="sr-only">Actions</span></TableHead></TableRow></TableHeader>
            <TableBody>{[...group.occurrences.entries()].map(([id, { location, providers, finding: occurrence }]) => <Fragment key={id}>
              {/* The evidence takes a full-width row under its location, unruled between the two. */}
              <TableRow className="border-b-0 hover:bg-transparent">
                <TableCell className="min-w-48">
                  <code className="font-mono text-sm whitespace-pre-wrap wrap-anywhere text-foreground select-text">{location.path || location.label}</code>
                  {location.selector && <code className="block font-mono text-xs whitespace-pre-wrap wrap-anywhere">{location.selector}</code>}
                  <Sub className="tabular-nums">{humanize(location.scope)}{lineRange(occurrence.evidence)}</Sub>
                  {!location.path && location.scope !== "inventory" && <Note>{location.details_unavailable ? "Catalyst couldn’t safely show the exact path." : "This report has no exact file path. Update Catalyst and run Security Check again."}</Note>}
                </TableCell>
                <TableCell className="min-w-28">{providerNames(providers)}</TableCell>
                <TableCell className={FIT_CELL}>{humanize(occurrence.kind)}</TableCell>
                <TableCell className={cn(FIT_CELL, "text-right")}>{location.path && <CopyButton text={location.path}>Copy path</CopyButton>}</TableCell>
              </TableRow>
              <TableRow className="hover:bg-transparent">
                <TableCell colSpan={4}>
                  {/* Mounted while closed, like the disclosure it replaces: the evidence stays in the page, hidden. */}
                  <Disclosure summary="View evidence" forceMount><Evidence evidence={occurrence.evidence} /></Disclosure>
                  {(occurrence.truncated || occurrence.unavailable) && <Note>{occurrence.truncated && "Only part of this file was checked. "}{occurrence.unavailable && "Some checks were unavailable."}</Note>}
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
          <p>Check new agent instructions, skills and connected tools before you turn them on. Give each one only the access it needs.</p>
          <Heading level={5}>Verify your change</Heading>
          <p>Save your changes and run Security Check again. The fix worked if the finding has gone and the file was checked.</p>
          {kinds.includes("mcp-tool-definition") && <p>Catalyst checks a saved copy of this tool’s details. If the tool’s maker fixes it, Catalyst will see the fix the next time your agent uses the tool.</p>}
        </div>
        <Row wrap className="items-start">
          <Button variant="secondary" size="sm" disabled={busy} onClick={() => void scan.start()}>Check again</Button>
          <CopyButton text={`${humanize(finding.severity)} severity: ${finding.title} (${finding.rule_id})\n${advice.why}\n${advice.repair}\nRun Security Check again to confirm. Reviewed doesn’t mean fixed.`}>Copy finding summary</CopyButton>
          <Button variant="secondary" size="sm" disabled={busy || isReviewed || scan.stale} onClick={() => onReview(group.key)}>{isReviewed ? "Marked reviewed" : "Mark reviewed"}</Button>
        </Row>
        <Note>Reviewed means you’ve seen it, not that it’s fixed. It will still show up in later checks.</Note>
        <TechnicalDetails items={[{ label: "Rule ID", value: finding.rule_id, mono: true }]} />
      </article>;
  };
  return <Card title={needsLook.length ? "Needs a look" : "Findings"} label="Security Check findings">
    {needsLook.map(article)}
    {probablyFine.length > 0 && (
      <div className={cn("px-6 py-4", needsLook.length > 0 && "border-t")}>
        <Disclosure summary={`Probably fine (${probablyFine.length})`}>
          <div className="-mx-6 mt-2 border-t">{probablyFine.map((group, index) => article(group, needsLook.length + index))}</div>
        </Disclosure>
      </div>
    )}
  </Card>;
}
