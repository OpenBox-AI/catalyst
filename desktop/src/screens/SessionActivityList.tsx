import { type ReactNode, useEffect, useRef, useState } from "react";
import { cn } from "cn";
import type { TimelineEntry, TimelineGoalCheck, TimelineHoldOutcome, TimelineItem, TimelineListDoc, TimelineMarker, TimelineOccurrence, TimelineStatus, TimelineTurnGroup } from "../cli/timeline-types";
import { timelineFilterNames, type TimelineFilters } from "../cli/types";
import { Button } from "../ui/controls";
import { Icon } from "../ui/icons";
import { RestoreDialog } from "./RestoreDialog";
import { Badge, clock, type Tone } from "../ui/parts";
import { OccurrenceList } from "./mark-wrong";
import { findingTrigger, TOOL_OUTPUT_FINDING, actionOf, actionVerbKind, type Agent, capitalised, type Decider, HoldOutcomeDetails, executionText, CapturedText, isAttention, isEdit, type Status, statusOf, summarise, foldLine, type TimelineAction, timeOf, verbOf } from "./timeline-actions";

/** What a row opens in the detail: the activity, and what the row already knows about it. */
export type TimelineSelection = { id: string; label: string; at: string; status: Status; review?: { flagged: number; reason?: string }; goalCheck?: TimelineGoalCheck };
/**
 * How the document was narrowed. `attention` and `search` are the CLI's Needs attention and search
 * reads; `filtered` is a read the CLI narrowed by `--kind`, `--verdict`, `--result`,
 * `--evidence-state` or `--source`, so every row it sent is shown as sent; `changes` is a read of tool
 * calls that shows only the files the agent changed; `decisions` is a read of the actions that one number of
 * the session's decision summary counts, and shows those alone.
 */
type Filter = "attention" | "search" | "filtered" | "changes" | "decisions" | null;
type Select = (selection: TimelineSelection, trigger: HTMLButtonElement) => void;
type Action = TimelineAction;

const ms = (ts: string) => Date.parse(ts);
const plural = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;

/** The short word a row's verdict reads as; the full wording is its title and the detail's. */
const SHORT: Record<TimelineStatus, string> = {
  halted: "Blocked", block_not_applied: "Unknown", conflicting: "Unknown", blocked: "Blocked", held: "Waiting for you",
  failed: "Failed", warning: "Warned", unknown: "Unknown", denied: "Blocked", snapshotted: "Allowed", not_checked: "Unknown", reminded: "Allowed", allowed: "Allowed", ok: "Allowed",
};
/** A row's verdict as a pill: allowed and succeeded in green, anything that needs a look in its tone, a
 *  check that could not decide in gray, nothing when unchecked. */
function Verdict({ action }: { action: Action }) {
  const { status, key } = action;
  const short = status === "ok" ? key && SHORT[key] : status?.short ?? (key && SHORT[key]);
  if (!status || !short) return null;
  const label = status === "ok" ? "Allowed by Catalyst and succeeded" : status.label;
  return <span title={label} className="shrink-0"><Badge tone={status === "ok" ? "ok" : status.tone}>{short}<span className="sr-only">, {label}</span></Badge></span>;
}

/** What a row says the agent did: "Ran", "Edited", "Read"; and, for an action stopped before it ran, what it tried. */
const VERBS: Record<string, [done: string, tried: string]> = {
  cmd: ["Ran", "Tried to run"], read: ["Read", "Tried to read"], edit: ["Edited", "Tried to edit"], search: ["Searched", "Tried to search"],
  web: ["Looked up", "Tried to look up"], agent: ["Ran a subagent", "Tried to run a subagent"], app: ["Updated its task list", "Tried to update its task list"],
};
/** What the agent asked to do, for a sentence: "run", "edit", "use Claude Browser · open". */
const ASKED: Record<string, string> = { cmd: "run", read: "read", edit: "edit", search: "search", web: "look up", agent: "run a subagent" };
export const askedTo = (action: Action) => ASKED[verbOf(action.tool).key] ?? `use ${action.label}`;
function verbFor(action: Action): string {
  const words = VERBS[verbOf(action.tool).key];
  const kind = actionVerbKind(action);
  if (kind === "called") return `Called ${action.label}`;
  const attempted = kind === "attempted";
  if (words) return attempted ? words[1] : words[0];
  return attempted ? `Tried to use ${action.label}` : action.label;
}

/** The tint and rule of a row that needs a look: its tone, so a block and a warning differ at a glance. */
const PROBLEM: Record<Tone, string> = {
  err: "border-l-badge-error-fg bg-badge-error-bg/50", warn: "border-l-badge-warning-fg bg-badge-warning-bg/50",
  brand: "border-l-badge-brand-fg bg-badge-brand-bg/50", ok: "border-l-badge-success-fg", gray: "border-l-border bg-muted/40",
};
/** Only a row that needs a look is tinted; an informational status keeps the row quiet. */
const toneOf = (status: Status): Tone | null => (isAttention(status) && status && status !== "ok" ? status.tone : null);

