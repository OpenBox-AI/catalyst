import { ScanFindings } from "./ScanFindings";
import { useDevice, useScanController } from "../app-context";
import { isScanProviderName, type ScanDoc, type ScanLocation, type ScanProviderName, type ScanSkip } from "../cli/scan";
import { hooksStateOf, type HooksState, type StatusDoc } from "../cli/types";
import { Callout } from "../ui/callout";
import { Button } from "../ui/controls";
import { TechnicalDetails } from "../ui/disclosure";
import { Icon } from "../ui/icons";
import { CardBody, metricRow, Page, SettingRow, Stack } from "../ui/layout";
import { Badge, Card, EmptyState, ErrorNote, Metric, Spinner, humanize, toolName, when } from "../ui/parts";
import { Toolbar, Window } from "../ui/window";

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
  error: "Protection issue",
  unknown: "Status unavailable",
};

/** Live protection beside a scan, for first-run setup, which has no Protection → Agents to show it. */
export function LiveMonitor({ summary }: { summary: LiveMonitorSummary }) {
  const healthTone = { ok: "ok", warn: "warn", error: "err", unknown: "gray" } as const;
  return (
    <Card title="Live monitor" label="Live monitor">
      <SettingRow title="Protection health" control={<Badge tone={healthTone[summary.health]}>{MONITOR_HEALTH[summary.health]}</Badge>} />
      {summary.providers.map((provider) => {
        let badge = <Badge tone={provider.governed ? "ok" : "gray"}>{provider.governed ? "Protected" : "Protection off"}</Badge>;
        if (provider.hooksState === "needs_migration") badge = <Badge tone="warn">Needs attention</Badge>;
        return <SettingRow key={provider.name} title={toolName(provider.name)} control={badge} />;
      })}
    </Card>
  );
}

const SKIP_LABELS: Record<ScanSkip["reason"], string> = {
  absent: "File missing",
  unsupported_surface: "Outside scan coverage",
  permission: "Read permission denied",
  malformed: "Invalid configuration",
  oversize: "File size limit reached",
  invalid_text: "Invalid text encoding",
  symlink: "Symbolic link skipped",
  special_file: "Special file skipped",
  vanished_or_raced: "File changed during scan",
  artifact_budget: "File limit reached",
  root_budget: "Project limit reached",
  entry_budget: "Folder entry limit reached",
  byte_budget: "Scan size limit reached",
  time_budget: "Scan time limit reached",
  evaluator_unavailable: "Check unavailable",
  stored_definition_unavailable: "Stored tool definition unavailable",
  read_failed: "Unable to read file",
  skill_deep_scan_unavailable: "Skill deep scan was incomplete",
  project_deep_scan_unavailable: "Project deep scan was incomplete",
};

const GAP_LABELS = new Map([
  ["claude_additional_instructions", "Additional Claude Code instructions"],
  ["claude_managed_drop_ins", "Claude Code managed drop-in files"],
  ["claude_managed_mdm_registry", "Claude Code managed device settings"],
  ["claude_managed_server_policy", "Claude Code managed server policy"],
  ["claude_managed_unsupported_os", "Claude Code managed settings for this OS"],
  ["claude_non_command_hook", "Claude Code non-command hook"],
  ["claude_unsupported_mcp_identity", "Unsupported Claude Code MCP identity"],
  ["codex_additional_hooks", "Additional Codex hooks"],
  ["codex_additional_instructions", "Additional Codex instructions"],
  ["codex_non_command_hook", "Codex non-command hook"],
  ["codex_unsupported_mcp_identity", "Unsupported Codex MCP identity"],
  ["muse_instructions", "Muse Code instructions"],
  ["muse_skills", "Muse Code skills"],
  ["muse_mcp", "Muse Code MCP configurations"],
  ["muse_unsupported_mcp_identity", "Unsupported Muse Code MCP identity"],
  ["muse_non_command_hook", "Muse Code non-command hook"],
  ["remote_mcp_identity", "Remote MCP identity"],
]);

const locationName = (l: ScanLocation) => `${l.label} · ${l.root_ordinal ? `Project ${l.root_ordinal} · ` : ""}${humanize(l.scope)}`;

