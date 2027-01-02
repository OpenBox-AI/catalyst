import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { ScanFindings } from "./ScanFindings";
import { useDevice, useScanController } from "../app-context";
import type { ScanController } from "../app-context";
import { isScanProviderName, type ScanDoc, type ScanFinding, type ScanLocation, type ScanProviderName, type ScanSkip } from "../cli/scan";
import { hooksStateOf, type HooksState, type StatusDoc } from "../cli/types";
import { Callout } from "../ui/callout";
import { Button } from "../ui/controls";
import { TechnicalDetails } from "../ui/disclosure";
import { Icon } from "../ui/icons";
import { CardBody, metricRow, Note, Page, SettingRow, Stack } from "../ui/layout";
import { Badge, Card, EmptyState, ErrorNote, Metric, Spinner, humanize, toolName, when, type Tone } from "../ui/parts";
import { Toolbar, Window } from "../ui/window";
import { withDevice } from "../platform/strings";

export interface LiveMonitorSummary {
  health: "ok" | "warn" | "error" | "unknown";
  /** `hooksState` is set for a protected agent whose CLI reports where its hooks are. */
  providers: { name: ScanProviderName; governed: boolean; hooksState?: HooksState }[];
}

export function liveMonitorSummaryOf(status: StatusDoc | null): LiveMonitorSummary {
  const health = status?.health;
  return {
    health: health === "ok" || health === "warn" || health === "error" ? health : "unknown",
    providers: (status?.tools ?? []).flatMap((tool) => {
      const { provider, installed, governed } = tool;
      if (!isScanProviderName(provider) || (!installed && !governed)) return [];
      const hooksState = governed ? hooksStateOf(tool) : undefined;
      return [{ name: provider, governed, ...(hooksState === undefined ? {} : { hooksState }) }];
    }),
  };
}

const MONITOR_HEALTH = {
  ok: "Healthy",
  warn: "Needs attention",
  error: "Checks issue",
  unknown: "Status unavailable",
};

/** Live protection beside a scan, for first-run setup, which has no Protection → Agents to show it. */
export function LiveMonitor({ summary }: { summary: LiveMonitorSummary }) {
  const healthTone = { ok: "ok", warn: "warn", error: "err", unknown: "gray" } as const;
  return (
    <Card title="Live checks" label="Live checks">
      <SettingRow title="Checks" control={<Badge tone={healthTone[summary.health]}>{MONITOR_HEALTH[summary.health]}</Badge>} />
      {summary.providers.map((provider) => {
        let badge = <Badge tone={provider.governed ? "ok" : "gray"}>{provider.governed ? "Checked" : "Checks off"}</Badge>;
        if (provider.hooksState === "needs_migration") badge = <Badge tone="warn">Needs attention</Badge>;
        return <SettingRow key={provider.name} title={toolName(provider.name)} control={badge} />;
      })}
    </Card>
  );
}

const SKIP_LABELS: Record<ScanSkip["reason"], string> = {
  absent: "File missing",
  unsupported_surface: "Not covered",
  permission: "Couldn’t open",
  malformed: "Settings unreadable",
  oversize: "File size limit reached",
  invalid_text: "Not plain text",
  symlink: "Shortcut skipped",
  special_file: "Skipped",
  vanished_or_raced: "File changed during scan",
  artifact_budget: "File limit reached",
  root_budget: "Project limit reached",
  entry_budget: "Too many files in folder",
  byte_budget: "Scan size limit reached",
  time_budget: "Scan time limit reached",
  evaluator_unavailable: "Check unavailable",
  stored_definition_unavailable: "Tool details missing",
  read_failed: "Unable to read file",
  skill_deep_scan_unavailable: "The deep Security Check of skills was incomplete",
  project_deep_scan_unavailable: "The deep Security Check of the project was incomplete",
};