/** One line of the log: time, what it did, on what, and OpenBox's verdict. A design-system tertiary button, laid out as a grid. */
const ROW = "group flex h-auto w-full min-w-0 items-center justify-start gap-x-2.5 rounded-lg px-3 py-1.5 text-left font-normal whitespace-normal hover:bg-muted/60 hover:text-foreground dark:hover:bg-muted/60 focus-visible:outline-2 focus-visible:outline-ring";
const SELECTED = "bg-tint-brand hover:bg-tint-brand dark:hover:bg-tint-brand";
const TIME = "w-16 shrink-0 font-mono text-xs whitespace-nowrap text-muted-foreground tabular-nums";
const TARGET = "min-w-0 truncate font-mono text-xs text-muted-foreground";

function ActionLine({ action, selected, onSelect, nested }: { action: Action; selected: boolean; onSelect: Select; nested?: boolean }) {
  const tone = toneOf(action.status);
  return <Button variant="tertiary" aria-expanded={selected} onClick={(event) => onSelect(action, event.currentTarget)}
    className={cn(ROW, tone && cn("rounded-l-none border-l-3", PROBLEM[tone]), selected && SELECTED, nested && "py-1")}>
    <time dateTime={action.at} className={TIME}>{clock(action.at)}</time>
    <span className="w-4 shrink-0 text-muted-foreground"><Icon name={verbOf(action.tool).icon} size={15} /></span>
    <span className="flex min-w-0 flex-1 flex-col">
      <span className="flex min-w-0 items-baseline gap-2"><span className="shrink-0 font-medium">{verbFor(action)}</span><span data-slot="action-target" className={cn(TARGET, !action.target && "font-sans")}>{action.target || action.commandNotice}</span></span>
      {action.key === "not_checked" && <span className="text-xs text-muted-foreground">{action.allowed && "Allowed by Catalyst. "}{executionText[action.execution]}</span>}
      {action.checkReason && <span className="text-xs text-muted-foreground">{action.checkReason}</span>}
    </span>
    <Verdict action={action} />
  </Button>;
}

/** What the log has read of an action that needs a look: its recorded reason and its full input, the
 *  interruptions its checks issued (each can be marked wrong), or that the read is under way. */
export type ActionReason = { reason?: string; input?: string; commandNotice?: string; occurrences?: TimelineOccurrence[]; holdOutcome?: TimelineHoldOutcome } | "loading" | "failed";

/** Who decided, as a mark: its letter, in its colour, with its name for the legend. */
const MARKS: Record<Decider["mark"], { look: string; name: string }> = {
  S: { look: "bg-badge-brand-fg", name: "Catalyst safety check" },
  R: { look: "bg-badge-success-fg", name: "This chat’s rules and goal" },
  O: { look: "bg-foreground", name: "Your organization’s rules" },
  P: { look: "bg-badge-warning-fg", name: "Approval" },
  W: { look: "bg-badge-warning-fg", name: "Catalyst (warn only)" },
  A: { look: "bg-muted-foreground", name: "The agent itself" },
  C: { look: "bg-muted-foreground", name: "The command failed" },
};
function Mark({ mark }: { mark: Decider["mark"] }) {
  return <span aria-hidden="true" className={cn("inline-flex size-4.5 shrink-0 items-center justify-center rounded text-xs font-bold text-background", MARKS[mark].look)}>{mark}</span>;
}
/** Who decided, in a sentence, for the opened row. */
function decidedBy(decider: Decider | undefined, agent: Agent): string {
  switch (decider?.mark) {
    case "S": return "Catalyst's built-in safety checks.";
    case "R": return decider.who === "Your rules and goal" ? "Your rules and goal checks." : "This chat’s rules and goal.";
    case "O": return decider.who === "Your organization’s rules" ? "Your organization’s rules." : "Catalyst.";
    case "P": return "An approval decision.";
    case "W": return "Catalyst, in warn-only mode.";
    case "A": return `${capitalised(agent.product)} refused it itself. Catalyst didn’t stop it.`;
    case "C": return "The command ran and returned an error. Catalyst didn’t stop it.";
    default: return "Catalyst.";
  }
}
const FIELD = "w-28 shrink-0 pt-0.5 text-xs font-semibold tracking-wide text-muted-foreground uppercase";

/**
 * A row that needs a look, as 6.3 draws it: what happened, who decided it and why, on one line; what it
 * tried below it. It opens in place to the whole story and where to change what
 * decided it. Its reason is recorded with the action, so it is asked for (`onWanted`) once the row comes
 * into view or is opened; until then the row says its status.
 */
