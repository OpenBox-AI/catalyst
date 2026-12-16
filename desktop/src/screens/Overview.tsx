import { useEffect, useState } from "react";
import { STATUS_SUMMARY_ARGS, useApp, useDocument } from "../app-context";
import { finopsRange, finopsRequest } from "../cli/finops-client";
import { isAttention, isSessionList, isStatus } from "../cli/types";
import { isCompilationModel } from "../rules/compilation";
import { Callout } from "../ui/callout";
import { Button } from "../ui/controls";
import { CardBody, OPENS, Page, SettingRow, metricRow, opens } from "../ui/layout";
import { Badge, Card, EmptyState, Loading, Metric, PanelError, ToolLogo, toolName } from "../ui/parts";
import { protectedProviders, toolState } from "../ui/sections";
import { SessionRow } from "../ui/session-row";
import { Toolbar, Window, useShell } from "../ui/window";
import { workCost } from "./FinopsUsage";
import { GettingStartedCard, type GettingStartedActions } from "./GettingStarted";
import { useGettingStarted } from "../getting-started";

/** A figure that is still loading, or has no value. */
const NONE = "—";

/** This week's estimated cost of coding work ("$12.40"), as FinOps totals it for the local week, and
 *  whether some of the week's usage has no price; null while it loads, and NONE when FinOps has
 *  nothing priced or can't be read. */
function useWeekCost(): { value: string; partial: boolean } | null {
  const { runCli } = useApp();
  const [cost, setCost] = useState<{ value: string; partial: boolean } | null>(null);
  useEffect(() => {
    let live = true;
    const timezone = Intl.DateTimeFormat().resolvedOptions().timeZone;
    finopsRequest(runCli, "summary", { ...finopsRange("week"), timezone, provider: "", work_type: "", project: "", model: "", group_by: "work_type", sort: "cost" })
      .then((summary) => {
        const text = workCost(summary.coding);
        if (live) setCost({ value: text.replace(/\s*\(partial\)/, "") || NONE, partial: text.includes("(partial)") });
      })
      .catch(() => { if (live) setCost({ value: NONE, partial: false }); });
    return () => { live = false; };
  }, [runCli]);
  return cost;
}

/** A failed read inside a card: the error, then the retry for that read only. */
function RetryBody({ title, message, onRetry }: { title: string; message: string | null; onRetry: () => void }) {
  return (
    <CardBody>
      <PanelError title={title} message={message} onRetry={onRetry} />
    </CardBody>
  );
}

/** What needs the developer now: Getting Started after setup, four figures, the decisions waiting, the
 *  latest sessions, and each agent's protection. Without `gettingStarted`, no Getting Started card. */
export default function Overview({ gettingStarted }: { gettingStarted?: GettingStartedActions } = {}) {
  const firstSteps = useGettingStarted();
  const shell = useShell();
  const status = useDocument(STATUS_SUMMARY_ARGS, isStatus);
  const attention = useDocument(["attention"], isAttention);
  const recent = useDocument(["session", "list"], isSessionList);
  const needsYou = useDocument(["session", "list", "--state", "needs-you"], isSessionList);
  const onTrack = useDocument(["session", "list", "--state", "on-track"], isSessionList);
  // The default model as the CLI resolves it (the read Rules shares); setup saves none.
  const model = useDocument(shell.connectCodingTools ? null : ["lms", "status"], isCompilationModel);
  const noDefaultModel = model.doc !== null && !model.doc.compilation.provider;
  const weekCost = useWeekCost();
  const s = status.doc;
  const needsYouTotal = needsYou.doc?.page.total;
  const onTrackTotal = onTrack.doc?.page.total;
  const active = needsYouTotal !== undefined && onTrackTotal !== undefined ? needsYouTotal + onTrackTotal : NONE;
  const waiting = attention.doc?.total_items ?? 0;
  const installed = s?.tools.filter((tool) => tool.installed) ?? [];

  return (
    <Window toolbar={<Toolbar title="Overview" page="overview" />}>
      <Page gap="lg">
        {gettingStarted && firstSteps.started && !firstSteps.dismissed && (
          <GettingStartedCard state={firstSteps} protectedAgents={protectedProviders(s)} sessions={recent.doc?.sessions ?? null} actions={gettingStarted} />
        )}
        <div className={metricRow(4)} data-tour={s ? "overview-metrics" : undefined}>
          <Metric label="Active sessions" value={active} />
          <Metric label="Blocked today" value={s ? s.counts.blocked_today.toLocaleString() : NONE} />
          <Metric label="Findings today" value={s ? s.counts.findings_today.toLocaleString() : NONE} />
          {/* "partial" moves to the label, so the figure stays on one line. */}
          <Metric label={weekCost?.partial ? "Cost this week, partial" : "Cost this week"} value={weekCost?.value ?? NONE} />
        </div>
        {waiting > 0 && (
          <Callout
            tone="warn"
            icon="bell"
            title={`${waiting.toLocaleString()} ${waiting === 1 ? "decision" : "decisions"} waiting`}
            action={<Button size="sm" variant="secondary" onClick={() => shell.navigate("attention")}>Show Decisions</Button>}
          />
        )}
        {noDefaultModel && (
          <Callout
            tone="warn"
            title="Choose a default model"
            action={<Button size="sm" variant="secondary" onClick={() => shell.openSettings("general")}>Choose…</Button>}
          >
            FinOps, Work Receipts and rule checks need one.
          </Callout>
        )}
        {attention.error && <PanelError title="Couldn't load decisions" message={attention.error} onRetry={attention.reload} />}
        <div className="grid grid-cols-[minmax(0,3fr)_minmax(0,2fr)] items-start gap-6 @max-window-medium:grid-cols-1">
          <Card title="Recent Sessions" tour="overview-sessions" right={<Button variant="link" size="sm" onClick={() => shell.navigate("sessions")}>Show All</Button>}>
            {!recent.doc && !recent.error && <CardBody><Loading label="Loading sessions…" lines={2} /></CardBody>}
            {recent.doc?.sessions.length === 0 && <EmptyState title="No sessions" />}
            {recent.doc?.sessions.slice(0, 5).map((entry) => (
              <SessionRow key={entry.session_ref} session={entry} onOpen={() => shell.openSession(entry.session_ref, "goal", entry)} />
            ))}
            {(recent.error || needsYou.error || onTrack.error) && (
              <RetryBody title="Couldn't load sessions" message={recent.error ?? needsYou.error ?? onTrack.error} onRetry={() => { recent.reload(); needsYou.reload(); onTrack.reload(); }} />
            )}
          </Card>
          <Card title="Protection" tour="overview-protection" right={<Button variant="link" size="sm" onClick={() => shell.navigate("protection")}>Show All</Button>}>
            {!s && !status.error && <CardBody><Loading label="Loading protection…" lines={2} /></CardBody>}
            {installed.map((tool) => {
              const state = toolState(tool, s?.protection_lifecycle);
              return (
                <SettingRow
                  key={tool.provider}
                  {...opens(() => shell.navigate("protection"))}
                  className={`items-center ${OPENS}`}
                  icon={<ToolLogo provider={tool.provider} small />}
                  title={<span className="block truncate">{toolName(tool.provider)}</span>}
                  control={<Badge tone={state.tone} dot>{state.label}</Badge>}
                />
              );
            })}
            {status.error && <RetryBody title="Couldn't load protection status" message={status.error} onRetry={status.reload} />}
          </Card>
        </div>
      </Page>
    </Window>
  );
}
