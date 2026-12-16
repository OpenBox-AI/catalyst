import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { cn } from "cn";
import { Input } from "@/components/ui/input";
import { useAttentionReconciliation, useCli, useDocument, usePagedDocument } from "../app-context";
import { isAttention, isSession, type AttentionDoc, type AttentionGroup, type AttentionItem, type AttentionState } from "../cli/types";
import { Callout } from "../ui/callout";
import { HandoffReview } from "./handoff-review";
import { Pager } from "../ui/Pager";
import { Button, Field, PopUp, SegmentedControl } from "../ui/controls";
import { CardBody, Heading, Note, OPENS, Page, SettingRow, opens } from "../ui/layout";
import { Badge, Card, EmptyState, ErrorNote, Loading, ToolLogo, clock, humanize, toolName, when } from "../ui/parts";
import { ALLOW_ONCE, DRIFT_ALLOWED, KEEP_BLOCKED, decisionKind, decisionOutcome } from "../ui/sections";
import { Toolbar, Window } from "../ui/window";
import type { TimelineSelection } from "./SessionActivityList";
import { TransferReviewNotice } from "./transfer-review";

const PROVIDERS = ["claude-code", "codex", "muse"] as const;
const STATES = [
  { value: "waiting", label: "Waiting" },
  { value: "resolved", label: "History" },
] as const;
const EXPLICIT_OUTCOMES = new Set([
  "agent_proceed_once", "agent_stopped", "agent_false_positive", "developer_allow_once", "developer_declined",
  "once", "exception", "task", "wrong", "decline",
]);
const EXECUTION: Record<string, string> = {
  succeeded: "Action ran",
  result_received: "Action ran",
  failed: "Action failed",
  cancelled: "Action cancelled",
  prevented: "Execution prevented",
  not_observed: "Execution not observed",
};
const RULE_SCOPE: Record<string, string> = { session: "Session", repo: "This Repository", user: "Only Me" };
const RULE_ACTION: Record<string, string> = { warn: "Warn", block: "Block", require_approval: "Require Approval" };
const HISTORY_SNAPSHOT = { flag: "--history-snapshot", from: (doc: AttentionDoc) => doc.history_snapshot };
export const SAVED = "Answer saved. Refresh is still reconciling this session.";

/** The session a decision belongs to, as the row that opens it: the agent's logo, the goal, Open Session. */
function SessionLine({ group, onOpen, tour }: { group: AttentionGroup; onOpen: () => void; /** The product tour's name for it (`data-tour`). */ tour?: string }) {
  const provider = toolName(group.provider);
  return (
    <SettingRow
      {...opens(onOpen)}
      data-tour={tour}
      className={cn("items-center py-2", OPENS)}
      icon={<ToolLogo provider={group.provider} small />}
      title={
        <span className="block truncate font-normal" title={group.goal || undefined}>
          {group.goal ? (
            <>
              <span data-user-content="">{group.goal}</span>
              <span className="sr-only">{provider}</span>
            </>
          ) : `${provider} session`}
        </span>
      }
      control={<span className="text-xs text-muted-foreground">Open Session</span>}
    />
  );
}

/** A waiting decision's reference: the code the agent chat prints beside the same pause, so the two can be
 *  matched (and replied to) by it. */
function Reference({ id }: { id: string }) {
  const [copied, setCopied] = useState(false);
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-x-2">
      <Note className="min-w-0 wrap-anywhere">
        Ref <span className="font-mono text-foreground">{id}</span> · same code as in your agent chat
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
      label="Decision reason"
      htmlFor={id}
      hint={invalid ? <span id={`${id}-error`}>Enter a shorter reason on one line, up to 320 bytes.</span> : undefined}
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
  if (item.actor === "harness" || item.outcome === "harness_denied") return `${provider} harness`;
  if (item.actor === "human") return "Developer";
  if (item.fallback_reason) return "OpenBox fallback";
  if (item.actor === "model") return "Selected checker";
  if (item.outcome && EXPLICIT_OUTCOMES.has(item.outcome)) return "Actor not recorded";
}

function decisionExplanation(item: AttentionItem): ReactNode {
  if (item.decision_reason) return <span data-user-content="">{item.decision_reason}</span>;
  if (item.decision_reason_state === "withheld") return "The prompt and command text setting or a privacy setting withheld the reason.";
  if (item.outcome === "harness_denied") return `${toolName(item.provider)} reported a permission denial without a written reason.`;
  if (item.outcome && EXPLICIT_OUTCOMES.has(item.outcome)) return "The decision was recorded without an explanation.";
}

