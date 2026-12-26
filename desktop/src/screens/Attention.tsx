import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { cn } from "cn";
import { Button as ShadButton } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { useApp, useAttentionReconciliation, useCli, useDocument, usePagedDocument } from "../app-context";
import { Locked } from "./Locked";
import { TeamSuggestion } from "../ui/TeamSuggestion";
import { isAttention, isConfigGet, isSession, type AttentionDoc, type AttentionGroup, type AttentionItem, type AttentionState, type ErrorEvent } from "../cli/types";
import { Callout } from "../ui/callout";
import { HandoffReview } from "./handoff-review";
import { Pager } from "../ui/Pager";
import { Button, Field, SegmentedControl } from "../ui/controls";
import { CardBody, Heading, Note, Page } from "../ui/layout";
import { Badge, Card, ConfirmDialog, ErrorNote, Loading, Toggle, clock, humanize, toolName, when } from "../ui/parts";
import { ALLOW_ONCE, DRIFT_ALLOWED, KEEP_BLOCKED, decisionKind, decisionOutcome } from "../ui/sections";
import { Toolbar, Window, useShell } from "../ui/window";
import type { TimelineSelection } from "./SessionActivityList";
import { TransferReviewNotice } from "./transfer-review";

const PROVIDERS = ["claude-code", "codex", "muse"] as const;
const EXPLICIT_OUTCOMES = new Set([
  "agent_proceed_once", "agent_stopped", "agent_false_positive", "developer_allow_once", "developer_declined",
  "once", "exception", "task", "wrong", "decline",
]);
const EXECUTION: Record<string, string> = {
  succeeded: "Action ran",
  result_received: "Action ran",
  failed: "Action failed",
  cancelled: "Action cancelled",
  prevented: "Didn’t run",
  not_observed: "We don’t know yet whether it ran",
};
const RULE_SCOPE: Record<string, string> = { session: "This chat", repo: "This project", user: "Only me" };
const RULE_ACTION: Record<string, string> = { warn: "Warn", block: "Block", require_approval: "Ask" };
const HISTORY_SNAPSHOT = { flag: "--history-snapshot", from: (doc: AttentionDoc) => doc.history_snapshot };
export const SAVED = "Answer saved. This chat will update in a moment.";
/** A submit whose result never arrived, or whose follow-up reads failed: nothing is offered but a fresh read. */
export const UNCONFIRMED = "Couldn’t confirm the current status of this request. Check again before choosing.";
/** Where the CLI says an already-resolved answer was given. */
const ANSWERED_VIA: Readonly<Record<string, string>> = { agent_chat: "in the agent’s chat", app: "in Catalyst" };

/** A waiting decision's reference: the code the agent chat prints beside the same pause, so the two can be
 *  matched (and replied to) by it. */
function Reference({ id }: { id: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-x-2">
      <Note className="min-w-0 wrap-anywhere">
        Reference <span className="font-mono text-foreground">{id}</span> (matches the code in your agent’s chat)
      </Note>
      <Button
        variant="tertiary" size="sm"
        onClick={() =>
          void navigator.clipboard
            ?.writeText(id)
            .then(() => setCopied(true))
            .catch(() => setCopied(false))
        }
      >
        {copied ? "Copied" : "Copy"}
      </Button>
    </div>
  );
}

/** The CLI accepts a short, nonblank, single-line rationale for decisions it controls. */
function DecisionReasonField({ disabled, input, onChange }: { disabled: boolean; input: string; onChange: (reason: string) => void }) {
  const id = useId();
  const invalid = !!input.trim() && !validDecisionReason(input.trim());
  return (
    <Field
      label="Reason (your organization requires one)"
      htmlFor={id}
      hint={invalid ? <span id={`${id}-error`}>Keep it to one line, up to 300 characters.</span> : "Your organization asks for a reason before either answer."}
    >
      <Input
        id={id}
        required
        data-user-content=""
        disabled={disabled}
        value={input}
        aria-invalid={invalid || undefined}
        aria-describedby={invalid ? `${id}-error` : undefined}
        onChange={(event) => onChange(event.currentTarget.value)}
      />
    </Field>
  );
}

function validDecisionReason(reason: string): boolean {
  return reason !== "" && new TextEncoder().encode(reason).length <= 320 && !/\p{Cc}/u.test(reason);
}

function DecisionFact({ label, children }: { label: string; children: ReactNode }) {
  return (
    <div className="min-w-0">
      <dt className="text-xs font-medium text-muted-foreground">{label}</dt>
      <dd className="text-sm wrap-anywhere text-foreground">{children}</dd>
    </div>
  );
}

function decisionActor(item: AttentionItem): string | undefined {
  const provider = toolName(item.provider);
  if (item.actor === "agent") return `${provider} coding agent`;
  if (item.actor === "harness" || item.outcome === "harness_denied") return `${provider} itself`;
  if (item.actor === "human") return "Developer";
  if (item.fallback_reason) return "Catalyst (default)";
  if (item.actor === "model") return "Your chosen checker";
  if (item.outcome && EXPLICIT_OUTCOMES.has(item.outcome)) return "Not recorded";
}

function decisionExplanation(item: AttentionItem): ReactNode {
  if (item.decision_reason) return <span data-user-content="">{item.decision_reason}</span>;
  if (item.decision_reason_state === "withheld") return "The reason is hidden by your privacy settings (Settings › Privacy).";
  if (item.outcome === "harness_denied") return `${toolName(item.provider)} reported a permission denial without a written reason.`;
  if (item.outcome && EXPLICIT_OUTCOMES.has(item.outcome)) return "The decision was recorded without an explanation.";
}

function unverifiedHandoff(item: AttentionItem) {
  return item.kind === "handoff" && item.question_id === "unverified" && item.action.type === "open_session" && !item.outcome;
}

/** A decision's bookkeeping, behind Details: the check, who decided, the rule's scope, whether it ran,
 *  and for a waiting one the reference the agent chat prints beside it. */