function title(result: ScanDoc): string {
  const { summary } = result;
  if (summary.scanned === 0) {
    if (result.providers.some((p) => p.installed || p.governed)) return "Nothing to Scan";
    return result.providers.some((p) => p.evidence_unknown) ? "Agents Could Not Be Confirmed" : "No Agents Found";
  }
  if (result.outcome === "partial") return "Scan Finished with Gaps";
  return summary.findings === 0 ? "No Findings" : `${summary.findings} ${summary.findings === 1 ? "Finding" : "Findings"}`;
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

function Report({ result, stale, reviewed, onReview }: { result: ScanDoc; stale: boolean; reviewed: ReadonlySet<string>; onReview: (group: string) => void }) {
  const { summary } = result;
  const severity = summary.max_severity;
  const checkerLabels = {
    review_recommended: "Review recommended",
    no_additional_concern: "No additional concern",
    unavailable: "Checker unavailable",
    no_eligible_evidence: "No eligible evidence",
  } as const;
  return (
    <>
      {stale && <Callout tone="warn" title="This result is out of date" />}
      <Card
        title={title(result)}
        right={
          <span className="flex items-center gap-2">
            {severity && <Badge tone={severity === "critical" || severity === "high" ? "err" : severity === "medium" ? "warn" : "gray"}>{humanize(severity)}</Badge>}
            <time className="text-xs text-muted-foreground" dateTime={result.scanned_at}>{when(result.scanned_at)}</time>
          </span>
        }
      >
        <CardBody>
          <div className={metricRow(4)}>
            <Metric variant="inline" label="Scanned" value={summary.scanned} />
            <Metric variant="inline" label="Skipped" value={summary.skipped} />
            <Metric variant="inline" label="Shortened" value={summary.truncated} />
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
            <SettingRow key={advice.provider} title={toolName(advice.provider)} description={advice.reviewed ? `${advice.reviewed} finding ${advice.reviewed === 1 ? "excerpt" : "excerpts"} reviewed` : undefined} control={checkerLabels[advice.status]} />
          ))}
        </Card>
      )}
      <ScanFindings findings={result.findings} reviewed={reviewed} onReview={onReview} />
      {result.skips.length > 0 && (
        <Card title="Not Checked" label="Not Checked">
          {result.skips.map((skip, i) => (
            <SettingRow key={i} title={<>{skip.provider ? `${toolName(skip.provider)} · ` : ""}<span data-user-content>{locationName(skip)}</span></>} description={GAP_LABELS.get(skip.detail ?? "") ?? SKIP_LABELS[skip.reason]} />
          ))}
        </Card>
      )}
      {result.providers.length > 0 && (
        <Card title="Agents" label="Scanned agents">
          {result.providers.map((p) => (
            <SettingRow
              key={p.name}
              className="items-center"
              title={toolName(p.name)}
              description={`${p.scanned} scanned · ${p.skipped} skipped · ${p.unavailable} unavailable`}
              control={<Badge tone={p.governed ? "ok" : "gray"} dot>{p.governed ? "Protected" : p.installed ? "Off" : "Not Installed"}</Badge>}
            />
          ))}
        </Card>
      )}
      <TechnicalDetails items={technicalItems(result)} />
    </>
  );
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
      <div role="status" aria-label="Scan progress" aria-live="polite">
        {scan.status !== "idle" && scan.status !== "complete" && (
          <Stack gap="sm">
            {busy && <span className="sr-only">Scanning this {device}</span>}
            <Step done={checking} busy={busy && !checking}>Finding files</Step>
            <Step done={false} busy={busy && checking}>Checking them</Step>
          </Stack>
        )}
      </div>
      <section aria-label="Scan results" aria-busy={busy} className="flex flex-col gap-4">
        <ErrorNote message={scan.error} />
        {scan.report && (
          <div data-tour="scan-report" className="flex flex-col gap-4">
            <Report result={scan.report} stale={scan.stale} reviewed={scan.reviewedGroups} onReview={scan.markReviewed} />
          </div>
        )}
        {!scan.report && !scan.error && !busy && <Card><EmptyState title="No scan yet" /></Card>}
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
      {scan.report ? "Scan Again" : `Scan This ${device}`}
    </Button>
  );
}

/** Protection → Scan: the scan's progress and report; its action sits in the window toolbar (ScanButton). */
export function ScanPane() {
  const scan = useScanController();
  return (
    <Page>
      <Card>
        <SettingRow
          title="Deep scan"
          description="Check source code with your installed Semgrep and local rule packs."
          control={<Button variant="secondary" size="sm" disabled={scan.status === "running"} onClick={() => void scan.start("deep")}>Run Deep Scan</Button>}
        />
        <SettingRow
          title="Model review"
          description="Send up to eight redacted ATR finding excerpts per tool to its configured checker for a second opinion."
          control={<Button variant="secondary" size="sm" disabled={scan.status === "running"} onClick={() => void scan.start("model")}>Scan with Model Review</Button>}
        />
      </Card>
      <ScanResults />
    </Page>
  );
}

/** The scan as a window of its own, for first-run setup: Back to Setup and the scan action in its toolbar, with live protection under the report. */
export default function Scan({ liveMonitor, onBack }: { liveMonitor?: LiveMonitorSummary; onBack?: () => void }) {
  return (
    <Window
      toolbar={
        <Toolbar title="Scan">
          {onBack && <Button size="sm" variant="secondary" onClick={onBack}>Back to Setup</Button>}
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