const GAP_LABELS = new Map([
  ["claude_additional_instructions", "Additional Claude Code instructions"],
  ["claude_managed_drop_ins", "Claude Code settings files from your organization"],
  ["claude_managed_mdm_registry", "Claude Code settings from your organization"],
  ["claude_managed_server_policy", "Claude Code server settings from your organization"],
  ["claude_managed_unsupported_os", "Claude Code settings for this {device}"],
  ["claude_non_command_hook", "Claude Code automatic actions"],
  ["claude_unreadable_command_setting", "Claude Code setting that runs a command, in a form Catalyst can’t read"],
  ["claude_unreadable_front_matter", "Hooks or connected tools of a Claude Code subagent or command that Catalyst can’t read"],
  ["claude_unsupported_mcp_identity", "Claude Code connected tool Catalyst can’t identify"],
  ["codex_additional_hooks", "Additional Codex automatic actions"],
  ["codex_additional_instructions", "Additional Codex instructions"],
  ["codex_nested_project_settings", "Codex settings in folders inside a project"],
  ["codex_non_command_hook", "Codex automatic actions"],
  ["codex_unreadable_command_setting", "Codex setting that runs a command, in a form Catalyst can’t read"],
  ["codex_unsupported_mcp_identity", "Codex connected tool Catalyst can’t identify"],
  ["muse_instructions", "Your own Muse Code rules and memory"],
  ["muse_skills", "Skills from Muse Code plugins"],
  ["muse_mcp", "Muse Code connected tools"],
  ["muse_unsupported_mcp_identity", "Muse Code connected tool Catalyst can’t identify"],
  ["muse_non_command_hook", "Muse Code automatic actions"],
  ["remote_mcp_identity", "Online connected tool"],
  ["skill_deep_scan", "Code inside skills, which the deep Security Check reads"],
]);

const locationName = (l: ScanLocation) => `${l.label} · ${l.root_ordinal ? `Project ${l.root_ordinal} · ` : ""}${humanize(l.scope)}`;

/** The findings dimension only: how many issues were flagged, never whether everything was checked. */
function title(result: ScanDoc): string {
  const { summary } = result;
  if (summary.findings > 0) return `${summary.findings} ${summary.findings === 1 ? "finding" : "findings"}`;
  if (summary.scanned === 0) {
    if (result.providers.some((p) => p.installed || p.governed)) return "Nothing to check";
    return result.providers.some((p) => p.evidence_unknown) ? "Catalyst couldn’t confirm your agents" : "No agents found";
  }
  return result.scope.coverage === "partial" ? "Check incomplete" : "No findings";
}

/** The evidence dimension, as the CLI reports it: complete for the scope, partial, or nothing in scope. */
const COVERAGE = {
  complete: { label: "Complete", tone: "ok" },
  partial: { label: "Incomplete", tone: "warn" },
  none: { label: "Nothing to check here", tone: "gray" },
} as const;

const UNREADABLE = new Set<ScanSkip["reason"]>(["permission", "read_failed", "malformed", "invalid_text", "vanished_or_raced", "stored_definition_unavailable"]);
const LIMITED = new Set<ScanSkip["reason"]>(["oversize", "artifact_budget", "root_budget", "entry_budget", "byte_budget", "time_budget"]);

/** What Security Check covers, said the same way wherever it appears. */
const scopeLine = (device: string) => `Checks agent settings, instructions and connected tools on this ${device}. It is not a full code or malware audit.`;

const plural = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;

/** What a partial check left out, in counts the CLI reported, with no inference about the rest. */
export function gapSummary(result: ScanDoc): string {
  const { summary } = result;
  return [
    summary.skipped > 0 && `${plural(summary.skipped, "item")} skipped`,
    summary.unavailable > 0 && `${plural(summary.unavailable, "item")} unavailable`,
    summary.truncated > 0 && `${plural(summary.truncated, "item")} only partly checked`,
    summary.findings_omitted > 0 && `${plural(summary.findings_omitted, "finding detail")} left out`,
    summary.skips_omitted > 0 && `${plural(summary.skips_omitted, "skipped item detail")} left out`,
    result.scope.roots_omitted > 0 && `${plural(result.scope.roots_omitted, "project folder")} left out`,
    result.scope.regexp2_exhausted && "pattern matching reached its time limit",
  ].filter(Boolean).join(" · ");
}

/** How to retry a partial check, from the reasons the CLI gave for what it skipped. */
function retryAdvice(result: ScanDoc): string[] {
  const reasons = new Set(result.skips.map((skip) => skip.reason));
  const advice: string[] = [];
  if ([...reasons].some((reason) => UNREADABLE.has(reason))) advice.push("Catalyst couldn’t open the files listed under Not checked. Check you have access to them, then try again.");
  if ([...reasons].some((reason) => LIMITED.has(reason)) || result.scope.regexp2_exhausted) advice.push("Some items reached a size or time limit. Trying again checks them under the same limits.");
  advice.push("Trying again only reruns the check. It reads your agent settings and doesn’t change them.");
  return advice;
}