function DecisionDetails({ item, resolved }: { item: AttentionItem; resolved: boolean }) {
  const kind = decisionKind(item.kind);
  const actor = decisionActor(item);
  const explanation = decisionExplanation(item);
  const execution = item.execution && EXECUTION[item.execution];
  const executionFallback = item.outcome === "harness_denied" ? EXECUTION.prevented : EXECUTION.not_observed;
  const checker = [item.checker_provider && toolName(item.checker_provider), item.checker_model, item.checker_effort && humanize(item.checker_effort)].filter(Boolean).join(" · ");
  return (
    <Collapsible>
      <CollapsibleTrigger asChild>
        <Button variant="link" size="sm" className="px-0">Details</Button>
      </CollapsibleTrigger>
      <CollapsibleContent className="flex flex-col gap-2 pt-1">
        <dl className={cn("grid gap-x-6 gap-y-1.5", (explanation || item.rule_scope) && "@lg:grid-cols-2")}>
          <DecisionFact label="Check">{kind}{item.check_id && <> · <span className="font-mono" data-user-content="">{item.check_id}</span></>}</DecisionFact>
          {item.decision_source === "catalyst" && <DecisionFact label="First answer">Denied</DecisionFact>}
          {explanation && <DecisionFact label="Decision reason">{explanation}</DecisionFact>}
          {item.rule_scope && <DecisionFact label="Applies to">{RULE_SCOPE[item.rule_scope] ?? humanize(item.rule_scope)}</DecisionFact>}
          {item.configured_action && <DecisionFact label="Rule says">{RULE_ACTION[item.configured_action] ?? humanize(item.configured_action)}</DecisionFact>}
          {checker && <DecisionFact label="Checked by"><span data-user-content="">{checker}</span></DecisionFact>}
          {item.fallback_reason && <DecisionFact label="Why Catalyst decided"><span data-user-content="">{item.fallback_reason}</span></DecisionFact>}
          {actor && <DecisionFact label="Decided by">{actor}</DecisionFact>}
          <DecisionFact label="Did it run?">{execution || (resolved ? executionFallback : "Waiting for you")}</DecisionFact>
        </dl>
        {!resolved && <Reference id={item.question_id} />}
      </CollapsibleContent>
    </Collapsible>
  );
}

/** A finding's decision, with supporting evidence when available. Human answers belong to Waiting. */
export function Decision({
  item, answers, pending, onEvidence, disabled = false, handoffError,
}: {
  item: AttentionItem;
  answers: (reason: string | null) => ReactNode;
  pending: boolean;
  onEvidence?: () => void;
  disabled?: boolean;
  handoffError?: string | null;
}) {
  const [reasonInput, setReasonInput] = useState("");
  const handoffActions = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (handoffError) handoffActions.current?.scrollIntoView?.({ block: "nearest" });
  }, [handoffError]);
  const kind = decisionKind(item.kind);
  const outcome = item.outcome ? decisionOutcome(item.final_decision === "allow" ? "once" : item.outcome) : null;
  const at = item.resolved_at ?? item.asked_at;
  if (item.kind === "handoff" && !outcome) {
    const incomplete = unverifiedHandoff(item);
    return (
      <CardBody className="flex flex-col gap-2 border-t py-3">
        <div className="flex flex-wrap items-baseline justify-between gap-2">
          <Heading level={4} className="text-sm">Handover review</Heading>
          <time dateTime={at} className="text-xs text-muted-foreground">{clock(at)}</time>
        </div>
        <Note>{incomplete
          ? "Catalyst couldn’t check the work against your rules. Try again, or send it back to the agent to fix. Nothing is approved until you decide."
          : "If anything changed, choose Review again. Dismiss closes this request without approving it."}</Note>
        <HandoffReview reviews={item.rule_reviews} binding={item.question_id} legacyReason={item.reason} />
        {pending && <Note role="status" className="text-secondary-foreground">{SAVED}</Note>}
        <div ref={handoffActions} className="flex scroll-my-3 flex-col gap-2">
          <ErrorNote message={handoffError ?? null} />
          <div className="flex flex-wrap justify-end gap-2">{answers("")}</div>
        </div>
      </CardBody>
    );
  }
  const issue = plainTitle(item, kind, toolName(item.provider));
  const requiresReason = !outcome && item.action.type !== "open_session" && item.action.reason_required;
  const reason = reasonInput.trim();
  const trigger = item.reason && item.reason !== issue ? item.reason : null;
  const raw = item.summary || kind;
  const genericIssue = raw === kind || (item.kind === "drift" && raw === "Goal drift") || raw.toLowerCase() === `${kind.toLowerCase()} finding`;
  const policyWithoutDetail = outcome ? "Catalyst only recorded which check stopped this, not the details." : "This check holds the action until it receives a decision.";

  const agent = toolName(item.provider);
  // Why it stopped: the rule or check that held it, in plain words.
  // Only a rule's own words are "Your rule says"; anything else that held it is given as the reason.
  const checkName = /check$/i.test(kind) ? kind.toLowerCase() : `${kind.toLowerCase()} check`;
  const why = trigger ? <>{item.kind === "rule" ? "Your rule says: " : "Reason: "}<span data-user-content="">{trigger}</span></> : genericIssue ? policyWithoutDetail : <>Stopped by the {checkName}.</>;
  const details = <DecisionDetails item={item} resolved={!!outcome} />;

  return (
    <CardBody
      className="@container flex flex-col gap-2 border-t py-3 outline-none focus-visible:ring-2 focus-visible:ring-ring"
      {...(!outcome ? { "data-decision-id": item.id, tabIndex: -1, role: "group", "aria-label": issue } : {})}
    >
      <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
        <Heading level={4} className="min-w-0 text-sm wrap-anywhere" data-user-content="">{issue}</Heading>
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          {outcome ? <Badge tone={outcome.tone}>{outcome.label}</Badge> : <Badge tone="warn" dot>Waiting for you</Badge>}
          <time dateTime={at} className="text-xs text-muted-foreground">{outcome ? when(at) : clock(at)}</time>
        </div>
      </div>
      <p className="text-sm wrap-anywhere">{why}</p>
      {item.target && (
        <Note className="wrap-anywhere">
          <span className="font-medium">The change</span>{" "}
          <span className="font-mono text-foreground" data-user-content="">{item.target}</span>
        </Note>
      )}
      {!outcome && item.action.type === "answer" && (
        <Note>It’s stopped for now. {agent} can carry on with other work. {KEEP_BLOCKED} tells {agent} not to do this; {ALLOW_ONCE} lets this one attempt through and changes no rule.</Note>
      )}
      {pending && <Note role="status" className="text-secondary-foreground">{SAVED}</Note>}
      {!outcome && requiresReason && !pending && <DecisionReasonField disabled={disabled} input={reasonInput} onChange={setReasonInput} />}
      <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2">
        <div className="flex min-w-0 flex-wrap items-center gap-x-3">
          {details}
          {onEvidence && <Button variant="link" size="sm" className="px-0" onClick={onEvidence}>See what led to this</Button>}
        </div>
        {/* The safe answer is the default, on the trailing edge; letting a held action through never is. */}
        {!outcome && <div className="ml-auto flex flex-wrap justify-end gap-2">{answers(requiresReason ? (validDecisionReason(reason) ? reason : null) : "")}</div>}
      </div>
    </CardBody>
  );
}


