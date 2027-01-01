import { type Dispatch, type SetStateAction, useState } from "react";
import { useDocument, usePagedDocument } from "../app-context";
import { isActivity, isSessionList, type ActivityCounts, type ActivityGroup, type ReviewRule, type TodayEntry } from "../cli/types";
import { Pager } from "../ui/Pager";
import { Note, Page } from "../ui/layout";
import { Badge, Loading, PanelError, ToolLogo, clock, toolName, type Tone } from "../ui/parts";
import { firstLine } from "../ui/sections";
import { Toolbar, Window, useShell } from "../ui/window";
import ReviewToday from "./ReviewToday";
import ReviewWeek from "./ReviewWeek";
import { EmptyCard, EventRow, type FilterOption, ListCard, RowButton, Segmented } from "./activity-row";

type Since = "today" | "7d";
type RuleWindow = "7d" | "30d";
type ActivityTab = "checks" | "findings" | "rules";
/** The view shown and each view's filters. */
export interface ActivityViewState { tab: ActivityTab; since: Since; provider: string; ruleWindow: RuleWindow }
export const DEFAULT_ACTIVITY_VIEW: ActivityViewState = { tab: "checks", since: "today", provider: "", ruleWindow: "7d" };

/** Each view's periods, as far as its CLI read goes: goal checks cover today or seven days, findings
 *  are today's, and rule activity covers seven or thirty days. */
const PERIODS: FilterOption<Since>[] = [{ value: "today", label: "Today" }, { value: "7d", label: "Last 7 days" }];
const TODAY_ONLY: FilterOption<"today">[] = [{ value: "today", label: "Today" }];
const RULE_PERIODS: FilterOption<RuleWindow>[] = [{ value: "7d", label: "Last 7 days" }, { value: "30d", label: "Last 30 days" }];
const AGENTS: FilterOption<string>[] = [{ value: "", label: "All" }, ...["claude-code", "codex", "muse"].map((value) => ({ value, label: toolName(value) }))];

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
  if (causes.includes("drift") && rule) return { text: "Goal and chat rule check", goal: false };
  if (causes.includes("drift")) return { text: "Goal check", goal: false };
  if (rule) return { text: "Chat rule check", goal: false };
  if (causes.includes("intent_pending")) return { text: "Goal check pending", goal: false };
  if (causes.includes("self_ack")) return { text: "Agent acknowledged", goal: false };
  if (causes.includes("catalyst")) return { text: "Catalyst check", goal: false };
  return { text: "Chat check", goal: false };
}

/** What the check found, in the app's own words: Off Goal for drift. */
function causeOf(group: ActivityGroup): string {
  const causes = causesOf(group);
  const rule = causes.includes("constraint") || causes.includes("judged");
  if (causes.includes("drift") && rule) return "Off goal · Chat rule";
  if (causes.includes("drift")) return "Off goal";
  if (rule) return "Chat rule";
  if (causes.includes("intent_pending")) return "Goal pending";
  if (causes.includes("self_ack")) return "Acknowledged";
  return "Checked";
}

/** What a check ended with, as its one status: the strongest outcome it had. */
function statusOf(counts: ActivityCounts): { label: string; tone: Tone } {
  if (counts.blocked > 0) return { label: "Blocked", tone: "err" };
  if (counts.warned > 0) return { label: "Warned", tone: "warn" };
  if (counts.retried > 0) return { label: "Tried again", tone: "gray" };
  if (counts.resolved > 0) return { label: "Answered", tone: "ok" };
  return { label: "Checked", tone: "gray" };
}

/** The period in one line, each count named: the checks, then the outcomes that happened. */
function summaryOf(total: number, counts: ActivityCounts): string {
  const parts: [number, string][] = [[counts.blocked, "Blocked"], [counts.warned, "Warned"], [counts.resolved, "Answered by you"], [counts.retried, "Retried"]];
  return [`Passed ${total.toLocaleString()}`, ...parts.filter(([n]) => n > 0).map(([n, word]) => `${word} ${n.toLocaleString()}`)].join(" · ");
}

/** One goal check: the agent's mark, the goal, then project · agent · time · what the check found, its
 *  status, and View, which opens its session's Timeline when the CLI routes it to one. */