const checkedAgents = (result: ScanDoc) => result.providers.filter((p) => p.scanned > 0).map((p) => toolName(p.name)).join(", ");

const NO_PROJECT = "No project folder was checked. Work in a project with a connected agent, then run the check again.";

/** The coverage statement above the findings: clean for the scope, or incomplete with what was missed and a retry. */
function CoverageNote({ result, scan }: { result: ScanDoc; scan: ScanController }) {
  const { summary, scope } = result;
  if (scope.coverage === "partial") {
    const retry = (
      <Button variant="secondary" size="sm" disabled={scan.status === "running"} onClick={() => void scan.start(scan.mode === "standard" ? undefined : scan.mode)}>
        Try again
      </Button>
    );
    return (
      <Callout tone="warn" title="Check incomplete" label="Check coverage" action={retry}>
        <p>{plural(summary.scanned, "item")} checked · {gapSummary(result)}.</p>
        {scope.known_roots === 0 && <p>{NO_PROJECT}</p>}
        <p>{summary.findings > 0 ? "The findings below cover only what was checked." : "Nothing found in what was checked, but some items couldn’t be checked."}</p>
        {retryAdvice(result).map((line) => <p key={line}>{line}</p>)}
      </Callout>
    );
  }
  if (scope.coverage !== "complete") return null;
  if (summary.findings > 0) return scope.known_roots === 0 ? <Callout tone="neutral" title="No project folder checked" label="Check coverage"><p>{NO_PROJECT}</p></Callout> : null;
  const agents = checkedAgents(result);
  const roots = scope.known_roots > 0 ? ` and ${plural(scope.known_roots, "project folder")}` : "";
  return (
    <Callout tone="neutral" icon="check" title="No issues flagged in the items checked" label="Check coverage">
      <p>{plural(summary.scanned, "item")} checked{agents ? ` for ${agents}` : ""}{roots} · <time dateTime={result.scanned_at}>{when(result.scanned_at)}</time></p>
      {scope.known_roots === 0 && <p>{NO_PROJECT}</p>}
      <p>This covers the items in this check’s scope. It does not show that nothing else is wrong.</p>
    </Callout>
  );
}

/** What the scan left out, and the rule set it used: for support, under Technical details. */
function technicalItems(result: ScanDoc) {
  const { corpus, scope, summary } = result;
  const omitted = [
    [summary.findings_omitted, "finding detail", "omitted"],
    [summary.skips_omitted, "skip detail", "omitted"],
    [scope.roots_omitted, "project root", "omitted"],
    [summary.strings_truncated, "report label", "shortened"],
  ] as const;
  return [
    { label: "Checked at", value: result.scanned_at, mono: true },
    { label: "Coverage", value: COVERAGE[scope.coverage].label },
    { label: "Agents checked", value: checkedAgents(result) || "None" },
    { label: "Items", value: `${summary.discovered} found · ${summary.scanned} checked · ${summary.skipped} skipped · ${summary.unavailable} unavailable · ${summary.truncated} shortened` },
    { label: "Rules", value: `${corpus.version} · ${corpus.rule_count} rules` },
    ...(corpus.skill_version ? [{ label: "Skill rules", value: `${corpus.skill_version} · ${corpus.skill_rule_count} rules` }] : []),
    ...(corpus.structural_rules ? [
      { label: "Security audit pack SHA-256", value: corpus.structural_rules.security_audit_sha256 },
      { label: "Secrets pack SHA-256", value: corpus.structural_rules.secrets_sha256 },
    ] : []),
    { label: "Known project roots", value: String(scope.known_roots) },
    ...omitted.filter(([n]) => n > 0).map(([n, what, how]) => ({ label: "Left out", value: `${n} ${what}${n === 1 ? "" : "s"} ${how}` })),
    ...(scope.regexp2_exhausted ? [{ label: "Pattern matching", value: "Reached its evaluation time limit" }] : []),
  ];
}