/** A decision's title as a plain sentence: its own summary, or for a goal-drift pause with none, what the
 *  agent wanted. */
function plainTitle(item: AttentionItem, kind: string, agent: string): string {
  const raw = item.summary || kind;
  if (item.kind === "drift" && (raw === kind || raw === "Goal drift" || raw.toLowerCase() === `${kind.toLowerCase()} finding`)) return `${agent} wants to work outside the goal`;
  return raw;
}

/** A full-width row that opens and closes what it heads. */
const ROW_TOGGLE = "flex h-auto w-full items-center justify-start rounded-none px-4 text-left font-normal whitespace-normal focus-visible:ring-0 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-ring";

/** The text colour of a decision's status, from its outcome's tone. */
const STATUS_TEXT: Record<"ok" | "warn" | "gray", string> = {
  ok: "text-badge-success-fg",
  warn: "text-badge-warning-fg",
  gray: "text-muted-foreground",
};

/** An optional note saved with the answer (`--reason`), or the reason the organization requires. */
function NoteField({ required, disabled, input, onChange }: { required: boolean; disabled: boolean; input: string; onChange: (note: string) => void }) {
  const id = useId();
  const invalid = !!input.trim() && !validDecisionReason(input.trim());
  if (required) return <DecisionReasonField disabled={disabled} input={input} onChange={onChange} />;
  return (
    <Field
      label="Note (optional)"
      htmlFor={id}
      hint={invalid ? <span id={`${id}-error`}>Keep it to one line, up to 300 characters.</span> : "Saved with your answer in this decision’s history."}
    >
      <Input
        id={id}
        data-user-content=""
        placeholder="Add context if useful"
        disabled={disabled}
        value={input}
        aria-invalid={invalid || undefined}
        aria-describedby={invalid ? `${id}-error` : undefined}
        onChange={(event) => onChange(event.currentTarget.value)}
      />
    </Field>
  );
}

/** One decision on Decisions: a row that expands to why it paused, the action, the rule and the answers. */
function DecisionRow({
  group, item, open, onToggle, answers, pending, disabled, handoffError, onEvidence, onOpenSession, openSessionTour,
}: {
  group: AttentionGroup;
  item: AttentionItem;
  open: boolean;
  onToggle: () => void;
  answers: (reason: string | null) => ReactNode;
  pending: boolean;
  disabled: boolean;
  handoffError?: string | null;
  onEvidence?: () => void;
  onOpenSession: () => void;
  openSessionTour?: string;
}) {
  const [noteInput, setNoteInput] = useState("");
  const panelId = useId();
  const handoffActions = useRef<HTMLDivElement>(null);
  useEffect(() => {
    if (handoffError) handoffActions.current?.scrollIntoView?.({ block: "nearest" });
  }, [handoffError]);
  const kind = decisionKind(item.kind);
  const outcome = item.outcome ? decisionOutcome(item.final_decision === "allow" ? "once" : item.outcome) : null;
  const at = item.resolved_at ?? item.asked_at;
  const handoff = item.kind === "handoff" && !outcome;
  const agent = toolName(item.provider);
  const issue = handoff ? "Handover review" : plainTitle(item, kind, agent);
  const status = outcome ?? { tone: "warn" as const, label: "Waiting" };
  const trigger = item.reason && item.reason !== issue ? item.reason : null;
  const raw = item.summary || kind;
  const genericIssue = raw === kind || (item.kind === "drift" && raw === "Goal drift") || raw.toLowerCase() === `${kind.toLowerCase()} finding`;
  const why = genericIssue
    ? (outcome ? "Catalyst only recorded which check stopped this, not the details." : "This check holds the action until it receives a decision.")
    : `Stopped by the ${/check$/i.test(kind) ? kind.toLowerCase() : `${kind.toLowerCase()} check`}.`;
  const answerable = !outcome && (item.action.type === "answer" || item.action.type === "allow_drift_once");
  const requiresReason = answerable && item.action.type !== "open_session" && !!item.action.reason_required;
  const note = noteInput.trim();
  const reason = note === "" ? (requiresReason ? null : "") : validDecisionReason(note) ? note : null;
  const openLink = (
    <Button variant="link" size="sm" className="px-0" data-tour={openSessionTour} onClick={onOpenSession}>Open chat</Button>
  );
  const evidence = onEvidence && <Button variant="link" size="sm" className="px-0" onClick={onEvidence}>See what led to this</Button>;

  return (
    <li className="border-t first:border-t-0">
      <ShadButton
        variant="ghost"
        aria-expanded={open}
        aria-controls={panelId}
        {...(!outcome ? { "data-decision-id": item.id } : {})}
        onClick={onToggle}
        className={cn(ROW_TOGGLE, "gap-3 py-3")}
      >
        <span aria-hidden="true" className="w-3 flex-none text-xs text-muted-foreground">{open ? "▼" : "▶"}</span>
        <span className="flex min-w-0 flex-1 flex-col">
          <span className="truncate text-base font-semibold text-foreground" data-user-content="">{issue}</span>
          <span className="truncate text-xs text-muted-foreground">
            {agent} · {group.goal ? <span data-user-content="">{group.goal}</span> : "No goal recorded"}
          </span>
        </span>
        <span className="flex flex-none flex-col items-end gap-0.5">
          <span className={cn("text-xs font-semibold", STATUS_TEXT[status.tone])}>{status.label}</span>
          <time dateTime={at} className="font-mono text-xs text-muted-foreground">{outcome ? when(at) : clock(at)}</time>
        </span>
      </ShadButton>
      {open && (
        <div id={panelId} role="group" aria-label={issue} className="@container flex flex-col gap-3 pr-4 pb-4 pl-10">
          {handoff ? (
            <>
              <Note className="text-sm text-secondary-foreground">{unverifiedHandoff(item)
                ? "Catalyst couldn’t check the work against your rules. Try again, or send it back to the agent to fix. Nothing is approved until you decide."
                : "If anything changed, choose Review again. Dismiss closes this request without approving it."}</Note>
              <HandoffReview reviews={item.rule_reviews} binding={item.question_id} legacyReason={item.reason} />
              {pending && <Note role="status" className="text-secondary-foreground">{SAVED}</Note>}
              <div ref={handoffActions} className="flex scroll-my-3 flex-col gap-2">
                <ErrorNote message={handoffError ?? null} />
                <div className="flex flex-wrap justify-end gap-2">{answers("")}</div>
              </div>
            </>
          ) : (
            <>
              <p className="text-sm wrap-anywhere text-secondary-foreground">{why}</p>
              {item.target && (
                <code className="block rounded-lg bg-muted px-2.5 py-2 font-mono text-xs whitespace-pre-wrap wrap-anywhere text-foreground" data-user-content="">{item.target}</code>
              )}
              <span className="text-xs wrap-anywhere text-muted-foreground">
                {item.kind === "drift" || item.kind === "judged" ? "Goal" : "Rule"} · {trigger ? <span data-user-content="">{trigger}</span> : <>{kind}{item.check_id && <> · <span className="font-mono" data-user-content="">{item.check_id}</span></>}</>}
              </span>
              {!outcome && item.action.type === "answer" && (
                <Note>It’s stopped for now. {agent} can carry on with other work. {KEEP_BLOCKED} tells {agent} not to do this; {ALLOW_ONCE} lets this one attempt through and changes no rule.</Note>
              )}
              {pending && <Note role="status" className="text-secondary-foreground">{SAVED}</Note>}
              {answerable && !pending && <NoteField required={requiresReason} disabled={disabled} input={noteInput} onChange={setNoteInput} />}
              {outcome ? (
                <div className="flex flex-wrap items-center gap-2">
                  <Badge tone={outcome.tone}>{outcome.label}</Badge>
                  <span className="text-sm wrap-anywhere text-secondary-foreground">
                    {item.decision_reason ? <>“<span data-user-content="">{item.decision_reason}</span>”</> : (item.execution && EXECUTION[item.execution]) || (item.outcome === "harness_denied" ? EXECUTION.prevented : EXECUTION.not_observed)}
                  </span>
                  <span className="flex-1" />
                  {openLink}
                </div>
              ) : (
                <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
                  {item.action.type === "answer" && openLink}
                  {/* The safe answer is the default, on the trailing edge; letting a held action through never is. */}
                  <div className="ml-auto flex flex-wrap justify-end gap-2">{answers(reason)}</div>
                </div>
              )}
              <div className="flex flex-wrap items-center gap-x-3">
                <DecisionDetails item={item} resolved={!!outcome} />
                {evidence}
              </div>
            </>
          )}
        </div>
      )}
    </li>
  );
}

