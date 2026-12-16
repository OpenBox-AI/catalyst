import { useState } from "react";
import { cn } from "cn";
import { useDocument, usePagedDocument } from "../app-context";
import { isActivity, isSessionList, type ActivityCounts, type ActivityGroup, type ReviewRule, type TodayEntry } from "../cli/types";
import { Pager } from "../ui/Pager";
import { PopUp, type PopUpItem } from "../ui/controls";
import { Note, OPENS, Page, SettingRow, opens } from "../ui/layout";
import { Badge, Card, EmptyState, Loading, PanelError, ToolLogo, clock, toolName, type Tone } from "../ui/parts";
import { firstLine } from "../ui/sections";
import { Toolbar, Window, useShell } from "../ui/window";
import ReviewToday from "./ReviewToday";
import ReviewWeek from "./ReviewWeek";
import { AGENT_ITEMS } from "./Sessions";

type Since = "today" | "7d";
type RuleWindow = "7d" | "30d";
type ActivityTab = "checks" | "findings" | "rules";

const PERIODS: PopUpItem[] = [{ value: "today", label: "Today" }, { value: "7d", label: "Last 7 Days" }];
const RULE_PERIODS: PopUpItem[] = [{ value: "7d", label: "Last 7 Days" }, { value: "30d", label: "Last 30 Days" }];

function identityBase(group: ActivityGroup): string {
  const session = group.session_ref ?? `${group.provider}:${group.session_id}`;
  return `${session}:${group.provider}:${group.cause}:${group.goal_revision}`;
}

function identity(group: ActivityGroup, index: number, groups: ActivityGroup[]): string {
  const base = identityBase(group);
  const occurrence = groups.slice(0, index).filter((item) => identityBase(item) === base).length;
  return occurrence === 0 ? base : `${base}:${occurrence}`;
}

function causesOf(group: ActivityGroup): string[] {
  return group.cause.toLowerCase().split(",").map((cause) => cause.trim());
}

/** The session a check belongs to, when the CLI names one. */
const sessionOf = (group: ActivityGroup) => group.route?.session_ref ?? group.session_ref;

/** The goal recorded with the check, else its session's current goal (`sessionGoal`), each by its
 *  first line; for a check with neither, what kind of check it was. */
function titleOf(group: ActivityGroup, sessionGoal?: string): { text: string; goal: boolean } {
  const goal = firstLine(group.goal_text ?? "") || firstLine(sessionGoal ?? "");
  if (goal) return { text: goal, goal: true };
  const causes = causesOf(group);
  const rule = causes.includes("constraint") || causes.includes("judged");
  if (causes.includes("drift") && rule) return { text: "Goal and session rule check", goal: false };
  if (causes.includes("drift")) return { text: "Goal check", goal: false };
  if (rule) return { text: "Session rule check", goal: false };
  if (causes.includes("intent_pending")) return { text: "Intent check pending", goal: false };
  if (causes.includes("self_ack")) return { text: "Session acknowledgement", goal: false };
  return { text: "Session check", goal: false };
}

/** What the check found, in the app's own words: Off Goal for drift. */
function causeOf(group: ActivityGroup): string {
  const causes = causesOf(group);
  const rule = causes.includes("constraint") || causes.includes("judged");
  if (causes.includes("drift") && rule) return "Off Goal · Session rule";
  if (causes.includes("drift")) return "Off Goal";
  if (rule) return "Session rule";
  if (causes.includes("intent_pending")) return "Intent pending";
  if (causes.includes("self_ack")) return "Acknowledged";
  return "Checked";
}

/** A period's or a check's outcomes as badges, only the ones that happened. */
function Outcomes({ counts }: { counts: ActivityCounts }) {
  const parts: [number, string, Tone][] = [[counts.blocked, "Blocked", "err"], [counts.warned, "Warned", "warn"], [counts.resolved, "Resolved", "gray"], [counts.retried, "Retried", "gray"]];
  return parts.filter(([n]) => n > 0).map(([n, label, tone]) => <Badge key={label} tone={tone}>{n.toLocaleString()} {label}</Badge>);
}

/** One goal check: the agent's logo, the goal, the project and what the check found, its blocks and
 *  warnings, and the time. It opens its session's Timeline when the CLI routes it to one. */
function CheckRow({ group, sessionGoal }: { group: ActivityGroup; sessionGoal?: string }) {
  const shell = useShell();
  const title = titleOf(group, sessionGoal);
  const route = group.route;
  return (
    <SettingRow
      {...(route ? opens(() => shell.openSession(route.session_ref, "timeline")) : {})}
      className={cn("items-center", route && OPENS)}
      icon={<ToolLogo provider={group.provider} small />}
      title={
        <span className="block truncate font-normal" title={title.text}>
          {title.goal ? <span data-user-content="">{title.text}</span> : title.text}
          <span className="sr-only">{toolName(group.provider)}</span>
        </span>
      }
      description={<span className="block truncate"><span data-user-content="">{group.project?.trim() || "Unknown project"}</span> · {causeOf(group)}</span>}
      control={
        <>
          {group.outcome_counts.blocked > 0 && <Badge tone="err">{group.outcome_counts.blocked.toLocaleString()} Blocked</Badge>}
          {group.outcome_counts.warned > 0 && <Badge tone="warn">{group.outcome_counts.warned.toLocaleString()} Warned</Badge>}
          <time dateTime={group.last_at} className="w-16 text-right text-xs text-muted-foreground tabular-nums">{clock(group.last_at)}</time>
        </>
      }
    />
  );
}