function Report({ result, scan, findings = true }: { result: ScanDoc; scan: ScanController; /** Whether the findings are listed here; Protection lists them above the report. */ findings?: boolean }) {
  const device = useDevice();
  const { summary } = result;
  const coverage = COVERAGE[result.scope.coverage];
  const severity = summary.max_severity;
  const checkerLabels = {
    review_recommended: "Review recommended",
    no_additional_concern: "No additional concern",
    unavailable: "Model check unavailable",
    no_eligible_evidence: "Nothing to review",
  } as const;
  return (
    <>
      {scan.stale && (
        <Callout tone="warn" title="This result is out of date">
          The latest check didn’t finish, so this is the result from <time dateTime={result.scanned_at}>{when(result.scanned_at)}</time>.
        </Callout>
      )}
      <CoverageNote result={result} scan={scan} />
      <Card
        title={title(result)}
        right={
          <span className="flex items-center gap-2">
            <Badge tone={coverage.tone} dot>{coverage.label}</Badge>
            {severity && <Badge tone={severity === "critical" || severity === "high" ? "err" : severity === "medium" ? "warn" : "gray"}>{humanize(severity)}</Badge>}
            <time className="text-xs text-muted-foreground" dateTime={result.scanned_at}>{when(result.scanned_at)}</time>
          </span>
        }
      >
        <CardBody>
          <div className={metricRow(4)}>
            <Metric variant="inline" label="Checked" value={summary.scanned} />
            <Metric variant="inline" label="Skipped" value={summary.skipped} />
            <Metric variant="inline" label="Read in part" value={summary.truncated} />
            <Metric variant="inline" label="Unavailable" value={summary.unavailable} />
          </div>
        </CardBody>
        {summary.skill_risk_score !== undefined && summary.skill_risk_level !== undefined && (
          <SettingRow title="Highest skill risk" control={<span>{humanize(summary.skill_risk_level.toLowerCase())} · {summary.skill_risk_score}/100</span>} />
        )}
      </Card>
      {!!result.checker_advice?.length && (
        <Card title="Model review">
          {result.checker_advice.map((advice) => (
            <SettingRow key={advice.provider} title={toolName(advice.provider)} description={advice.reviewed ? `${advice.reviewed} ${advice.reviewed === 1 ? "finding" : "findings"} reviewed by the model` : undefined} control={checkerLabels[advice.status]} />
          ))}
        </Card>
      )}
      {findings && <ScanFindings findings={result.findings} reviewed={scan.reviewedGroups} onReview={scan.markReviewed} />}
      {result.skips.length > 0 && (
        <Card title="Not checked" label="Not checked">
          {result.skips.map((skip, i) => (
            <SettingRow key={i} title={<>{skip.provider ? `${toolName(skip.provider)} · ` : ""}<span data-user-content>{locationName(skip)}</span></>} description={withDevice(GAP_LABELS.get(skip.detail ?? "") ?? SKIP_LABELS[skip.reason], device)} />
          ))}
        </Card>
      )}
      {!!result.not_covered?.length && (
        <Card title="Not covered by this check" label="Not covered by this check">
          {result.not_covered.map(({ provider, surface }) => (
            <SettingRow key={`${provider} ${surface}`} title={toolName(provider)} description={withDevice(GAP_LABELS.get(surface) ?? humanize(surface), device)} />
          ))}
        </Card>
      )}
      {result.providers.length > 0 && (
        <Card title="Agents" label="Checked agents">
          {result.providers.map((p) => (
            <SettingRow
              key={p.name}
              className="items-center"
              title={toolName(p.name)}
              description={`${p.scanned} checked · ${p.skipped} skipped · ${p.unavailable} unavailable${p.truncated ? ` · ${p.truncated} shortened` : ""}`}
              control={<Badge tone={p.governed ? "ok" : "gray"} dot>{p.governed ? "Checked" : p.installed ? "Off" : "Not installed"}</Badge>}
            />
          ))}
        </Card>
      )}
      <TechnicalDetails items={technicalItems(result)} />
    </>
  );
}