const AUTONOMOUS_JUDGING_KEY = "local_constraints.autonomous_judging";
const CONFIG_ARGS = ["config", "get"];

/** Let my agent decide: the machine-wide `local_constraints.autonomous_judging` setting, read and saved the
 *  way Settings does it. Turning it on is confirmed first; turning it off is not. */
function LetMyAgentDecide() {
  const shell = useShell();
  const { documents } = useApp();
  const config = useDocument(CONFIG_ARGS, isConfigGet);
  const save = useCli();
  const [confirm, setConfirm] = useState(false);
  const value = config.doc?.values.find((v) => v.key === AUTONOMOUS_JUDGING_KEY);
  const on = value?.value === true;

  async function set(next: boolean) {
    const out = await save.run(["config", "set"], { changes: { [AUTONOMOUS_JUDGING_KEY]: next } });
    documents.reloadArgs(CONFIG_ARGS);
    if (out && out.kind === "result" && !out.ok) save.setError("Couldn’t save this setting. Try again or change it in Settings.");
  }

  return (
    <Card label="Let my agent decide">
      <CardBody className="flex flex-col gap-2 py-3.5">
        <div className="flex items-center gap-4">
          <div className="min-w-0 flex-1">
            <div className="text-sm font-semibold text-foreground">Let my agent decide</div>
            <p className="text-sm text-muted-foreground">
              {!value
                ? config.doc || config.error ? "This setting isn’t available here. Open Settings to choose who answers a paused action." : "Reading this setting…"
                : on
                  ? "An agent can let itself try a stopped action once, without asking you (except for Block rules and protected files)."
                  : "You decide whether a paused action can be tried again."}
            </p>
            <Locked value={value} />
          </div>
          {value ? (
            <Toggle
              on={on}
              label="Let my agent decide"
              disabled={save.busy || value.read_only}
              onChange={(next) => (next ? setConfirm(true) : void set(false))}
            />
          ) : (config.doc || config.error) && (
            <Button variant="secondary" size="sm" onClick={() => shell.openSettings()}>Open Settings</Button>
          )}
        </div>
        <ErrorNote message={save.error} />
      </CardBody>
      {confirm && (
        <ConfirmDialog title="Let your agent decide?" confirmLabel="Let my agent decide" onCancel={() => setConfirm(false)}
          onConfirm={() => { setConfirm(false); void set(true); }}>
          <p>When an action is stopped, the agent that was stopped can approve it once without asking you. It can still leave a decision to you.</p>
          <p>You can review its decisions in the chat. Block rules still block, and the agent can never approve changes to protected files or skip an unfinished Security Check.</p>
        </ConfirmDialog>
      )}
    </Card>
  );
}

/** A project's decisions on this page, in session order. */
type ProjectGroup = { key: string; name: string; sessions: AttentionGroup[]; count: number };

function projectGroups(groups: AttentionGroup[]): ProjectGroup[] {
  const byProject = new Map<string, ProjectGroup>();
  for (const group of groups) {
    const key = group.project_root || group.project || `session:${group.session_ref}`;
    const project = byProject.get(key) ?? { key, name: group.project || `${toolName(group.provider)} chat`, sessions: [], count: 0 };
    project.sessions.push(group);
    project.count += visibleItems(group).length + group.remaining_items;
    byProject.set(key, project);
  }
  return [...byProject.values()];
}