/** Goal checks in the period, grouped by the CLI and paged by it, six groups a page. A check recorded
 *  without its goal is titled by its session's goal, read from every session only when one needs it. */
function ChecksPanel({ since, provider }: { since: Since; provider: string }) {
  const activity = usePagedDocument(["activity", "--since", since, ...(provider ? ["--provider", provider] : [])], isActivity, (document) => document.page);
  const document = activity.doc;
  const untitled = document?.groups.some((group) => !group.goal_text?.trim() && sessionOf(group)) ?? false;
  const sessions = useDocument(untitled ? ["session", "list", "--all"] : null, isSessionList);
  const goalOf = (group: ActivityGroup) => sessions.doc?.sessions.find((s) => s.session_ref === sessionOf(group))?.goal.text;
  return (
    <>
      <PanelError title="Couldn't load goal checks" message={activity.error} onRetry={activity.refresh} />
      {!document && !activity.error && <Loading label="Loading goal checks…" />}
      {document && (
        <Card title="Goal Checks" right={<span className="flex flex-wrap justify-end gap-2"><Outcomes counts={document.summary} /></span>}>
          {document.page.total === 0 && <EmptyState title={`No goal checks ${since === "today" ? "today" : "in the last 7 days"}`} />}
          {document.groups.map((group, index) => <CheckRow key={identity(group, index, document.groups)} group={group} sessionGoal={goalOf(group)} />)}
          {document.summary.history_gaps > 0 && <div className="border-t px-6 py-3"><Note>Some activity history is unavailable for this period.</Note></div>}
          {document.page.pages > 1 && (
            <div className="border-t px-6">
              <Pager page={document.page} onPage={activity.goTo} summary={false} />
            </div>
          )}
        </Card>
      )}
    </>
  );
}

/**
 * Activity: Goal Checks (when agents left their goal or hit a session rule), Findings (today's safety
 * checks and rule blocks) and Rule Activity (how each rule behaved), as underline views under the
 * toolbar. Each view keeps its own filters and page while another is shown; the toolbar shows only
 * the current view's filters.
 */
export default function Activity({ onOpenFinding }: { onOpenFinding: (entry: TodayEntry) => void }) {
  const shell = useShell();
  const [since, setSince] = useState<Since>("today");
  const [provider, setProvider] = useState("");
  const [ruleWindow, setRuleWindow] = useState<RuleWindow>("7d");
  const [tab, setTab] = useState<ActivityTab>("checks");
  const [visited, setVisited] = useState<Set<ActivityTab>>(() => new Set(["checks"]));

  const chooseTab = (next: ActivityTab) => {
    setTab(next);
    setVisited((current) => current.has(next) ? current : new Set(current).add(next));
  };
  const openSafety = () => shell.openSettings("safety");
  // A rule opens its own Edit Rule on Rules; a safety check is set in Settings → Safety Checks.
  const openRule = (rule: ReviewRule) => (rule.kind === "safety" ? openSafety() : shell.openRule(rule.rule));
  const panel = (key: ActivityTab) => ({ role: "tabpanel", id: `activity-panel-${key}`, "aria-labelledby": `activity-tab-${key}`, hidden: tab !== key });

  return (
    <Window
      toolbar={
        <Toolbar title="Activity" page="activity" views={{ label: "Activity view", tabs: [["checks", "Goal Checks"], ["findings", "Findings"], ["rules", "Rule Activity"]], current: tab, onChange: chooseTab, idPrefix: "activity", tour: "activity-tabs" }}>
          {tab === "checks" && <PopUp label="Period" tour="activity-period" value={since} onChange={(next) => setSince(next as Since)} items={PERIODS} />}
          {tab === "rules" && <PopUp label="Period" tour="activity-period" value={ruleWindow} onChange={(next) => setRuleWindow(next as RuleWindow)} items={RULE_PERIODS} />}
          {tab === "checks" && <PopUp label="Agent" value={provider || "all"} onChange={(next) => setProvider(next === "all" ? "" : next)} items={AGENT_ITEMS} />}
        </Toolbar>
      }
    >
      <Page>
        {visited.has("checks") && (
          <div {...panel("checks")} className="flex flex-col gap-4">
            <ChecksPanel since={since} provider={provider} />
          </div>
        )}
        {visited.has("findings") && (
          <div {...panel("findings")}>
            <ReviewToday onOpen={onOpenFinding} onOpenSafety={openSafety} showAlignment={false} embedded />
          </div>
        )}
        {visited.has("rules") && (
          <div {...panel("rules")}>
            <ReviewWeek since={ruleWindow} onOpen={openRule} showAlignment={false} embedded />
          </div>
        )}
      </Page>
    </Window>
  );
}