/** With no report to show: Not Run, Running, Failed or Unavailable, each with its reason. */
function RunState({ scan, device }: { scan: ScanController; device: string }) {
  if (scan.status === "running") {
    return <Card label="Check status"><SettingRow title="Checking" description={`Checking agent settings on this ${device}.`} control={<Badge tone="brand">Running</Badge>} /></Card>;
  }
  if (scan.status === "error") {
    const unavailable = scan.failure === "unavailable";
    return (
      <Card label="Check status">
        <SettingRow
          title={unavailable ? "Check unavailable" : "Check failed"}
          description={unavailable ? "This version of Catalyst can’t run this check here. Update Catalyst, then try again." : "The check didn’t finish. Try again."}
          control={<Badge tone={unavailable ? "gray" : "err"}>{unavailable ? "Unavailable" : "Failed"}</Badge>}
        />
      </Card>
    );
  }
  return <Card label="Check status"><EmptyState title="No Security Check yet">{`Not run. Nothing has been checked on this ${device} yet.`}</EmptyState></Card>;
}

function Step({ done, busy, children }: { done: boolean; busy: boolean; children: string }) {
  return (
    <div className="flex min-h-6 items-center gap-2 text-sm text-secondary-foreground">
      <span className="grid size-5 place-items-center text-tint-success-foreground" aria-hidden="true">{done ? <Icon name="check" size={16} /> : busy ? <Spinner /> : null}</span>
      <span>{children}</span>
    </div>
  );
}

/** The scan's progress and its last report, without the action that starts it. */
function ScanResults() {
  const scan = useScanController();
  const device = useDevice();
  const busy = scan.status === "running";
  const checking = scan.activeStep === "evaluate" || scan.activeStep === "complete";
  return (
    <>
      <div role="status" aria-label="Check progress" aria-live="polite">
        {scan.status !== "idle" && scan.status !== "complete" && (
          <Stack gap="sm">
            {busy && <span className="sr-only">Running Security Check on this {device}</span>}
            <Step done={checking} busy={busy && !checking}>Finding files</Step>
            <Step done={false} busy={busy && checking}>Checking them</Step>
          </Stack>
        )}
      </div>
      <section aria-label="Results" aria-busy={busy} className="flex flex-col gap-4">
        <ErrorNote message={scan.error} />
        {scan.report && (
          <div data-tour="scan-report" className="flex flex-col gap-4">
            <Report result={scan.report} scan={scan} />
          </div>
        )}
        {!scan.report && <RunState scan={scan} device={device} />}
      </section>
    </>
  );
}

/** Scan This Mac (This PC), or Scan Again once there is a report; busy while a scan runs. */
export function ScanButton() {
  const scan = useScanController();
  const device = useDevice();
  const busy = scan.status === "running";
  return (
    <Button variant="primary" size="sm" disabled={busy} data-tour="scan-start" onClick={() => void scan.start()}>
      {busy && <Spinner />}
      {scan.report ? "Retry Security Check" : `Check this ${device}`}
    </Button>
  );
}

/** Protection → Scan: the scan's progress and report; its action sits in the window toolbar (ScanButton). */
export function ScanPane() {
  const scan = useScanController();
  const device = useDevice();
  return (
    <Page>
      {/* What the check covers, so it never reads as a full code or malware audit. */}
      <Note>{scopeLine(device)}</Note>
      <ScanResults />
      <Collapsible>
        <CollapsibleTrigger asChild>
          <Button variant="link" size="sm" className="self-start px-0">Advanced</Button>
        </CollapsibleTrigger>
        <CollapsibleContent>
          <Card><AdvancedScans scan={scan} device={device} /></Card>
        </CollapsibleContent>
      </Collapsible>
    </Page>
  );
}

/** The deeper checks: source code with local rule packs, and a second opinion from the checker model. */
function AdvancedScans({ scan, device }: { scan: ScanController; device: string }) {
  return (
    <>
      <SettingRow
        title="Deep Security Check"
        description={`Also checks your code for known risky patterns. This runs on your ${device}.`}
        control={<Button variant="secondary" size="sm" disabled={scan.status === "running"} onClick={() => void scan.start("deep")}>Run deep Security Check</Button>}
      />
      <SettingRow
        title="Model review"
        description="Sends up to eight short snippets per agent, with passwords and keys hidden, to your checker model for a second opinion. That model may run online."
        control={<Button variant="secondary" size="sm" disabled={scan.status === "running"} onClick={() => void scan.start("model")}>Check with model review</Button>}
      />
    </>
  );
}