function ProblemLine({ action, agent, reason, onWanted, onMarkedWrong, selected, onSelect, onOpenGoal, onOpenSafety }: {
  action: Action; agent: Agent; reason?: ActionReason; onWanted?: (id: string) => void; onMarkedWrong?: (activityId: string, occurrenceId: string) => void; selected: boolean; onSelect: Select; onOpenGoal?: () => void; onOpenSafety?: () => void;
}) {
  const [open, setOpen] = useState(false);
  // Which of the call's snapshots the restore dialog is open for.
  const [restoring, setRestoring] = useState<number | null>(null);
  const box = useRef<HTMLDivElement>(null);
  const row = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    const element = box.current;
    if (reason !== undefined || !onWanted || !element || typeof IntersectionObserver === "undefined") return;
    const observer = new IntersectionObserver(([entry]) => { if (entry?.isIntersecting) { observer.disconnect(); onWanted(action.id); } });
    observer.observe(element);
    return () => observer.disconnect();
  }, [reason, onWanted, action.id]);
  const tone = toneOf(action.status) ?? "gray";
  // Every work tree the call saved, the first first: each is restored on its own.
  const saved = action.snapshot ? [action.snapshot, ...(action.moreSnapshots ?? [])] : [];
  const label = action.status && action.status !== "ok" ? action.status.label : "";
  const hold = action.holdOutcome;
  const read = typeof reason === "object" ? reason : undefined;
  const outputFinding = action.findings?.find((finding) => finding.tool_output);
  const triggers = action.findings?.map(findingTrigger).join(", ");
  const why = outputFinding ? `Found in what the agent got back · ${findingTrigger(outputFinding)}`
    : read?.reason?.trim() || action.checkReason || triggers || (action.snapshotPartial ? "Some of this call was not saved" : "");
  const shell = verbOf(action.tool).key === "cmd";
  const missingTarget = read?.commandNotice || action.commandNotice || (shell ? "Open full detail to view the command." : "Original tool input unavailable.");
  const input = read?.input || action.inputPreview;

  const change = action.decider?.change === "safety" ? onOpenSafety && { label: "Change safety checks", go: onOpenSafety }
    : action.decider?.change === "goal" ? onOpenGoal && { label: "View goal & rules", go: onOpenGoal } : undefined;
  return <div ref={box} data-slot="problem" className={cn("my-0.5 flex min-w-0 flex-col rounded-lg rounded-l-none border-l-3", PROBLEM[tone], selected && SELECTED)}>
    <Button ref={row} variant="tertiary" aria-expanded={open} onClick={() => { if (!open && reason === undefined) onWanted?.(action.id); setOpen(!open); }}
      className={cn(ROW, "flex-col items-stretch gap-y-0.5 hover:bg-transparent dark:hover:bg-transparent")}>
      <span className="flex min-w-0 items-center gap-2.5">
        <time dateTime={action.at} className={TIME}>{clock(action.at)}</time>
        <span className="w-4 shrink-0"><Icon name="next" size={14} className={cn("size-3.5 text-muted-foreground transition-transform", open && "rotate-90")} /></span>
        <Verdict action={action} />
        {action.decider && <span data-slot="decider" className="flex shrink-0 items-center gap-1.5 text-xs font-semibold text-foreground"><Mark mark={action.decider.mark} />{action.decider.who}</span>}
        <span data-slot="why" title={why || undefined} className="min-w-0 flex-1 truncate text-sm">{why}</span>
      </span>
      <span className="flex min-w-0 items-baseline gap-2 pl-28 text-xs text-muted-foreground">
        <span className="shrink-0 font-medium text-foreground">{verbFor(action)}</span>
        <span data-slot="action-target" className={cn("min-w-0 truncate", action.target && "font-mono")}>{action.target || (shell ? missingTarget : "")}</span>
      </span>
    </Button>
    {open && <div data-slot="problem-story" className="mx-3 mb-2.5 ml-28 flex min-w-0 flex-col gap-2 rounded-lg border bg-card p-3 text-sm">
      <div className="flex min-w-0 gap-3"><span className={FIELD}>{hold ? "Held by" : "Decided by"}</span><span className="min-w-0">{decidedBy(action.decider, agent)}</span></div>
      <div className="flex min-w-0 gap-3"><span className={FIELD}>{hold ? "Why held" : "Reason"}</span><span className="min-w-0 wrap-anywhere">{reason === "loading" ? "Reading…" : read?.reason?.trim() || action.checkReason || triggers || (reason === "failed" ? "The activity details could not be read." : "No reason was recorded for this one.")}</span></div>
      {reason === "failed" && onWanted && <Button variant="link" size="sm" className="self-start" onClick={() => onWanted(action.id)}>Retry details</Button>}
      {outputFinding && <div className="flex min-w-0 gap-3"><span className={FIELD}>Timing</span><span>{TOOL_OUTPUT_FINDING}</span></div>}
      <div className="flex min-w-0 gap-3"><span className={FIELD}>What it tried</span><div className="flex min-w-0 flex-1 flex-col gap-1">{input ? <CapturedText value={input} tool={action.tool} slot="action-target" className="max-h-40 min-w-0 overflow-y-auto rounded-md bg-muted px-2.5 py-2 font-mono text-xs whitespace-pre-wrap wrap-anywhere" /> : <span className="text-muted-foreground">{missingTarget}</span>}</div></div>
      {action.snapshot && <div data-slot="snapshot" className="flex min-w-0 gap-3"><span className={FIELD}>Undo it</span><span className="flex min-w-0 flex-col items-start gap-2">
        {action.snapshotPartial && <span data-slot="snapshot-partial" className="font-medium text-tint-warning-foreground">Some of this call was not saved. Restoring puts back only what Catalyst did save.</span>}
        <span>Catalyst saved a copy of {plural(saved.reduce((n, s) => n + s.files, 0), "file")} before this ran. Restore puts them back, but skips any file that has changed since unless you choose to replace it.</span>
        <span className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
          {saved.map((s, i) => <span key={s.id} className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
            <Button variant="secondary" size="sm" onClick={() => setRestoring(i)}>{saved.length > 1 ? `Restore files… (${i + 1} of ${saved.length})` : "Restore files…"}</Button>
          </span>)}
        </span>
      </span></div>}
      {restoring !== null && saved[restoring] && <RestoreDialog snapshot={saved[restoring]} part={saved.length > 1 ? `${restoring + 1} of ${saved.length}` : undefined} onClose={() => setRestoring(null)} />}
      {hold ? <HoldOutcomeDetails outcome={read?.holdOutcome ?? hold} loading={reason === "loading"} /> :
        <div className="flex min-w-0 gap-3"><span className={FIELD}>What happened</span><span className="min-w-0">{label}. {executionText[action.execution]}</span></div>}
      {read?.occurrences?.length ? <div data-slot="problem-occurrences" className="flex min-w-0 gap-3"><span className={FIELD}>Was it wrong?</span><OccurrenceList occurrences={read.occurrences} onMarked={(id) => onMarkedWrong?.(action.id, id)} /></div> : null}
      <div className="flex flex-wrap gap-4 pl-31">
        {change && <Button variant="link" size="sm" className="h-auto px-0" onClick={change.go}>{change.label}</Button>}
        <Button variant="link" size="sm" className="h-auto px-0" onClick={() => row.current && onSelect(action, row.current)}>Open full detail</Button>
      </div>
    </div>}
  </div>;
}