/** A session's decisions shown as rows: a transfer its review notice already covers is left out. */
function visibleItems(group: AttentionGroup): AttentionItem[] {
  return group.items.filter((item) => !(item.kind === "transfer" && group.transfer_review));
}

/** Every paused action across all projects, waiting or resolved, grouped by project. */
export default function Attention({
  onOpen,
  onReconcile,
}: {
  onOpen: (sessionRef: string, sessionId: string, activity?: TimelineSelection) => void;
  onReconcile: (sessionRef: string) => void;
}) {
  const [provider, setProvider] = useState<string>("");
  const [state, setState] = useState<AttentionState>("waiting");
  const [legacyHistory, setLegacyHistory] = useState(false);
  const filter = provider ? ["--provider", provider] : [];
  const waitingArgs = ["attention", ...filter];
  const resolvedArgs = ["attention", "--state", "resolved", ...(legacyHistory ? [] : ["--history"]), ...filter];
  const attention = usePagedDocument(state === "resolved" ? resolvedArgs : waitingArgs, isAttention, (document) => document.page, HISTORY_SNAPSHOT);
  // The other tab's first page, for its count.
  const other = useDocument(state === "resolved" ? waitingArgs : resolvedArgs, isAttention);
  const reconciliation = useAttentionReconciliation();
  const answer = useCli();
  const { documents } = useApp();
  const [handoffId, setHandoffId] = useState<string | null>(null);
  const [busyItem, setBusyItem] = useState<string | null>(null);
  const [outdated, setOutdated] = useState(() => new Set<string>());
  const [notice, setNotice] = useState<string | null>(null);
  // Decisions whose status a failed submit left unknown: they offer only Check again.
  const [unconfirmed, setUnconfirmed] = useState(() => new Set<string>());
  // After a request resolved elsewhere leaves the list, focus goes to the decision now in its place.
  const [focusAfter, setFocusAfter] = useState<{ id: string; index: number } | null>(null);
  // Rows opened or closed by hand, and projects collapsed; the first waiting decision starts open.
  const [opened, setOpened] = useState<Record<string, boolean>>({});
  const [closedProjects, setClosedProjects] = useState(() => new Set<string>());
  const submitting = useRef(false);
  const noticeRef = useRef<HTMLDivElement>(null);
  const attentionDoc = attention.doc;
  const NO_HISTORY_FLAG = /flag provided but not defined:\s+-history\b/;
  const oldHelper = state === "resolved" && !legacyHistory && NO_HISTORY_FLAG.test(attention.error ?? "");
  const oldHelperCount = state === "waiting" && !legacyHistory && NO_HISTORY_FLAG.test(other.error ?? "");
  useEffect(() => { if (oldHelper || oldHelperCount) setLegacyHistory(true); }, [oldHelper, oldHelperCount]);

  useEffect(() => {
    const refresh = () => {
      if (globalThis.document.visibilityState === "visible") attention.refresh();
    };
    window.addEventListener("focus", refresh);
    globalThis.document.addEventListener("visibilitychange", refresh);
    return () => {
      window.removeEventListener("focus", refresh);
      globalThis.document.removeEventListener("visibilitychange", refresh);
    };
  }, [provider, state, legacyHistory]);

  const openGroup = (group: AttentionGroup) => onOpen(group.session_ref, group.session_id);
  const openEvidence = (group: AttentionGroup, item: AttentionItem, id: string) =>
    onOpen(group.session_ref, group.session_id, { id, label: item.summary, at: item.asked_at, status: null });

  /** Runs one decision's CLI answer, then reconciles it out of the waiting list. One submit at a time:
   *  a second click before the first returns does nothing, and a failed answer is never sent again. */
  async function settle(group: AttentionGroup, item: AttentionItem, args: string[]): Promise<boolean> {
    if (submitting.current) return false;
    submitting.current = true;
    setHandoffId(item.kind === "handoff" ? item.id : null);
    setBusyItem(item.id);
    setNotice(null);
    const out = await answer.run(args);
    if ((!out || out.kind !== "result" || !out.ok) && item.kind !== "handoff") {
      // Rejected (often resolved elsewhere) or its reply was lost: read the current status first.
      // A structured CLI error means the command ran and refused; anything else leaves the outcome unknown.
      await recheck(item, out?.kind === "error" && out.body !== undefined, out?.kind === "error" ? out.body : undefined);
      setBusyItem(null);
      submitting.current = false;
      return false;
    }
    setBusyItem(null);
    submitting.current = false;
    if (!out || out.kind !== "result" || !out.ok) {
      if (item.kind === "handoff") {
        attention.refresh();
        if (out?.kind === "error" && /rules or checkout changed/i.test(out.message)) {
          setOutdated((ids) => new Set(ids).add(item.id));
          answer.setError("The rules or checkout changed. Choose Review again to check the current work or Dismiss handover to close this request without approval.");
        } else if (out && out.kind !== "error") {
          answer.setError("Couldn’t save the handover decision. Check the current request and try again.");
        }
      }
      return false;
    }
    onReconcile(item.session_ref);
    attention.goTo(1);
    await reconciliation.track(group, item, provider);
    return true;
  }

  /** Reads a decision's current status after a submit that did not succeed, without resubmitting it.
   *  Still waiting: the answers come back. Resolved: says by whom when the history records it, and moves
   *  focus to the next waiting decision. Unknown: only Check again is offered. `refused` is null for a
   *  plain Check again, which submitted nothing. */
  async function recheck(item: AttentionItem, refused: boolean | null, error?: ErrorEvent) {
    const index = [...globalThis.document.querySelectorAll<HTMLElement>("[data-decision-id]")].findIndex((node) => node.dataset.decisionId === item.id);
    const [waitingDoc, session] = await Promise.all([
      documents.load(["attention", ...filter], isAttention),
      documents.load(["session", "show", "--session-ref", item.session_ref], isSession),
    ]);
    // The sidebar badge counts every agent's decisions.
    if (provider) documents.reloadArgs(["attention"]);
    attention.goTo(1);
    const listed = waitingDoc?.groups.some((g) => g.items.some((i) => i.id === item.id)) ?? false;
    const asked = session?.questions?.some((q) => q.id === item.id) ?? false;
    const resolved = !!waitingDoc && !listed && session?.questions !== undefined && !asked;
    setUnconfirmed((ids) => {
      const next = new Set(ids);
      if (resolved || listed || asked) next.delete(item.id);
      else next.add(item.id);
      return next;
    });
    if (!resolved) {
      if (!listed && !asked) answer.setError(UNCONFIRMED);
      else if (refused === false) answer.setError("Couldn’t confirm the answer was saved. This request is still waiting, so you can choose again.");
      else if (refused === null) answer.setError(null);
      return;
    }
    answer.setError(null);
    onReconcile(item.session_ref);
    const history = await documents.load(["attention", "--state", "resolved", ...(legacyHistory ? [] : ["--history"]), ...filter], isAttention);
    const record = history?.groups.flatMap((g) => g.items)
      .find((i) => i.id === item.id || (i.session_ref === item.session_ref && i.question_id === item.question_id));
    const actor = record && decisionActor(record);
    // The CLI's already_resolved error says where and when the answer was given, for a history
    // that does not.
    const resolvedBy = error?.code === "already_resolved" ? error : undefined;
    const via = resolvedBy && typeof resolvedBy.answered_via === "string" ? ANSWERED_VIA[resolvedBy.answered_via] : undefined;
    const answeredAt = resolvedBy && typeof resolvedBy.answered_at === "string" ? resolvedBy.answered_at : undefined;
    const by = actor && actor !== "Not recorded" ? ` by ${actor}` : via ? ` ${via}` : " elsewhere";
    const at = record?.resolved_at ? ` at ${clock(record.resolved_at)}` : answeredAt ? ` at ${clock(answeredAt)}` : "";
    const outcome = record?.outcome ? `: ${decisionOutcome(record.final_decision === "allow" ? "once" : record.outcome).label}` : "";
    setNotice(`${refused ? "Already resolved" : "No longer waiting. Resolved"}${by}${at}${outcome}.${refused ? " Your choice wasn’t applied." : ""}`);
    setFocusAfter({ id: item.id, index: Math.max(0, index) });
  }

  useEffect(() => {
    if (!focusAfter || !attentionDoc || attentionDoc.groups.some((g) => g.items.some((i) => i.id === focusAfter.id))) return;
    const remaining = [...globalThis.document.querySelectorAll<HTMLElement>("[data-decision-id]")];
    (remaining[Math.min(focusAfter.index, remaining.length - 1)] ?? noticeRef.current)?.focus();
    setFocusAfter(null);
  }, [attentionDoc, focusAfter]);

  // A retry can legitimately leave the same item waiting. It isn't a saved answer.
  async function retryVerification(item: AttentionItem) {
    setHandoffId(item.id);
    setBusyItem(item.id);
    setNotice("Checking the work against your rules…");
    const out = await answer.run(unverifiedHandoff(item)
      ? ["session", "review-handoff", item.session_ref]
      : ["session", "recheck-handoff", item.session_ref, item.question_id]);
    attention.refresh();
    onReconcile(item.session_ref);
    setBusyItem(null);
    setNotice(null);
    if (!out || out.kind === "error") {
      if (!unverifiedHandoff(item)) setOutdated((ids) => new Set(ids).add(item.id));
      return;
    }
    if (out.kind !== "result" || !out.ok || typeof out.body.session !== "object") {
      answer.setError("Couldn’t check again. Open the chat to see where it stands.");
      return;
    }
    // The result envelope carries the schema version for the nested session view.
    const fresh = { ...out.body.session, schema_version: out.body.schema_version };
    if (!isSession(fresh) || fresh.session_ref !== item.session_ref) {
      answer.setError("Couldn’t read the updated handover. Open the chat to see where it stands.");
    } else if (fresh.pending_handoff && !/^[a-f0-9]{64}$/.test(fresh.pending_handoff)) {
      answer.setError("The check hasn’t finished. Try again, or send the work back to the agent.");
    } else {
      if (fresh.pending_handoff === item.question_id) {
        setOutdated((ids) => {
          const next = new Set(ids);
          next.delete(item.id);
          return next;
        });
      }
      setNotice(fresh.pending_handoff ? "Verification finished. Review the outstanding rules before deciding." : "No handover decision is pending.");
    }
  }

  async function reply(group: AttentionGroup, item: AttentionItem, verdict: "continue" | "stop", reason: string) {
    if (item.action.type !== "answer") return;
    const agent = toolName(item.provider);
    if (await settle(group, item, ["session", "answer", "--session-ref", item.action.session_ref, ...(reason ? [`--reason=${reason}`] : []), item.action.question_id, verdict])) {
      setNotice(verdict === "continue"
        ? `Allowed once. No rule changed. Go back to ${agent} and tell it to continue. If it tries this again later, Catalyst will ask you again.`
        : `Kept blocked. ${agent} was told not to do this.`);
    }
  }

  /** Allows a drift pause's exact action once, behind the signed macOS confirmation the CLI shows. */
  async function allowDriftOnce(group: AttentionGroup, item: AttentionItem, reason: string) {
    if (item.action.type !== "allow_drift_once") return;
    const { session_ref, goal_revision, question_id } = item.action;
    if (await settle(group, item, ["session", "drift", "allow-once", "--session-ref", session_ref, "--goal-revision", String(goal_revision), ...(reason ? [`--reason=${reason}`] : []), question_id])) {
      setNotice(DRIFT_ALLOWED);
    }
  }

  /** Keep blocked on a drift pause: nothing to send, since it stays blocked unanswered; the card closes. */
  function keepDriftBlocked(item: AttentionItem) {
    setOpened((current) => ({ ...current, [item.id]: false }));
    setNotice(`Kept blocked. ${toolName(item.provider)} can’t do this unless you allow it.`);
  }

  async function checkAgain(item: AttentionItem) {
    if (submitting.current) return;
    submitting.current = true;
    setBusyItem(item.id);
    await recheck(item, null);
    setBusyItem(null);
    submitting.current = false;
  }

  const counts = attentionDoc?.provider_counts ?? {};
  const agents = PROVIDERS.filter((name) => (counts[name] ?? 0) > 0);
  // The history limit is measured in findings, so a session can have several
  // entries on the same page. Show its session once on that page.
  const groupsBySession = new Map<string, AttentionGroup>();
  for (const group of attentionDoc?.groups ?? []) {
    const existing = groupsBySession.get(group.session_ref);
    groupsBySession.set(group.session_ref, existing ? { ...existing, items: [...existing.items, ...group.items] } : group);
  }
  const groups = [...groupsBySession.values()];
  const projects = projectGroups(groups);
  const shownIds = new Set(groups.flatMap((group) => group.items.map((item) => item.id)));
  // An answer still reconciling belongs to the waiting list it was answered from.
  const detached = state === "waiting" ? [...reconciliation.pending.values()].filter((record) => !shownIds.has(record.item.id)) : [];
  const order = projects.flatMap((project) => project.sessions.flatMap((group) => visibleItems(group).map((item) => item.id)));
  const isOpen = (id: string) => opened[id] ?? (state === "waiting" && order[0] === id);
  const allOpen = order.length > 0 && order.every(isOpen) && projects.every((project) => !closedProjects.has(project.key));
  const toggleAll = () => {
    setOpened((current) => ({ ...current, ...Object.fromEntries(order.map((id) => [id, !allOpen])) }));
    if (!allOpen) setClosedProjects(new Set());
  };
  const toggleProject = (key: string) => setClosedProjects((current) => {
    const next = new Set(current);
    if (next.has(key)) next.delete(key);
    else next.add(key);
    return next;
  });

  const waitingCount = state === "waiting" ? attentionDoc?.total_items : other.doc?.total_items;
  const resolvedCount = state === "resolved" ? attentionDoc?.total_items : other.doc?.total_items;
  const tabs: [AttentionState, string][] = [
    ["waiting", waitingCount === undefined ? "Waiting" : `Waiting · ${waitingCount}`],
    ["resolved", resolvedCount === undefined ? "Answered" : `Answered · ${resolvedCount}`],
  ];
  const chooseTab = (next: AttentionState) => {
    setState(next);
    setOpened({});
    setClosedProjects(new Set());
    setNotice(null);
    answer.setError(null);
  };

  const answerButtons = (item: AttentionItem, disabled: boolean, stale: boolean, onAnswer?: (verdict: "continue" | "stop") => void) => (
    <>
      {stale && <Button variant="tertiary" size="sm" onClick={() => void reconciliation.retry(item.id)}>Refresh again</Button>}
      <Button variant="secondary" size="sm" aria-label={`${ALLOW_ONCE}: ${item.summary}`} onClick={() => onAnswer?.("continue")} disabled={disabled}>{ALLOW_ONCE}</Button>
      <Button variant="primary" size="sm" aria-label={`${KEEP_BLOCKED}: ${item.summary}`} onClick={() => onAnswer?.("stop")} disabled={disabled}>{KEEP_BLOCKED}</Button>
    </>
  );

  /** A drift pause stays blocked while it is unanswered, so its Keep blocked only closes the card here. Its safe
   *  answers stay the default on the trailing edge; Allow one retry never is. */
  const answersFor = (group: AttentionGroup, item: AttentionItem, disabled: boolean, stale: boolean, reason: string | null) => {
    const refresh = stale && <Button variant="tertiary" size="sm" onClick={() => void reconciliation.retry(item.id)}>Refresh again</Button>;
    if (unconfirmed.has(item.id)) {
      return <Button variant="secondary" size="sm" disabled={busyItem !== null} onClick={() => void checkAgain(item)}>Check again</Button>;
    }
    if (unverifiedHandoff(item) && item.session_ref === group.session_ref && item.action.session_ref === item.session_ref) {
      return <>
        {refresh}
        <Button variant="secondary" size="sm" onClick={() => openGroup(group)}>Open chat</Button>
        <Button variant="secondary" size="sm" disabled={disabled} onClick={() => void settle(group, item, ["session", "return-handoff", item.session_ref, "unverified"])}>Return for correction</Button>
        <Button variant="primary" size="sm" disabled={disabled} onClick={() => void retryVerification(item)}>Retry verification</Button>
      </>;
    }
    switch (item.action.type) {
      case "answer":
        return answerButtons(item, disabled || reason === null, stale, (verdict) => {
          if (reason !== null) void reply(group, item, verdict, reason);
        });
      case "review_handoff": {
        const { session_ref, question_id } = item.action;
        if (item.kind !== "handoff" || question_id !== item.question_id || session_ref !== item.session_ref || session_ref !== group.session_ref) {
          return <Button variant="secondary" size="sm" onClick={() => openGroup(group)}>Open chat</Button>;
        }
        return <>
          {refresh}
          <Button variant="tertiary" size="sm" disabled={disabled} onClick={() => void settle(group, item, ["session", "dismiss-handoff", session_ref, question_id])}>Dismiss handover</Button>
          <Button variant="secondary" size="sm" disabled={disabled} onClick={() => void retryVerification(item)}>Review again</Button>
          {!outdated.has(item.id) && <>
            <Button variant="secondary" size="sm" disabled={disabled} onClick={() => void settle(group, item, ["session", "return-handoff", session_ref, question_id])}>Return for correction</Button>
            <Button variant="secondary" size="sm" disabled={disabled} onClick={() => void settle(group, item, ["session", "authorize-handoff", session_ref, question_id])}>Allow this handover once</Button>
          </>}
        </>;
      }
      case "allow_drift_once":
        return (
          <>
            {refresh}
            <Button variant="secondary" size="sm" aria-label={`${ALLOW_ONCE}: ${decisionKind(item.kind)}${item.target ? ` ${item.target}` : ""}`}
              onClick={() => { if (reason !== null) void allowDriftOnce(group, item, reason); }} disabled={disabled || reason === null}>{ALLOW_ONCE}</Button>
            <Button variant="primary" size="sm" aria-label={`${KEEP_BLOCKED}: ${item.summary}`} disabled={disabled} onClick={() => keepDriftBlocked(item)}>{KEEP_BLOCKED}</Button>
            <Button variant="primary" size="sm" onClick={() => openGroup(group)}>Open chat</Button>
          </>
        );
      default:
        return <Button variant="secondary" size="sm" onClick={() => openGroup(group)}>Open chat</Button>;
    }
  };

  const firstId = order[0];
  const row = (group: AttentionGroup, item: AttentionItem) => {
    const pending = reconciliation.pending.get(item.id);
    const disabled = busyItem === item.id || !!pending || busyItem !== null;
    const activityId = item.activity_id;
    return (
      <DecisionRow
        key={item.id}
        group={group}
        item={item}
        open={isOpen(item.id)}
        onToggle={() => setOpened((current) => ({ ...current, [item.id]: !isOpen(item.id) }))}
        handoffError={item.id === handoffId ? answer.error : null}
        pending={!!pending}
        onEvidence={activityId ? () => openEvidence(group, item, activityId) : undefined}
        onOpenSession={() => openGroup(group)}
        openSessionTour={state === "waiting" && item.id === firstId ? "attention-open-session" : undefined}
        disabled={disabled}
        answers={(reason) => answersFor(group, item, disabled, pending?.status === "stale", reason)}
      />
    );
  };

  return (
    <Window
      toolbar={
        <Toolbar
          title="Decisions"
          subtitle="Every paused action, across all your projects"
          page="attention"
          views={{ label: "Decisions", tabs, current: state, onChange: chooseTab, idPrefix: "attention", tour: "attention-show" }}
        >
          {/* Only worth choosing when decisions span more than one agent, or one is already chosen. */}
          {(agents.length > 1 || provider) && (
            <span className="flex items-center gap-2 text-sm text-muted-foreground">
              Agent
              <SegmentedControl
                label="Agent"
                value={provider || "all"}
                onChange={(next) => { setProvider(next === "all" ? "" : next); setOpened({}); }}
                options={[{ value: "all", label: "All" }, ...[...new Set([...agents, ...(provider ? [provider] : [])])].map((name) => ({ value: name, label: toolName(name) }))]}
              />
            </span>
          )}
          {order.length > 0 && <Button variant="secondary" size="sm" onClick={toggleAll}>{allOpen ? "Collapse all" : "Expand all"}</Button>}
        </Toolbar>
      }
    >
      <Page gap="md" className="max-w-230" id={`attention-panel-${state}`} role="tabpanel" aria-labelledby={`attention-tab-${state}`}>
        {attention.error && !oldHelper && (
          <div className="flex flex-col items-start gap-2">
            <ErrorNote title="Couldn't load decisions" message={attention.error} />
            <Button variant="secondary" size="sm" onClick={attention.refresh}>Refresh</Button>
          </div>
        )}
        {/* A refreshed list can remove the request before its failure is displayed. */}
        {(!handoffId || !shownIds.has(handoffId)) && <ErrorNote message={answer.error} />}
        {notice && <div role="status" ref={noticeRef} tabIndex={-1} className="outline-none"><Callout tone="brand">{notice}</Callout></div>}
        {!attentionDoc && (!attention.error || oldHelper) && <Loading label="Loading decisions…" />}
        {projects.map((project, index) => {
          const open = !closedProjects.has(project.key);
          return (
            <section key={project.key} aria-label={project.name} data-tour={index === 0 && state === "waiting" ? "attention-decision" : undefined}
              className="overflow-hidden rounded-xl border bg-card">
              <ShadButton variant="ghost" aria-expanded={open} onClick={() => toggleProject(project.key)}
                className={cn(ROW_TOGGLE, "gap-2.5 bg-muted py-2.5")}>
                <span aria-hidden="true" className="w-3 flex-none text-xs text-muted-foreground">{open ? "▼" : "▶"}</span>
                <span className="min-w-0 flex-1 truncate text-sm font-semibold text-foreground" data-user-content="">{project.name}</span>
                <span className={cn("text-xs font-semibold", state === "waiting" ? "text-primary" : "text-muted-foreground")}>
                  {project.count} {state === "waiting" ? "waiting" : "resolved"}
                </span>
              </ShadButton>
              {open && project.sessions.map((group) => (
                <div key={group.session_ref} className="border-t">
                  {group.transfer_review && <div className="px-4 py-3"><TransferReviewNotice review={group.transfer_review}
                    onOpenGoal={group.transfer_review.status === "pending" ? () => openGroup(group) : undefined} /></div>}
                  <ul className="m-0 list-none p-0">{visibleItems(group).map((item) => row(group, item))}</ul>
                  {group.remaining_items > 0 && (
                    <div className="border-t px-4 py-2">
                      <Button variant="link" size="sm" className="px-0" onClick={() => openGroup(group)}>Show {group.remaining_items} more in this session</Button>
                    </div>
                  )}
                </div>
              ))}
            </section>
          );
        })}
        {detached.map(({ group, item, status }) => (
          <section key={`pending-${item.id}`} aria-label={`Updating ${group.project || `${toolName(group.provider)} chat`}…`} className="overflow-hidden rounded-xl border bg-card">
            <div className="flex items-center gap-2.5 bg-muted px-4 py-2.5">
              <span className="min-w-0 flex-1 truncate text-sm font-semibold text-foreground" data-user-content="">{group.project || `${toolName(group.provider)} chat`}</span>
            </div>
            <ul className="m-0 list-none border-t p-0">
              <DecisionRow group={group} item={item} open pending disabled onToggle={() => undefined} onOpenSession={() => openGroup(group)}
                answers={(reason) => answersFor(group, item, true, status === "stale", reason)} />
            </ul>
          </section>
        ))}
        {attentionDoc && attentionDoc.total_groups === 0 && detached.length === 0 && (
          <Card>
            <CardBody className="flex flex-col gap-2.5">
              <h2 className="text-base font-semibold text-foreground">{state === "waiting" ? "Nothing needs your decision" : "No answered decisions"}</h2>
              <p className="text-sm text-muted-foreground">{state === "waiting"
                ? "When an agent is stopped in any chat, it appears here with what it wants to do and why."
                : "Decisions you answer appear here."}</p>
            </CardBody>
          </Card>
        )}
        {/* The window confirms the queue is clear; on Waiting, so must the list shown. */}
        <TeamSuggestion topic="decisions" when={!!attentionDoc && (state !== "waiting" || attentionDoc.total_items === 0) && !provider
          && reconciliation.pending.size === 0 && detached.length === 0 && !attention.error && !answer.error && busyItem === null} />
        {attentionDoc && <Pager page={attentionDoc.page} onPage={attention.goTo} summary={false} />}
        <LetMyAgentDecide />
      </Page>
    </Window>
  );
}