function unverifiedHandoff(item: AttentionItem) {
  return item.kind === "handoff" && item.question_id === "unverified" && item.action.type === "open_session" && !item.outcome;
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
          <Heading level={4} className="text-sm">{incomplete ? "Handoff verification incomplete" : "Review outstanding rules before handoff"}</Heading>
          <time dateTime={at} className="text-xs text-muted-foreground">{clock(at)}</time>
        </div>
        <Note>{incomplete
          ? "Catalyst couldn’t verify the current rules or checkout. You can retry or return the work for correction. Outstanding rules stay open."
          : "If the rules or checkout changed, review again to check the current work. Dismissing clears this request without approving the handoff or closing outstanding rules."}</Note>
        <HandoffReview reviews={item.rule_reviews} binding={item.question_id} legacyReason={item.reason} />
        {pending && <Note role="status" className="text-secondary-foreground">{SAVED}</Note>}
        <div ref={handoffActions} className="flex scroll-my-3 flex-col gap-2">
          <ErrorNote message={handoffError ?? null} />
          <div className="flex flex-wrap justify-end gap-2">{answers("")}</div>
        </div>
      </CardBody>
    );
  }
  const issue = item.summary || kind;
  const actor = decisionActor(item);
  const explanation = decisionExplanation(item);
  const execution = item.execution && EXECUTION[item.execution];
  const executionFallback = item.outcome === "harness_denied" ? EXECUTION.prevented : EXECUTION.not_observed;
  const requiresReason = !outcome && item.action.type !== "open_session" && item.action.reason_required;
  const reason = reasonInput.trim();
  const trigger = item.reason && item.reason !== issue ? item.reason : null;
  const checker = [item.checker_provider && toolName(item.checker_provider), item.checker_model, item.checker_effort && humanize(item.checker_effort)].filter(Boolean).join(" · ");
  const genericIssue = issue === kind || issue.toLowerCase() === `${kind.toLowerCase()} finding`;
  const policyWithoutDetail = outcome ? "This record includes the check type only." : "This check holds the action until it receives a decision.";

  return (
    <CardBody className="@container flex flex-col gap-2 border-t py-3">
      <div className="flex flex-wrap items-baseline justify-between gap-x-3 gap-y-1">
        <Heading level={4} className="min-w-0 text-sm wrap-anywhere" data-user-content="">{issue}</Heading>
        <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
          {outcome ? <Badge tone={outcome.tone}>{outcome.label}</Badge> : <Badge tone="warn" dot>Held for a decision</Badge>}
          <time dateTime={at} className="text-xs text-muted-foreground">{outcome ? when(at) : clock(at)}</time>
        </div>
      </div>
      {item.target && (
        <Note className="wrap-anywhere">
          <span className="font-medium">Attempted action</span>{" "}
          <span className="font-mono text-foreground" data-user-content="">{item.target}</span>
        </Note>
      )}
      <dl className={cn("grid gap-x-6 gap-y-1.5", (explanation || item.rule_scope) && "@lg:grid-cols-2")}>
        <DecisionFact label="OpenBox trigger">
          {!genericIssue && <span className="font-medium">{kind}{trigger && " · "}</span>}
          {trigger && <span data-user-content="">{trigger}</span>}
          {genericIssue && !trigger && policyWithoutDetail}
        </DecisionFact>
        {item.decision_source === "catalyst" && <DecisionFact label="Initial decision">Denied</DecisionFact>}
        {explanation && <DecisionFact label="Decision reason">{explanation}</DecisionFact>}
        {item.rule_scope && <DecisionFact label="Rule scope">{RULE_SCOPE[item.rule_scope] ?? humanize(item.rule_scope)}</DecisionFact>}
        {item.configured_action && <DecisionFact label="Configured action">{RULE_ACTION[item.configured_action] ?? humanize(item.configured_action)}</DecisionFact>}
        {checker && <DecisionFact label="Checker"><span data-user-content="">{checker}</span></DecisionFact>}
        {item.fallback_reason && <DecisionFact label="Fallback reason"><span data-user-content="">{item.fallback_reason}</span></DecisionFact>}
      </dl>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
        <dl className="flex flex-wrap gap-x-4 gap-y-1 text-xs text-muted-foreground">
          {actor && <div className="flex gap-1"><dt className="font-medium">Decided by</dt><dd>{actor}</dd></div>}
          <div className="flex gap-1"><dt className="font-medium">Run status</dt><dd>{execution || (outcome ? executionFallback : "Awaiting a decision")}</dd></div>
        </dl>
        <div className="flex min-w-0 flex-wrap items-center gap-x-2 sm:ml-auto">
          {item.check_id && <Note className="wrap-anywhere">Check <span className="font-mono" data-user-content="">{item.check_id}</span></Note>}
          {onEvidence && <Button variant="link" size="sm" className="px-0" onClick={onEvidence}>View in Timeline</Button>}
        </div>
      </div>
      {pending && <Note role="status" className="text-secondary-foreground">{SAVED}</Note>}
      {!outcome && (
        <>
          {requiresReason && !pending && <DecisionReasonField disabled={disabled} input={reasonInput} onChange={setReasonInput} />}
          <div className="flex flex-wrap items-center justify-between gap-x-3 gap-y-2">
            <Reference id={item.question_id} />
            {/* The safe answer is the default, on the trailing edge; letting a held action through never is. */}
            <div className="ml-auto flex flex-wrap justify-end gap-2">{answers(requiresReason ? (validDecisionReason(reason) ? reason : null) : "")}</div>
          </div>
        </>
      )}
    </CardBody>
  );
}