/** The files or commands a folded run touched, named briefly: "client.go, retry.go +4". */
function runTargets(actions: Action[]): string {
  if (!actions.every((a) => ["read", "edit"].includes(verbOf(a.tool).key))) return "";
  const names = [...new Set(actions.flatMap((a) => a.files ?? [a.target]).map((file) => file.split("/").at(-1) ?? file).filter(Boolean))];
  return names.length > 2 ? `${names.slice(0, 2).join(", ")} +${names.length - 2}` : names.join(", ");
}

/** Routine actions between two that need a look, folded into one line until opened. */
function RunLine({ actions, selected, onSelect }: { actions: Action[]; selected: string | null; onSelect: Select }) {
  const [open, setOpen] = useState(false);
  const first = actions[0]!;
  const allOk = actions.every((a) => a.status === "ok");
  // Checks that could not decide are counted, quietly, so the run says some were not checked.
  const notChecked = actions.filter((a) => a.key === "not_checked").length;
  return <div className="flex min-w-0 flex-col">
    <Button variant="tertiary" aria-expanded={open} onClick={() => setOpen(!open)} className={ROW}>
      <time dateTime={first.at} className={TIME}>{clock(first.at)}</time>
      <span className="w-4 shrink-0"><Icon name="next" size={14} className={cn("size-3.5 text-muted-foreground transition-transform", open && "rotate-90")} /></span>
      <span className="flex min-w-0 flex-1 items-baseline gap-2"><span className="min-w-0 truncate font-medium" title={summarise(actions)}>{foldLine(actions)}</span>{runTargets(actions) && <span data-slot="action-target" className={TARGET}>{runTargets(actions)}</span>}</span>
      {notChecked > 0 && <span className="shrink-0"><Badge tone="gray">{notChecked} with an inconclusive check</Badge></span>}
      {allOk && <span className="shrink-0"><Badge tone="ok">Allowed</Badge></span>}
    </Button>
    {open && <div className="ml-6 flex min-w-0 flex-col border-l pl-1">
      {actions.map((a) => <ActionLine key={a.id} action={a} nested selected={selected === a.id} onSelect={onSelect} />)}
    </div>}
  </div>;
}

const REVIEW_REASONS: Record<string, (agent: Agent) => string> = {
  pending_question: () => "a question to you was still open",
  pending_ask: () => "an approval request was still open",
  stop_hook_active: (agent) => `${agent.name} was already finishing after an earlier stop`,
  state_error: () => "Catalyst couldn’t tell whether it had been reviewed",
};
export const reviewReason = (reason: string, agent: Agent) => REVIEW_REASONS[reason]?.(agent) ?? reason.replaceAll("_", " ");

/** OpenBox's own moments in a turn, as lines of the log that need a look: it stopped the turn, or could not review it. */
function NoteLine({ at, icon, title, detail, badge, tone, selection, selected, onSelect }: {
  at: string; icon: "shield"; title: string; detail?: string; badge: string; tone: Tone; selection?: TimelineSelection; selected?: boolean; onSelect: Select;
}) {
  const body = <>
    <time dateTime={at} className={TIME}>{clock(at)}</time>
    <span className="w-4 shrink-0 text-muted-foreground"><Icon name={icon} size={15} /></span>
    <span className="flex min-w-0 flex-1 flex-col"><span className="font-medium">{title}</span>{detail && <span title={detail} className="mt-0.5 line-clamp-2 text-xs text-muted-foreground">{detail}</span>}</span>
    <span className="shrink-0"><Badge tone={tone}>{badge}</Badge></span>
  </>;
  const look = cn(ROW, "rounded-l-none border-l-3", PROBLEM[tone]);
  return selection
    ? <Button variant="tertiary" aria-expanded={selected} onClick={(event) => onSelect(selection, event.currentTarget)} className={cn(look, selected && SELECTED)}>{body}</Button>
    : <div role="note" className={cn(look, "hover:bg-transparent")}>{body}</div>;
}