/** Security Check's three areas, and the finding kinds each covers. Project source (a deep scan's) is in the report. */
const AREAS: { title: string; description: string; kinds: ScanFinding["kind"][] }[] = [
  { title: "Agent settings", description: "Permissions and automatic commands", kinds: ["hook-command"] },
  { title: "Instructions and skills", description: "Directions that could lead your agent off task", kinds: ["instruction", "skill"] },
  { title: "Connected tools", description: "Unexpected commands or requests for access", kinds: ["mcp-launch-command", "mcp-tool-definition"] },
];

/** An area's result, from the last report: never "Checked" for a run that did not finish or left items out. */
function areaResult(scan: ScanController, kinds: ScanFinding["kind"][]): { tone: Tone; label: string } {
  if (scan.status === "running") return { tone: "brand", label: "Checking" };
  const report = scan.report;
  if (!report) return { tone: "gray", label: scan.status === "error" ? "Not checked" : "Not run yet" };
  const found = report.findings.filter((f) => kinds.includes(f.kind)).length;
  if (found > 0) return { tone: "warn", label: `${found} to review` };
  const missed = report.incomplete_kinds;
  if (report.scope.coverage === "partial" && (!missed || missed.some((kind) => kinds.includes(kind)))) return { tone: "warn", label: "Partly checked" };
  if (report.summary.scanned === 0) return { tone: "gray", label: "Nothing to check" };
  return { tone: "ok", label: "Checked" };
}

/**
 * Protection's Security Check: Run again (Checking… while it runs), the three areas it reads with each
 * one's result, and what it reads. Findings follow; the full report and the deeper checks fold away.
 */
export function SecurityCheck() {
  const scan = useScanController();
  const device = useDevice();
  const busy = scan.status === "running";
  const report = scan.report;
  return (
    <>
      <Card title="Security Check" label="Security Check" right={
        <Button variant="secondary" size="sm" disabled={busy} data-tour="scan-start" onClick={() => void scan.start()}>
          {busy && <Spinner />}
          {busy ? "Checking…" : report ? "Retry Security Check" : "Run Security Check"}
        </Button>
      }>
        <div role="status" aria-live="polite" className="sr-only">{busy ? `Checking this ${device}` : ""}</div>
        {AREAS.map((area) => {
          const result = areaResult(scan, area.kinds);
          return <SettingRow key={area.title} className="items-center" title={area.title} description={area.description} control={<Badge tone={result.tone}>{result.label}</Badge>} />;
        })}
        <CardBody className="flex flex-col gap-2 pt-3">
          {scan.status === "error" && (
            <Note role="alert">{scan.failure === "unavailable" ? "This version of Catalyst can’t run this check here. Update Catalyst, then try again." : "The check didn’t finish. Try again."}</Note>
          )}
          {report?.scope.coverage === "partial" && <Note>Check incomplete: {gapSummary(report)}.</Note>}
          {report && <Note>Last checked <time dateTime={report.scanned_at}>{when(report.scanned_at)}</time>.</Note>}
          <Note>{scopeLine(device)}</Note>
        </CardBody>
      </Card>
      <ErrorNote message={scan.error} />
      {report && report.findings.length > 0 && <ScanFindings findings={report.findings} reviewed={scan.reviewedGroups} onReview={scan.markReviewed} />}
      <Collapsible>
        <CollapsibleTrigger asChild>
          <Button variant="link" size="sm" className="self-start px-0">{report ? "Full report and deeper checks" : "Deeper checks"}</Button>
        </CollapsibleTrigger>
        <CollapsibleContent className="flex flex-col gap-4">
          {report && <div data-tour="scan-report" className="flex flex-col gap-4"><Report result={report} scan={scan} findings={false} /></div>}
          <Card title="Deeper checks"><AdvancedScans scan={scan} device={device} /></Card>
        </CollapsibleContent>
      </Collapsible>
    </>
  );
}

/** The scan as a window of its own, for first-run setup: Back to Setup and the scan action in its toolbar, with live protection under the report. */
export default function Scan({ liveMonitor, onBack }: { liveMonitor?: LiveMonitorSummary; onBack?: () => void }) {
  const device = useDevice();
  return (
    <Window
      toolbar={
        <Toolbar title="Security Check" subtitle={scopeLine(device)}>
          {onBack && <Button size="sm" variant="secondary" onClick={onBack}>Back to setup</Button>}
          <ScanButton />
        </Toolbar>
      }
    >
      <Page>
        <ScanResults />
        {liveMonitor && <LiveMonitor summary={liveMonitor} />}
      </Page>
    </Window>
  );
}