/** Human approvals waiting for a response and paged decision history. */
export default function Attention({
  onOpen,
  onReconcile,
}: {
  onOpen: (sessionRef: string, sessionId: string, activity?: TimelineSelection) => void;
  onReconcile: (sessionRef: string) => void;
}) {
  const [provider, setProvider] = useState<string>("");
  const [chosenState, setState] = useState<AttentionState | null>(null);
  const [legacyHistory, setLegacyHistory] = useState(false);
  // Start with the global waiting count shared with the sidebar.
  const waiting = useDocument(chosenState === null ? ["attention"] : null, isAttention);
  const reconciliation = useAttentionReconciliation();
  const defaultState = waiting.doc?.total_items === 0 && reconciliation.pending.size === 0 ? "resolved" : "waiting";
  const state = chosenState ?? defaultState;
  useEffect(() => {
    if (waiting.doc) setState((chosen) => chosen ?? defaultState);
  }, [waiting.doc, defaultState]);
  const base = ["attention", ...(state === "resolved" ? ["--state", "resolved", ...(legacyHistory ? [] : ["--history"])] : []), ...(provider ? ["--provider", provider] : [])];
  const attention = usePagedDocument(base, isAttention, (document) => document.page, HISTORY_SNAPSHOT);
  const answer = useCli();
  const [handoffId, setHandoffId] = useState<string | null>(null);
  const [busyItem, setBusyItem] = useState<string | null>(null);
  const [outdated, setOutdated] = useState(() => new Set<string>());
  const [notice, setNotice] = useState<string | null>(null);
  const attentionDoc = attention.doc;
  const oldHelper = state === "resolved" && !legacyHistory && /flag provided but not defined:\s+-history\b/.test(attention.error ?? "");
  useEffect(() => { if (oldHelper) setLegacyHistory(true); }, [oldHelper]);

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

  /** Runs one decision's CLI answer, then reconciles it out of the waiting list. */
  async function settle(group: AttentionGroup, item: AttentionItem, args: string[]): Promise<boolean> {
    setHandoffId(item.kind === "handoff" ? item.id : null);
    setBusyItem(item.id);
    setNotice(null);
    const out = await answer.run(args);
    setBusyItem(null);
    if (!out || out.kind !== "result" || !out.ok) {
      if (item.kind === "handoff") {
        attention.refresh();
        if (out?.kind === "error" && /rules or checkout changed/i.test(out.message)) {
          setOutdated((ids) => new Set(ids).add(item.id));
          answer.setError("The rules or checkout changed. Choose Review again to check the current work or Dismiss handoff to close this request without approval.");
        } else if (out && out.kind !== "error") {
          answer.setError("Couldn’t save the handoff decision. Check the current request and try again.");
        }
      }
      return false;
    }
    onReconcile(item.session_ref);
    attention.goTo(1);
    await reconciliation.track(group, item, provider);
    return true;
  }

  // A retry can legitimately leave the same item waiting. It isn't a saved answer.
  async function retryVerification(item: AttentionItem) {
    setHandoffId(item.id);
    setBusyItem(item.id);
    setNotice("Verifying the current rules and checkout…");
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
      answer.setError("Couldn’t retry verification. Open the session to check its status.");
      return;
    }
    // The result envelope carries the schema version for the nested session view.
    const fresh = { ...out.body.session, schema_version: out.body.schema_version };
    if (!isSession(fresh) || fresh.session_ref !== item.session_ref) {
      answer.setError("Couldn’t read the updated handoff. Open the session to check its status.");
    } else if (fresh.pending_handoff && !/^[a-f0-9]{64}$/.test(fresh.pending_handoff)) {
      answer.setError("Verification is still incomplete. Check the rules and checkout or return the work for correction.");
    } else {
      if (fresh.pending_handoff === item.question_id) {
        setOutdated((ids) => {
          const next = new Set(ids);
          next.delete(item.id);
          return next;
        });
      }
      setNotice(fresh.pending_handoff ? "Verification finished. Review the outstanding rules before deciding." : "No handoff decision is pending.");
    }
  }

  async function reply(group: AttentionGroup, item: AttentionItem, verdict: "continue" | "stop", reason: string) {
    if (item.action.type !== "answer") return;
    await settle(group, item, ["session", "answer", "--session-ref", item.action.session_ref, ...(reason ? [`--reason=${reason}`] : []), item.action.question_id, verdict]);
  }

  /** Allows a drift pause's exact action once, behind the signed macOS confirmation the CLI shows. */
  async function allowDriftOnce(group: AttentionGroup, item: AttentionItem, reason: string) {
    if (item.action.type !== "allow_drift_once") return;
    const { session_ref, goal_revision, question_id } = item.action;
    if (await settle(group, item, ["session", "drift", "allow-once", "--session-ref", session_ref, "--goal-revision", String(goal_revision), ...(reason ? [`--reason=${reason}`] : []), question_id])) {
      setNotice(DRIFT_ALLOWED);
    }
  }

  const counts = attentionDoc?.provider_counts ?? {};
  const agents = PROVIDERS.filter((name) => (counts[name] ?? 0) > 0);
  // The history limit is measured in findings, so a session can have several
  // entries on the same page. Show its session heading once on that page.
  const groupsBySession = new Map<string, AttentionGroup>();
  for (const group of attentionDoc?.groups ?? []) {
    const existing = groupsBySession.get(group.session_ref);
    groupsBySession.set(group.session_ref, existing ? { ...existing, items: [...existing.items, ...group.items] } : group);
  }
  const groups = [...groupsBySession.values()];
  const visibleItems = new Set(groups.flatMap((group) => group.items.map((item) => item.id)));
  // An answer still reconciling belongs to the waiting list it was answered from.
  const detached = state === "waiting" ? [...reconciliation.pending.values()].filter((record) => !visibleItems.has(record.item.id)) : [];

  const answerButtons = (item: AttentionItem, disabled: boolean, stale: boolean, onAnswer?: (verdict: "continue" | "stop") => void) => (
    <>
      {stale && <Button variant="tertiary" size="sm" onClick={() => void reconciliation.retry(item.id)}>Refresh Again</Button>}
      <Button variant="secondary" size="sm" aria-label={`${ALLOW_ONCE}: ${item.summary}`} onClick={() => onAnswer?.("continue")} disabled={disabled}>{ALLOW_ONCE}</Button>
      <Button variant="primary" size="sm" aria-label={`${KEEP_BLOCKED}: ${item.summary}`} onClick={() => onAnswer?.("stop")} disabled={disabled}>{KEEP_BLOCKED}</Button>
    </>
  );

  /** A drift pause takes no Keep Blocked: unanswered it already stays blocked, and declining is the agent's chat.
   *  Its safe answer, Open Session, stays the default on the trailing edge; Allow Once never is. */
  const answersFor = (group: AttentionGroup, item: AttentionItem, disabled: boolean, stale: boolean, reason: string | null) => {
    const refresh = stale && <Button variant="tertiary" size="sm" onClick={() => void reconciliation.retry(item.id)}>Refresh Again</Button>;
    if (unverifiedHandoff(item) && item.session_ref === group.session_ref && item.action.session_ref === item.session_ref) {
      return <>
        {refresh}
        <Button variant="secondary" size="sm" onClick={() => openGroup(group)}>Open Session</Button>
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
          return <Button variant="secondary" size="sm" onClick={() => openGroup(group)}>Open Session</Button>;
        }
        return <>
          {refresh}
          <Button variant="tertiary" size="sm" disabled={disabled} onClick={() => void settle(group, item, ["session", "dismiss-handoff", session_ref, question_id])}>Dismiss handoff</Button>
          <Button variant="secondary" size="sm" disabled={disabled} onClick={() => void retryVerification(item)}>Review again</Button>
          {!outdated.has(item.id) && <>
            <Button variant="secondary" size="sm" disabled={disabled} onClick={() => void settle(group, item, ["session", "return-handoff", session_ref, question_id])}>Return for correction</Button>
            <Button variant="secondary" size="sm" disabled={disabled} onClick={() => void settle(group, item, ["session", "authorize-handoff", session_ref, question_id])}>Authorize this handoff once</Button>
          </>}
        </>;
      }
      case "allow_drift_once":
        return (
          <>
            {refresh}
            <Button variant="secondary" size="sm" aria-label={`${ALLOW_ONCE}: ${decisionKind(item.kind)}${item.target ? ` ${item.target}` : ""}`}
              onClick={() => { if (reason !== null) void allowDriftOnce(group, item, reason); }} disabled={disabled || reason === null}>{ALLOW_ONCE}</Button>
            <Button variant="primary" size="sm" onClick={() => openGroup(group)}>Open Session</Button>
          </>
        );
      default:
        return <Button variant="secondary" size="sm" onClick={() => openGroup(group)}>Open Session</Button>;
    }
  };

  return (
    <Window
      toolbar={
        <Toolbar title="Decisions" page="attention">
          <SegmentedControl label="Show" tour="attention-show" options={STATES} value={state} onChange={(next) => { setState(next); setNotice(null); answer.setError(null); }} />
          {/* Only worth choosing when decisions span more than one agent, or one is already chosen. */}
          {(agents.length > 1 || provider) && (
            <PopUp
              label="Agent"
              value={provider || "all"}
              onChange={(next) => setProvider(next === "all" ? "" : next)}
              items={[{ value: "all", label: "All Agents" }, ...[...new Set([...agents, ...(provider ? [provider] : [])])].map((name) => ({ value: name, label: toolName(name) }))]}
            />
          )}
        </Toolbar>
      }
    >
      <Page gap="sm">
        {attention.error && !oldHelper && (
          <div className="flex flex-col items-start gap-2">
            <ErrorNote title="Couldn't load decisions" message={attention.error} />
            <Button variant="secondary" size="sm" onClick={attention.refresh}>Refresh Decisions</Button>
          </div>
        )}
        {/* A refreshed list can remove the request before its failure is displayed. */}
        {(!handoffId || !visibleItems.has(handoffId)) && <ErrorNote message={answer.error} />}
        {notice && <div role="status"><Callout tone="brand">{notice}</Callout></div>}
        {!attentionDoc && (!attention.error || oldHelper) && <Loading label="Loading decisions…" />}
        {attentionDoc && attentionDoc.total_groups === 0 && detached.length === 0 && (
          <Card>
            <EmptyState title={state === "waiting" ? "No decisions waiting" : "No resolved decisions"} />
          </Card>
        )}
        {groups.map((group) => (
          <Card key={group.session_ref} label={group.project || `${toolName(group.provider)} session`} tour={state === "waiting" ? "attention-decision" : undefined} title={group.project && <span data-user-content="">{group.project}</span>}>
            <SessionLine group={group} onOpen={() => openGroup(group)} tour={state === "waiting" ? "attention-open-session" : undefined} />
            {group.transfer_review && <CardBody><TransferReviewNotice review={group.transfer_review}
              onOpenGoal={group.transfer_review.status === "pending" ? () => openGroup(group) : undefined} /></CardBody>}
            {group.items.map((item) => {
              if (item.kind === "transfer" && group.transfer_review) return null;
              const pending = reconciliation.pending.get(item.id);
              const disabled = busyItem === item.id || !!pending || busyItem !== null;
              const activityId = item.activity_id;
              return (
                <Decision
                  key={item.id}
                  item={item}
                  handoffError={item.id === handoffId ? answer.error : null}
                  pending={!!pending}
                  onEvidence={activityId ? () => openEvidence(group, item, activityId) : undefined}
                  disabled={disabled}
                  answers={(reason) => answersFor(group, item, disabled, pending?.status === "stale", reason)}
                />
              );
            })}
            {group.remaining_items > 0 && (
              <CardBody className="border-t">
                <Button variant="link" className="px-0" onClick={() => openGroup(group)}>Show {group.remaining_items} More</Button>
              </CardBody>
            )}
          </Card>
        ))}
        {detached.map(({ group, item, status }) => (
          <Card key={`pending-${item.id}`} label={`Reconciling ${group.project || `${toolName(group.provider)} session`}`} title={group.project && <span data-user-content="">{group.project}</span>}>
            <SessionLine group={group} onOpen={() => openGroup(group)} />
            <Decision item={item} pending disabled answers={(reason) => answersFor(group, item, true, status === "stale", reason)} />
          </Card>
        ))}
        {attentionDoc && <Pager page={attentionDoc.page} onPage={attention.goTo} summary={false} />}
      </Page>
    </Window>
  );
}