const UNSHOWN: Partial<Record<TimelineTurnGroup["prompt"]["state"], string>> = {
  withheld: "Prompt not shown", capture_disabled: "Prompt capture is off", injected: "A background task continued the chat", not_recorded: "Your prompt stays in the cloud chat", none: "Activity without a prompt",
};
/** What the developer typed, on one line: a slash command with its arguments, the prompt, or why it isn't shown. */
function promptText(group: TimelineTurnGroup): { text: string; typed: boolean } {
  const { prompt } = group;
  if (prompt.state === "captured" && prompt.command) return { text: `/${prompt.command}${prompt.args ? ` ${prompt.args.replace(/^"|"$/g, "")}` : ""}`, typed: true };
  if (prompt.state === "captured" && prompt.text) return { text: prompt.text.replace(/\s+/g, " ").trim(), typed: true };
  return { text: UNSHOWN[prompt.state] ?? UNSHOWN.injected!, typed: false };
}

function turnMeta(group: TimelineTurnGroup): string {
  const { actions, blocked, failed, denied, stops } = group.summary;
  return [plural(actions, "action"), blocked && `${blocked} blocked`, failed && `${failed} failed`, denied && `${denied} denied`, stops && `${stops} Catalyst ${stops === 1 ? "stop" : "stops"}`].filter(Boolean).join(" · ");
}

/** Where a turn starts, and its node in the tree: its time, the prompt on one line (the whole prompt on
 *  hover) and its counts, with a dot when something in it needs a look. It opens and closes the turn; a
 *  cut prompt has Full Prompt, which opens the prompt's own activity. */
function TurnDivider({ group, at, open, flagged, onToggle, onSelect }: { group: TimelineTurnGroup; at?: string; open: boolean; flagged: boolean; onToggle: () => void; onSelect: Select }) {
  const { text, typed } = promptText(group);
  const id = group.prompt.activity_id;
  return <div data-slot="turn" className="flex min-w-0 items-center gap-2">
    <Button variant="tertiary" aria-expanded={open} title={text} onClick={onToggle} className={cn(ROW, "flex-1")}>
      {at ? <time dateTime={at} className={TIME}>{clock(at)}</time> : <span className="w-16 shrink-0" />}
      <span className="w-4 shrink-0"><Icon name="next" size={14} className={cn("size-3.5 text-muted-foreground transition-transform", open && "rotate-90")} /></span>
      <span data-slot="prompt" className={cn("min-w-0 truncate text-sm", typed ? "font-semibold text-foreground" : "text-muted-foreground")}>{typed ? <>You: {text}</> : text}</span>
      {flagged && <span aria-label="Something in this turn needs a look" className="size-1.5 shrink-0 rounded-full bg-badge-warning-fg" />}
      <span className="ml-auto shrink-0 pl-2 text-xs whitespace-nowrap text-muted-foreground tabular-nums">{turnMeta(group)}</span>
    </Button>
    {typed && group.prompt.truncated && id && at && <Button variant="link" size="sm" className="h-auto shrink-0 px-2 text-xs" onClick={(event) => onSelect({ id, label: "Your prompt", at, status: null }, event.currentTarget)}>Full prompt</Button>}
  </div>;
}

function markerText(marker: TimelineMarker, agent: Agent): { text: ReactNode; detail?: string } {
  const file = <span className="font-mono text-xs">{marker.file}</span>;
  switch (marker.kind) {
    case "resume": return { text: <>Session resumed{marker.title ? <> · <q>{marker.title}</q></> : null}</> };
    case "clear": return { text: "Context cleared", detail: `${capitalised(agent.name)} started over without the earlier conversation.` };
    case "compact": return { text: "Earlier conversation summarized", detail: `Earlier turns were summarized, so ${agent.name} may have lost some details.` };
    case "settings": return { text: <>Settings change · {file}</> };
    case "instructions": return { text: <>Loaded instructions · {file}</>, detail: `${capitalised(agent.name)} read this file during the chat.` };
  }
}

type MarkerItem = TimelineItem & { marker: TimelineMarker };
function hasMarker(item: TimelineItem): item is MarkerItem { return !!item.marker; }