function CheckRow({ group, sessionGoal }: { group: ActivityGroup; sessionGoal?: string }) {
  const shell = useShell();
  const title = titleOf(group, sessionGoal);
  const route = group.route;
  const status = statusOf(group.outcome_counts);
  const open = route ? () => shell.openSession(route.session_ref, "timeline") : undefined;
  return (
    <EventRow
      onOpen={open}
      mark={<ToolLogo provider={group.provider} />}
      title={<span className="block truncate" title={title.text}>{title.goal ? <span data-user-content="">{title.text}</span> : title.text}</span>}
      meta={
        <span className="block truncate">
          <span data-user-content="">{group.project?.trim() || "Unknown project"}</span> · {toolName(group.provider)} · <time dateTime={group.last_at} className="tabular-nums">{clock(group.last_at)}</time> · {causeOf(group)}
        </span>
      }
      status={<Badge tone={status.tone}>{status.label}</Badge>}
      action={open && <RowButton label={`View ${title.text}`} onClick={open}>View</RowButton>}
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
      <PanelError title="Couldn’t load goal checks" message={activity.error} onRetry={activity.refresh} />
      {!document && !activity.error && <Loading label="Loading goal checks…" />}
      {document && document.page.total === 0 && (
        <EmptyCard title="No goal checks yet">Catalyst compares each chat’s actions with its goal. Results appear here.</EmptyCard>
      )}
      {document && document.page.total > 0 && (
        <ListCard title="Goal checks" summary={summaryOf(document.page.total, document.summary)}>
          {document.groups.map((group, index) => <CheckRow key={identity(group, index, document.groups)} group={group} sessionGoal={goalOf(group)} />)}
          {document.summary.history_gaps > 0 && <div className="border-t px-6 py-3"><Note>Some history for this period is missing because Catalyst was off for part of it.</Note></div>}
          {document.page.pages > 1 && (
            <div className="border-t px-6">
              <Pager page={document.page} onPage={activity.goTo} summary={false} />
            </div>
          )}
        </ListCard>
      )}
    </>
  );
}

/**
 * Activity: Goal checks (when agents left their goal or hit a session rule), Findings (the Security
 * Check and what was flagged in sessions today) and Rule activity (how each rule behaved), as underline
 * views under the toolbar. Period and Agent are segmented switches beside the title. Each view keeps its own filters and page while another is shown; the toolbar shows only
 * the current view's filters.
 */
export default function Activity({ view, onOpenFinding }: { /** The tab and filters, kept by the window while another page is shown; without it the page keeps its own. */ view?: [ActivityViewState, Dispatch<SetStateAction<ActivityViewState>>]; onOpenFinding: (entry: TodayEntry) => void }) {
  const shell = useShell();
  const own = useState(DEFAULT_ACTIVITY_VIEW);
  const [{ since, provider, ruleWindow, tab }, setView] = view ?? own;
  const change = (next: Partial<ActivityViewState>) => setView((current) => ({ ...current, ...next }));
  const [visited, setVisited] = useState<Set<ActivityTab>>(() => new Set([tab]));

  const chooseTab = (next: ActivityTab) => {
    change({ tab: next });
    setVisited((current) => current.has(next) ? current : new Set(current).add(next));
  };
  const openSafety = () => shell.openSettings("safety");
  // A rule opens its own Edit rule on Rules; a built-in check is set in Protection › Built-in checks.
  const openRule = (rule: ReviewRule) => (rule.kind === "safety" ? openSafety() : shell.openRule(rule.rule));
  const panel = (key: ActivityTab) => ({ role: "tabpanel", id: `activity-panel-${key}`, "aria-labelledby": `activity-tab-${key}`, hidden: tab !== key });

  return (
    <Window
      toolbar={
        <Toolbar title="Activity" page="activity" compactBelow={780} views={{ label: "Activity view", tabs: [["checks", "Goal checks"], ["findings", "Findings"], ["rules", "Rule activity"]], current: tab, onChange: chooseTab, idPrefix: "activity", tour: "activity-tabs" }}>
          {tab === "checks" && <Segmented label="Period" tour="activity-period" value={since} onChange={(next) => change({ since: next })} options={PERIODS} />}
          {tab === "findings" && <Segmented label="Period" tour="activity-period" value="today" onChange={() => undefined} options={TODAY_ONLY} />}
          {tab === "rules" && <Segmented label="Period" tour="activity-period" value={ruleWindow} onChange={(next) => change({ ruleWindow: next })} options={RULE_PERIODS} />}
          {tab === "checks" && <Segmented label="Agent" value={provider} onChange={(next) => change({ provider: next })} options={AGENTS} />}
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
            <ReviewToday onOpen={onOpenFinding} onOpenSafety={openSafety} onOpenScan={() => shell.navigate("protection")} onDecide={() => shell.navigate("attention")} showAlignment={false} embedded />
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