/** A session-level moment, drawn as a divider at its time, with its status badge when it has one. */
function SessionMarker({ item, agent }: { item: MarkerItem; agent: Agent }) {
  const at = timeOf(item);
  const { text, detail } = markerText(item.marker, agent);
  const status = statusOf(item.status, agent);
  return <div role="separator" className="flex min-w-0 items-center gap-3 px-3 py-2.5 text-xs text-muted-foreground">
    <span className="h-px flex-1 bg-border" aria-hidden="true" />
    <span className="flex min-w-0 flex-wrap items-baseline justify-center gap-x-2 gap-y-0.5 text-center">
      <time dateTime={at} className="font-mono tabular-nums">{clock(at)}</time>
      <span className="font-medium text-foreground">{text}</span>
      {detail && <span>{detail}</span>}
      {status && status !== "ok" && <Badge tone={status.tone}>{status.label}</Badge>}
    </span>
    <span className="h-px flex-1 bg-border" aria-hidden="true" />
  </div>;
}

type Line =
  | { kind: "turn"; key: string; group: TimelineTurnGroup; at?: string }
  | { kind: "marker"; key: string; item: MarkerItem }
  | { kind: "action"; key: string; action: Action }
  | { kind: "run"; key: string; actions: Action[] }
  | { kind: "stop"; key: string; entry: Extract<TimelineEntry, { kind: "stop" }> }
  | { kind: "review"; key: string; entry: Extract<TimelineEntry, { kind: "could_not_review" }> };
type View = { agent: Agent; projectRoot?: string; filter: Filter; filters: TimelineFilters; query: string };

/**
 * A stop or a skipped review as the CLI files it when filtering: OpenBox's own end-of-turn `review`
 * record, source `openbox`, whose `review` decision the decision filter counts as `unknown`
 * (`internal/adapters/common/hookflow/review.go`, `verdictFilter` in `internal/timeline/query.go`). A
 * turn's entries cover the whole turn under any filter, so the log decides from these facts which ones the
 * filters matched; a filter on result or evidence state, which they never carry, hides them.
 */
const REVIEW_RECORD: TimelineFilters = { kind: "review", verdict: "unknown", source: "openbox" };
const reviewMatches = (filters: TimelineFilters) => timelineFilterNames.every((name) => !filters[name] || filters[name] === REVIEW_RECORD[name]);

const matches = (text: string | undefined, query: string) => !!text && text.toLowerCase().includes(query);
const promptMatches = (group: TimelineTurnGroup, query: string) => [group.prompt.text, group.prompt.command, group.prompt.args, group.goal].some((text) => matches(text, query));

/** One turn's lines in time order: its actions (routine ones folded between those that need a look) and
 *  OpenBox's stops and skipped reviews. Narrowed, every row the CLI sent shows on its own, unfolded; Needs
 *  attention keeps only what needs a look, and Changed files only the files the agent changed. */
function turnLines(group: TimelineTurnGroup, actions: Action[], view: View): Line[] {
  const notes = group.entries.filter((e): e is Extract<TimelineEntry, { kind: "stop" | "could_not_review" }> => e.kind === "stop" || e.kind === "could_not_review")
    // While a turn's older actions are still loading, only what falls from its first loaded action on.
    .filter((e) => !(group.continued_before && actions[0] && ms(e.at) < ms(actions[0].at)) && !(group.continued_after && actions.at(-1) && ms(e.at) > ms(actions.at(-1)!.at)));
  const shown = view.filter === "changes" ? actions.filter((a) => isEdit(a.tool)) : view.filter === "attention" ? actions.filter((a) => isAttention(a.status)) : actions;
  const stream = [
    ...shown.map((action) => ({ at: action.at, order: 0, action, note: undefined })),
    // OpenBox's own moments: in the full and Needs attention views, and under filters only when they matched.
    ...(view.filter === null || view.filter === "attention" || (view.filter === "filtered" && reviewMatches(view.filters)) ? notes : []).map((note) => ({ at: note.at, order: 1, action: undefined, note })),
  ].sort((a, b) => ms(a.at) - ms(b.at) || a.order - b.order);
  const lines: Line[] = [];
  const fold = view.filter === null;
  for (const { action, note } of stream) {
    if (note) {
      lines.push(note.kind === "stop" ? { kind: "stop", key: note.activity_id, entry: note } : { kind: "review", key: note.activity_id, entry: note });
    } else if (action) {
      const last = lines.at(-1);
      if (!fold || isAttention(action.status) || action.key === "allowed" || action.key === "reminded") {
        lines.push({ kind: "action", key: action.id, action });
      } else if (last?.kind === "run") last.actions.push(action);
      else lines.push({ kind: "run", key: action.id, actions: [action] });
    }
  }
  // A run of one is a plain row.
  return lines.map((line) => (line.kind === "run" && line.actions.length === 1 ? { kind: "action", key: line.key, action: line.actions[0]! } : line));
}

/** Everything the view shows, in order: turn dividers with their lines, and session markers. A narrowed
 *  view shows a turn only when it has a line, or, searched, when its prompt matches; and a marker only
 *  when it needs attention, except under filters, which show what the CLI sent. */
function planOf(document: TimelineListDoc, view: View): Line[] {
  const items = new Map(document.items.map((item) => [item.activity_id, item]));
  let lastMarker = "";
  const markerShown = (item: MarkerItem) => {
    const same = `${item.marker.kind}:${item.marker.file ?? ""}:${item.marker.title ?? ""}:${item.status ?? ""}`;
    const repeat = same === lastMarker;
    lastMarker = same;
    return !repeat && markerVisible(item);
  };
  const markerVisible = (item: MarkerItem) => view.filter === null || view.filter === "filtered" || (view.filter !== "changes" && isAttention(statusOf(item.status, view.agent)));
  return document.groups.flatMap((group, index): Line[] => {
    const all = group.activity_ids.map((id) => items.get(id)).filter((item): item is TimelineItem => !!item);
    // Work between two moments separates them: the same moment after it shows again.
    if (all.some((item) => !item.marker)) lastMarker = "";
    const markers = all.filter(hasMarker).filter(markerShown).map((item): Line => ({ kind: "marker", key: item.activity_id, item }));
    if (group.kind !== "turn") return markers;
    const actions = all.filter((item) => !item.marker).map((item) => actionOf(item, view.agent, view.projectRoot)).sort((a, b) => ms(a.at) - ms(b.at));
    const lines = turnLines(group, actions, view);
    // Searched, a turn shows when its prompt or the agent's words in it matched; the words stay in the detail.
    const proseMatches = group.entries.some((e) => (e.kind === "message" || e.kind === "reply") && matches(e.text, view.query));
    // Filters show every turn the CLI sent: it picked a turn with no row of its own for its prompt, say.
    const visible = view.filter === null || view.filter === "filtered" || lines.length > 0 || (view.filter === "search" && (promptMatches(group, view.query) || proseMatches));
    if (!visible) return markers;
    const at = [...actions.map((a) => a.at), ...group.entries.map((e) => e.at)].sort((a, b) => ms(a) - ms(b))[0];
    // Keyed by its newest action, which an older page loading above never changes, so its folds stay open.
    const key = `turn:${group.thread_id ?? ""}:${group.turn_id ?? ""}:${group.activity_ids.at(-1) ?? index}`;
    return [...(group.continued_before ? [] : [{ kind: "turn" as const, key, group, ...(at && { at }) }]), ...lines.map((line) => ({ ...line, key: `${key}:${line.key}` })), ...markers];
  });
}

/** The newest action of the session, when OpenBox held it for the developer's approval: it may still be
 *  waiting, so the timeline pins it above the log. */
export function heldAction(document: TimelineListDoc, agent: Agent, projectRoot?: string): Action | null {
  const newest = document.items.filter((item) => !item.marker).sort((a, b) => ms(timeOf(b)) - ms(timeOf(a)))[0];
  return newest?.status === "held" && !newest.hold_outcome ? actionOf(newest, agent, projectRoot) : null;
}

/** The counts the timeline's filter shows, from a full read: actions, what needs a look, blocked, failed, and files changed. */
export function countsOf(document: TimelineListDoc, agent: Agent, projectRoot?: string) {
  const counts = { all: 0, attention: 0, blocked: 0, failed: 0, changes: 0 };
  const files = new Set<string>();
  for (const group of document.groups) {
    if (group.kind !== "turn") continue;
    counts.all += group.summary.actions;
    counts.blocked += group.summary.blocked;
    counts.failed += group.summary.failed;
    counts.attention += group.entries.filter((e) => e.kind === "stop" || e.kind === "could_not_review").length;
  }
  for (const item of document.items) {
    if (item.marker) continue;
    const action = actionOf(item, agent, projectRoot);
    if (isAttention(action.status)) counts.attention += 1;
    if (!isEdit(action.tool)) continue;
    // A patch whose saved input names no file still changed one.
    for (const file of action.files ? (action.files.length ? action.files : [`unnamed ${action.id}`]) : [action.target]) if (file) files.add(file);
  }
  counts.changes = files.size;
  return counts;
}

/** A turn and the lines under it, or a session moment between turns. */
type Node = { kind: "turn"; key: string; head?: Extract<Line, { kind: "turn" }>; lines: Line[] } | { kind: "marker"; key: string; line: Extract<Line, { kind: "marker" }> };
function nodesOf(plan: Line[]): Node[] {
  const nodes: Node[] = [];
  for (const line of plan) {
    if (line.kind === "marker") { nodes.push({ kind: "marker", key: line.key, line }); continue; }
    if (line.kind === "turn") { nodes.push({ kind: "turn", key: line.key, head: line, lines: [] }); continue; }
    const last = nodes.at(-1);
    // A turn whose start is still loading has no divider yet: its lines are a node of their own.
    if (last?.kind === "turn") last.lines.push(line);
    else nodes.push({ kind: "turn", key: `${line.key}:start`, lines: [line] });
  }
  return nodes;
}
const needsLook = (line: Line) => line.kind === "stop" || line.kind === "review" || (line.kind === "action" && isAttention(line.action.status));

/**
 * The session as a tree of turns, oldest first. Each turn is a node: its divider opens and closes it, and
 * under it, on a guide, one line per action (time, what it did, on what, OpenBox's verdict), routine ones
 * folded into a line until opened. A row that needs a look says what happened, who decided it and why,
 * and opens in place to the whole story. Turns with something to look at, and the newest, start open;
 * Expand All and Collapse All change them all, and a narrowed view shows every turn open. Above, a legend
 * names who can decide. The agent's prose is left to the detail. `empty` renders when nothing is visible.
 */
export default function SessionActivityList({ document, agent, projectRoot, filter, filters, query = "", selected, onSelect, empty, reasons, onReasonWanted, onMarkedWrong, onOpenGoal, onOpenSafety }: {
  document: TimelineListDoc; agent: Agent; projectRoot?: string; filter: Filter; filters?: TimelineFilters; query?: string; selected: string | null; onSelect: Select; empty?: ReactNode;
  reasons?: ReadonlyMap<string, ActionReason>; onReasonWanted?: (id: string) => void; onMarkedWrong?: (activityId: string, occurrenceId: string) => void; onOpenGoal?: () => void; onOpenSafety?: () => void;
}) {
  const [opened, setOpened] = useState<Record<string, boolean>>({});
  const plan = planOf(document, { agent, projectRoot, filter, filters: filters ?? {}, query: query.trim().toLowerCase() });
  if (plan.length === 0) return <>{empty}</>;
  const nodes = nodesOf(plan);
  const turns = nodes.filter((n): n is Extract<Node, { kind: "turn" }> => n.kind === "turn");
  const newest = turns.at(-1)?.key;
  const isOpen = (node: Extract<Node, { kind: "turn" }>) => !node.head || (opened[node.key] ?? (filter !== null || node.key === newest || node.lines.some(needsLook)));
  const setAll = (open: boolean) => setOpened(Object.fromEntries(turns.map((t) => [t.key, open])));
  const marks = [...new Set(plan.flatMap((line) => (line.kind === "action" && line.action.decider ? [line.action.decider.mark] : [])))];
  const render = (line: Line) => {
    switch (line.kind) {
      case "turn": case "marker": return null;
      case "action": return isAttention(line.action.status)
        ? <ProblemLine key={line.key} action={line.action} agent={agent} reason={reasons?.get(line.action.id)} onWanted={onReasonWanted} onMarkedWrong={onMarkedWrong} selected={selected === line.action.id} onSelect={onSelect} onOpenGoal={onOpenGoal} onOpenSafety={onOpenSafety} />
        : <ActionLine key={line.key} action={line.action} selected={selected === line.action.id} onSelect={onSelect} />;
      case "run": return <RunLine key={line.key} actions={line.actions} selected={selected} onSelect={onSelect} />;
      case "stop": {
        const question = line.entry.question?.trim();
        return <NoteLine key={line.key} at={line.entry.at} icon="shield" tone="warn" badge="Stopped" title="Catalyst stopped the turn"
          detail={`${question ? `It asked: “${question}”` : `It asked ${agent.name} to explain its changes.`}${line.entry.reached ? "" : ` ${capitalised(agent.name)} didn’t get the message.`}`} onSelect={onSelect} />;
      }
      case "review": {
        const title = `Catalyst couldn’t review ${plural(line.entry.flagged, "flagged change")}`;
        const selection: TimelineSelection = { id: line.entry.activity_id, label: title, at: line.entry.at, status: null, review: { flagged: line.entry.flagged, ...(line.entry.reason ? { reason: line.entry.reason } : {}) } };
        return <NoteLine key={line.key} at={line.entry.at} icon="shield" tone="warn" badge="Not reviewed" title={title} selection={selection} selected={selected === line.entry.activity_id} onSelect={onSelect} />;
      }
    }
  };
  return <div className="flex min-w-0 flex-col gap-2">
    <div data-slot="timeline-tree-bar" className="flex min-w-0 flex-wrap items-center gap-x-4 gap-y-1 px-1 text-xs text-muted-foreground">
      {marks.length > 0 && <span data-slot="timeline-legend" className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
        <span className="font-semibold text-foreground">Who decided:</span>
        {marks.map((mark) => <span key={mark} className="flex items-center gap-1.5"><Mark mark={mark} />{MARKS[mark].name}</span>)}
      </span>}
      {turns.some((t) => t.head) && <span className="ml-auto flex shrink-0 gap-1">
        <Button variant="tertiary" size="sm" onClick={() => setAll(true)}>Expand all</Button>
        <Button variant="tertiary" size="sm" onClick={() => setAll(false)}>Collapse all</Button>
      </span>}
    </div>
    {/* Each turn in a box of its own, with room between; session moments sit in the gaps. */}
    <div data-slot="timeline-log" className="flex min-w-0 flex-col gap-3">
      {nodes.map((node) => {
        if (node.kind === "marker") return <SessionMarker key={node.key} item={node.line.item} agent={agent} />;
        const open = isOpen(node);
        return <div key={node.key} data-slot="turn-node" className="flex min-w-0 flex-col rounded-xl border bg-card p-1.5 shadow-xs">
          {node.head && <TurnDivider group={node.head.group} at={node.head.at} open={open} flagged={node.lines.some(needsLook)} onToggle={() => setOpened({ ...opened, [node.key]: !open })} onSelect={onSelect} />}
          {open && <div className={cn("flex min-w-0 flex-col", node.head && "mt-1 mb-1 ml-8 border-l pl-1.5")}>{node.lines.map(render)}</div>}
        </div>;
      })}
    </div>
  </div>;
}
