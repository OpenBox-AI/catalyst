import { useId, useRef, useState } from "react";
import { cn } from "cn";
import { Checkbox } from "@/components/ui/checkbox";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import { Label } from "@/components/ui/label";
import { RadioGroup, RadioGroupItem } from "@/components/ui/radio-group";
import { Textarea } from "@/components/ui/textarea";
import { Tooltip, TooltipContent, TooltipProvider, TooltipTrigger } from "@/components/ui/tooltip";
import { useApp, useCli, useDevice, useDocument } from "../app-context";
import { isAlignmentPolicy, isSession, type AttentionItem, type ConstraintView, type DriftQuestion, type GoalView, type SessionDoc, type TimelineInstructionFile } from "../cli/types";
import { Callout } from "../ui/callout";
import { Button, Field, RowMenu, type RowAction } from "../ui/controls";
import { Disclosure } from "../ui/disclosure";
import { Icon } from "../ui/icons";
import { CardBody, KeyValue, Note, OPENS, SettingRow, opens, type KeyValueItem } from "../ui/layout";
import { Badge, Card, EmptyState, ErrorNote, Modal, Spinner, clock, humanize, toolName, when } from "../ui/parts";
import { ALLOW_ONCE, DRIFT_ALLOWED, KEEP_BLOCKED, decisionOutcome, driftQuestions, providerReply } from "../ui/sections";
import { HandoffReview } from "./handoff-review";
import { Decision } from "./Attention";
import { readTimeline } from "./SessionActivityDetail";
import SessionProtection from "./SessionProtection";
import { TransferReviewNotice } from "./transfer-review";

/** A dialog the Goal & Rules tab shows: Edit Goal, Add or Edit Session Rule, Protect Files. The session's
 *  toolbar menu and the app's Session menu open them too, so the session page may hold this state. */
export type GoalDialog = { kind: "goal" } | { kind: "rule"; uid?: string } | { kind: "protect" };

/** Rule sources the developer cannot remove from a session, and where each is changed instead. */
const LOCKED: Record<string, string> = {
  org: "Set by your organization. You can’t remove it here.",
  repo: "From this project’s rules. Edit it on the Rules page.",
  group: "From your group; can't be removed here",
};

const ALIGNMENT_LABEL = { off: "Off", inactive: "Off", notify: "Warn", block: "Block" };
const ALIGNMENT_SOURCE_LABEL = new Map([
  ["config", "Configuration"],
  ["managed-invalid", "Your organization’s rules couldn’t be read. Ask your administrator."],
  ["no-goal", "No active goal"],
]);
const SCOPE_FIELDS = [
  { key: "area_paths", label: "Files" },
  { key: "requirements", label: "Must do" },
  { key: "non_goals", label: "Not part of this task" },
] as const;

const RULE_STATUS = {
  Pending: "Catalyst is still working out how to check this rule.",
  "Reminder only": "Catalyst reminds the agent of this rule but doesn’t check it automatically.",
  Checked: "Catalyst checks this rule automatically. Results appear in the timeline.",
  Released: "This rule is no longer active in this session.",
};

function ruleStatus(rule: ConstraintView): keyof typeof RULE_STATUS {
  if (rule.released) return "Released";
  if (!rule.check || rule.check === "pending") return "Pending";
  if (rule.check.startsWith("advisory")) return "Reminder only";
  return "Checked";
}

function SessionRuleRow({ rule, archived, busy, edit, remove }: {
  rule: ConstraintView;
  archived?: boolean;
  busy?: boolean;
  edit?: () => void;
  remove?: () => void;
}) {
  const [helpOpen, setHelpOpen] = useState(false);
  const menu = useRef<HTMLSpanElement>(null);
  const status = ruleStatus(rule);
  const description = RULE_STATUS[status];
  const locked = LOCKED[rule.source];
  const canEdit = !locked && edit && remove;
  const items: RowAction[] = [{ label: "About this status", onSelect: () => setHelpOpen(true) }];
  if (canEdit) {
    items.unshift({ label: "Edit…", shortcut: "↩", onSelect: edit });
    items.push("-", { label: "Remove", description: rule.id, destructive: true, disabled: busy, onSelect: remove });
  }

  return (
    <>
      <SettingRow
        {...(canEdit && opens(edit))}
        className={cn("items-center", canEdit && OPENS)}
        title={<span data-user-content="" className={archived ? "wrap-anywhere" : "block truncate font-normal"} title={archived ? undefined : rule.text}>{rule.text}</span>}
        description={<span className="whitespace-nowrap">{rule.id}</span>}
        control={
          <>
            <Tooltip>
              <TooltipTrigger asChild><span><Badge>{status}</Badge></span></TooltipTrigger>
              <TooltipContent className="max-w-60">{description}</TooltipContent>
            </Tooltip>
            {!archived && locked && <span role="img" aria-label={locked} title={locked} className="text-muted-foreground"><Icon name="lock" size={14} /></span>}
            <span ref={menu}><RowMenu items={items} /></span>
          </>
        }
      />
      <Dialog open={helpOpen} onOpenChange={setHelpOpen}>
        <DialogContent onCloseAutoFocus={(event) => {
          event.preventDefault();
          menu.current?.querySelector("button")?.focus();
        }}>
          <DialogHeader>
            <DialogTitle>{status}</DialogTitle>
            <DialogDescription>{description}</DialogDescription>
          </DialogHeader>
        </DialogContent>
      </Dialog>
    </>
  );
}

/** What a rule's open denial was about and when: the first file it named, or just the action when it named none. */
function denialLine(denial: NonNullable<ConstraintView["denial"]>): string {
  const [first, ...rest] = denial.paths;
  const what = first ? `Denied a change to ${first}${rest.length > 0 ? ` and ${rest.length} more` : ""}` : "Denied an action";
  return `${what} · ${when(denial.at)}`;
}

function goalRevision(goal: GoalView): string {
  return `Version ${goal.revision}`;
}

/** A goal's paths, requirements and what is out of scope, as bulleted lists. The current goal's
 *  requirements need no label: they read as the goal's own bullets. */
function GoalScope({ goal, current = false }: { goal: GoalView; current?: boolean }) {
  return SCOPE_FIELDS.map(({ key, label }) => {
    const values = goal[key];
    if (!values?.length) return null;
    const heading = current && key === "requirements" ? null : current && key === "area_paths" ? "Protected files" : label;
    return (
      <div key={key} className="flex flex-col gap-1 text-sm">
        {heading && <span className="text-xs font-semibold text-muted-foreground">{heading}</span>}
        <ul data-user-content="" className="list-disc pl-5 text-foreground">
          {values.map((value) => <li key={value}>{key === "area_paths" ? <code className="font-mono text-xs wrap-anywhere">{value}</code> : value}</li>)}
        </ul>
      </div>
    );
  });
}

/** How many of the agent's tasks show before the rest go behind "Show all". */
const PLAN_VISIBLE = 5;

/** The agent's own task list, read-only and under the goal: it never widens the goal. Past five tasks
 *  the rest sit behind a disclosure. Nothing renders when the agent has no plan. */
function AgentPlan({ plan }: { plan?: string[] }) {
  const headingId = useId();
  const items = plan?.filter((task) => task.trim() !== "") ?? [];
  if (items.length === 0) return null;
  const list = (tasks: string[], start: number) => (
    <ol data-user-content="" start={start} className="list-decimal pl-5 text-sm text-foreground">
      {tasks.map((task, index) => <li key={start + index} className="py-0.5 wrap-anywhere">{task}</li>)}
    </ol>
  );
  return (
    <div role="group" aria-labelledby={headingId} className="flex flex-col gap-1.5 border-t pt-3">
      <span id={headingId} className="text-xs font-semibold text-muted-foreground">Agent's plan</span>
      <Note>The agent’s own to-do list. Your goal always comes first; the plan can’t add to it.</Note>
      {list(items.slice(0, PLAN_VISIBLE), 1)}
      {items.length > PLAN_VISIBLE && (
        <Disclosure summary={`Show all ${items.length} tasks`}>
          {list(items.slice(PLAN_VISIBLE), PLAN_VISIBLE + 1)}
        </Disclosure>
      )}
    </div>
  );
}

function OffGoalQuestions({ session, busy, onAllowOnce }: { session: SessionDoc; busy: boolean; onAllowOnce: (question: DriftQuestion) => void }) {
  const device = useDevice();
  const questions = driftQuestions(session);
  const legacy = questions === undefined ? session.drift?.pending_question : undefined;
  const resolutions = session.drift?.resolutions?.filter((r) => r.outcome === "applied") ?? [];
  if (!questions?.length && !legacy && !resolutions.length) return null;
  const reply = session.drift_approval ? `Reply in ${toolName(session.tool)} from any device, or allow only this exact action once on this ${device}.` : providerReply(session.tool);

  return (
    <Card title="Off-goal questions" label="Off-goal questions">
      {questions?.map((q) => (
        <SettingRow
          key={q.id}
          title={q.question}
          description={<time dateTime={q.at}>{when(q.at)}</time>}
          control={session.drift_approval && (
            <Button variant="secondary" size="sm" onClick={() => onAllowOnce(q)} disabled={busy}>
              {busy && <Spinner />}
              {busy ? "Confirming…" : ALLOW_ONCE}
            </Button>
          )}
        >
          <div className="flex flex-col gap-0.5 pt-0.5 text-xs text-muted-foreground">
            {q.paths?.map((path) => <code key={path} data-user-content="" className="font-mono wrap-anywhere">{path}</code>)}
            <span className="text-secondary-foreground">{reply}</span>
          </div>
        </SettingRow>
      ))}
      {legacy && <SettingRow title={legacy} description={<span className="text-secondary-foreground">{providerReply(session.tool)}</span>} />}
      {resolutions.map((r) => (
        <SettingRow key={r.id} title={decisionOutcome(r.form).label} description={<time dateTime={r.at}>{when(r.at)}</time>} />
      ))}
    </Card>
  );
}

/** Intent capture worth a line: still reading, failed, or waiting for a plan path. Captured says nothing. */
function intentNote(session: SessionDoc): string | null {
  const intent = session.intent_capture;
  if (!intent || intent.status === "applied") return null;
  if (intent.status === "pending") return "Working out your goal…";
  if (intent.status === "unavailable") return "Catalyst couldn’t work out your goal.";
  return `In ${toolName(session.tool)}, tell it where your plan file is.`;
}

/** "Claude Code · claude-opus-5-5 · high" from the checker pinned for the session; null when none is recorded. */
function checkedWith(inference: unknown): string | null {
  if (typeof inference !== "object" || inference === null) return null;
  const { provider, model, effort } = inference as Record<string, unknown>;
  if (typeof provider !== "string" || typeof model !== "string" || provider.trim() === "" || model.trim() === "") return null;
  return [toolName(provider), model, typeof effort === "string" && effort.trim() ? effort : null].filter(Boolean).join(" · ");
}

/** The instruction files a session loaded at start, read from its timeline once Technical details is
 *  first opened. A read that fails leaves the row out and is tried again on the next open. */
function useInstructionFiles(sessionRef: string | undefined) {
  const { runCli } = useApp();
  const [loaded, setLoaded] = useState<{ sessionRef: string; files: TimelineInstructionFile[] } | null>(null);
  const reading = useRef<string | null>(null);
  const load = () => {
    if (!sessionRef || loaded?.sessionRef === sessionRef || reading.current === sessionRef) return;
    reading.current = sessionRef;
    void readTimeline(runCli, ["timeline", "--session-ref", sessionRef], "list", sessionRef)
      .then((doc) => { if (doc.mode === "list") setLoaded({ sessionRef, files: doc.session.instruction_files }); })
      .catch(() => undefined)
      .finally(() => { if (reading.current === sessionRef) reading.current = null; });
  };
  return { files: loaded && loaded.sessionRef === sessionRef ? loaded.files : [], load };
}

type AckKind = "exception" | "wrong";

/**
 * A session's Goal & Rules tab: anything waiting on the developer first (decisions, off-goal
 * questions, lost state), then the Goal, the session's Rules, the blocks to answer, Protected Files,
 * and Technical details. Edit Goal, the rule dialogs and Protect Files are Modals; `dialog` and
 * `onDialog` let the session page open them from its menus (they are held here when not given).
 */
export default function SessionGoal({ sessionId, sessionRef, onChange, dialog: shown, onDialog, readOnly }: { sessionId: string; sessionRef?: string; onChange?: () => void; dialog?: GoalDialog | null; onDialog?: (dialog: GoalDialog | null) => void; readOnly?: boolean }) {
  const detailArgs = sessionRef ? ["session", "show", "--session-ref", sessionRef] : ["session", "show", "--session", sessionId];
  const session = useDocument(detailArgs, isSession);
  const live = !readOnly && session.doc && !session.doc.archived;
  const pending = live && session.doc?.constraints.some((rule) => ruleStatus(rule) === "Pending");
  // Keep the regular subscription while toggling the short polling interval.
  useDocument(pending ? detailArgs : null, isSession, undefined, 2_000);
  const { documents, platform } = useApp();
  const act = useCli();
  const [own, setOwn] = useState<GoalDialog | null>(null);
  const dialog = shown !== undefined ? shown : own;
  const setDialog = onDialog ?? setOwn;
  const [draft, setDraft] = useState("");
  const [ackIds, setAckIds] = useState<Set<string>>(new Set());
  const [ackKind, setAckKind] = useState<AckKind | null>(null);
  const [ackReason, setAckReason] = useState("");
  const [pendingQuestions, setPendingQuestions] = useState<Set<string>>(new Set());
  const [driftNotice, setDriftNotice] = useState<string | null>(null);
  const [opened, setOpened] = useState<GoalDialog | null>(null);
  const ruleId = useId();
  const reasonId = useId();
  const s = session.doc;
  const instructions = useInstructionFiles(s?.session_ref);
  const flag = ["--session", s?.session_id ?? sessionId];

  async function run(verb: string[], positional: string[] = []) {
    const out = await act.run(["session", ...verb, ...flag, ...positional]);
    if (out && out.kind === "result" && out.ok) {
      session.reload();
      onChange?.();
      return true;
    }
    return false;
  }

  async function answerQuestion(question: AttentionItem, verdict: "continue" | "stop", reason: string) {
    if (question.action.type !== "answer") return;
    const out = await act.run(["session", "answer", "--session-ref", question.action.session_ref, ...(reason ? [`--reason=${reason}`] : []), question.action.question_id, verdict]);
    if (out && out.kind === "result" && out.ok) {
      setPendingQuestions((current) => new Set(current).add(question.id));
      onChange?.();
      await reconcileQuestion(question);
    }
  }

  async function reconcileQuestion(question: AttentionItem) {
    const fresh = await documents.load(detailArgs, isSession);
    if (fresh && !fresh.questions?.some((candidate) => candidate.id === question.id)) {
      setPendingQuestions((current) => {
        const next = new Set(current);
        next.delete(question.id);
        return next;
      });
    }
  }

  async function allowDriftOnce(question: DriftQuestion) {
    setDriftNotice(null);
    const out = await act.run(["session", "drift", "allow-once", "--session-ref", s!.session_ref, "--goal-revision", String(question.goal_revision), question.id]);
    if (out && out.kind === "result" && out.ok) {
      setDriftNotice(DRIFT_ALLOWED);
      session.reload();
      onChange?.();
    }
  }

  if (!s) return session.error ? <ErrorNote title="Couldn't load this session" message={session.error} /> : <ErrorNote message={act.error} />;

  if (readOnly || s.archived) {
    return <>
      <Callout tone="brand">This is a restored record of a previous session.</Callout>
      <Card title="Goal" label="Goal">
        <CardBody className="flex flex-col gap-3">
          <p data-user-content="" className="text-sm wrap-anywhere">{s.goal.text || "No goal recorded."}</p>
          <GoalScope goal={s.goal} />
          <AgentPlan plan={s.agent_plan} />
          {!!s.goal_history?.length && <Disclosure summary="Previous goals" contentClassName="flex flex-col">
            {s.goal_history.map((prior) => <div key={prior.revision} className="grid gap-1 border-t py-3 text-sm">
              <p data-user-content="" className="wrap-anywhere">{prior.text}</p>
              <Note>{goalRevision(prior)}</Note>
              <GoalScope goal={prior} />
            </div>)}
          </Disclosure>}
        </CardBody>
      </Card>
      <TooltipProvider>
        <Card title="Rules" label="Rules">
          {s.constraints.length === 0 && <EmptyState title="No rules for this session" />}
          {s.constraints.map((rule) => <SessionRuleRow key={rule.uid} rule={rule} archived />)}
        </Card>
      </TooltipProvider>
    </>;
  }

  const policy = isAlignmentPolicy(s.alignment_policy) ? s.alignment_policy : null;
  const active = s.constraints.filter((c) => !c.released);
  const orgBlocks = s.org_blocks ?? [];
  // Rule blocks (O-n) still waiting for an answer the developer can give.
  const answerable = orgBlocks.filter((b) => !b.answer && b.replies.length > 0);
  // A rule is answerable only while it has an open denial; one that blocked nothing has nothing to answer.
  const ackChoices = [
    ...active.flatMap((c) => (c.denial ? [{ key: c.uid, id: c.id, label: c.text, detail: denialLine(c.denial) }] : [])),
    ...answerable.map((b) => ({ key: b.id, id: b.id, label: b.path ? `${b.label} · ${b.path}` : b.label, detail: undefined })),
  ];
  const ackReady = ackIds.size > 0 && ackKind !== null && ackReason.trim() !== "";
  // The goal is OpenBox's reading of your latest intent: each prompt can refine or replace it.
  const goal = s.goal;
  const released = goal.status === "released";
  const hasGoal = goal.text.trim() !== "" && !released;
  // As the CLI reads it: only a goal from the prompts is not yours, so one with no recorded source is.
  const setByYou = goal.source !== "extracted";
  const checker = checkedWith(s.inference);
  const editing = dialog?.kind === "rule" && dialog.uid ? active.find((c) => c.uid === dialog.uid) : undefined;
  const note = intentNote(s);

  // A dialog opens on its own text: the goal, the rule being edited, or nothing for a new rule.
  if (dialog !== opened) {
    setOpened(dialog);
    if (dialog?.kind === "goal") setDraft(hasGoal ? goal.text : "");
    else if (dialog?.kind === "rule") setDraft(editing?.text ?? "");
  }
  const close = () => setDialog(null);

  const saveGoal = async () => {
    if (await run(["goal", "set"], [draft.trim()])) close();
  };
  // A session rule has no edit verb: the new text goes in first, then the old rule comes out, so a
  // refused removal leaves both rather than neither.
  const saveRule = async () => {
    const text = draft.trim();
    if (!text) return;
    if (!(await run(["constraint", "add"], [text]))) return;
    if (editing && !(await run(["constraint", "remove"], [editing.id]))) return;
    platform.track("rule_changed", { action: editing ? "edited" : "created" });
    close();
  };

  const technical: KeyValueItem[] = [
    { label: "Project", value: s.project_root, mono: true },
    { label: "Session", value: s.session_id, mono: true },
    { label: "Goal revision", value: String(goal.revision) },
    ...(policy ? [{ label: "Goal checks", value: [ALIGNMENT_LABEL[s.advisory_only && policy.mode === "block" ? "notify" : policy.mode], ALIGNMENT_SOURCE_LABEL.get(policy.source) ?? humanize(policy.source), when(policy.observed_at), policy.commit && `hook build ${policy.commit.slice(0, 7)}`].filter(Boolean).join(" · ") }] : []),
    ...(checker ? [{ label: "Checked with", value: checker }] : []),
    ...(instructions.files.length ? [{ label: "Instruction files", value: <span className="flex flex-col gap-1">{instructions.files.map((f) => <span key={f.path} className="font-mono text-xs wrap-anywhere">{f.path}</span>)}</span> }] : []),
  ];

  return (
    <>
      <ErrorNote title="Couldn't refresh this session" message={session.error} />
      {s.transfer_review && <TransferReviewNotice review={s.transfer_review} />}
      {(s.readiness_complete !== undefined || s.rule_reviews || !!s.retired_violations?.length || s.pending_handoff || !!s.tracked_rules?.length) && (
        <Card title="Ready to hand over?" label="Ready to hand over?">
          <CardBody className="flex flex-col gap-2">
            {s.pending_handoff && <Note className="text-sm text-foreground">{s.pending_handoff === "unverified"
              ? "A handover is waiting. Catalyst couldn’t check the work against your rules. Open Decisions to try again or send it back."
              : "Review the outstanding rules in Decisions, then return the work for correction or authorise this handover once."}</Note>}
            <HandoffReview key={s.session_ref} reviews={s.rule_reviews} tracked={s.tracked_rules} binding={s.pending_handoff}
              readiness={{ complete: s.readiness_complete, retired: s.retired_violations, stale: !!(session.error || s.recovery || s.history_gap) }} />
            <Note>Last check {s.readiness_checked_at
              ? <time dateTime={s.readiness_checked_at}>{when(s.readiness_checked_at)}</time>
              : "unavailable"}. Catalyst checks the current work again before handover.</Note>
          </CardBody>
        </Card>
      )}
      {(s.recovery || s.history_gap) && (
        <Callout
          tone="warn"
          title="Some of this chat’s history is missing"
          action={<Button variant="secondary" size="sm" onClick={() => void run(["recover"])} disabled={act.busy}>OK</Button>}
        >
          {s.history_gap ? `${humanize(s.history_gap)}.` : null}
        </Callout>
      )}
      {driftNotice && <div role="status"><Callout tone="brand">{driftNotice}</Callout></div>}
      {!!s.questions?.length && (
        <Card title="Decisions" label="Decisions" tour="session-decisions">
          {s.questions.map((question) => {
            const pending = pendingQuestions.has(question.id);
            const disabled = act.busy || pending;
            return (
              <Decision
                key={question.id}
                item={question}
                pending={pending}
                disabled={disabled}
                answers={(reason) => question.action.type === "answer" && (
                  <>
                    {pending && <Button variant="tertiary" size="sm" onClick={() => void reconcileQuestion(question)}>Refresh again</Button>}
                    <Button variant="secondary" size="sm" aria-label={`${ALLOW_ONCE}: ${question.summary}`} onClick={() => { if (reason !== null) void answerQuestion(question, "continue", reason); }} disabled={disabled || reason === null}>{ALLOW_ONCE}</Button>
                    <Button variant="primary" size="sm" aria-label={`${KEEP_BLOCKED}: ${question.summary}`} onClick={() => { if (reason !== null) void answerQuestion(question, "stop", reason); }} disabled={disabled || reason === null}>{KEEP_BLOCKED}</Button>
                  </>
                )}
              />
            );
          })}
        </Card>
      )}
      <OffGoalQuestions session={s} busy={act.busy} onAllowOnce={(question) => void allowDriftOnce(question)} />

      <Card title="Goal" label="Goal" tour="session-goal" right={<Button size="sm" variant="secondary" onClick={() => setDialog({ kind: "goal" })} disabled={act.busy}>{hasGoal ? "Edit goal…" : "Set goal…"}</Button>}>
        <CardBody className="flex flex-col gap-3">
          {note && <Note>{note}</Note>}
          {/* A goal read from the prompts is Catalyst's guess, said as one, with the way to correct it. */}
          {hasGoal && !setByYou ? (
            <div className="flex flex-wrap items-start justify-between gap-2">
              <p className="min-w-0 flex-1 text-sm wrap-anywhere text-foreground">We think you want: <span data-user-content="">{goal.text}</span></p>
              <Button size="sm" variant="tertiary" onClick={() => setDialog({ kind: "goal" })} disabled={act.busy}>That’s not right</Button>
            </div>
          ) : (
            <p className="text-sm wrap-anywhere text-foreground">
              {hasGoal ? <span data-user-content="">{goal.text}</span> : released ? "Not checking a goal until you give a new task." : "No goal yet."}
            </p>
          )}
          {hasGoal && <GoalScope goal={goal} current />}
          {hasGoal && (
            <Note>
              {setByYou ? "Set by you" : "Read from your prompt"}
              {goal.status === "complete" && " · Done"}
              {goal.updated_at && ` · updated ${when(goal.updated_at)}`}
            </Note>
          )}
          <AgentPlan plan={s.agent_plan} />
          {!!s.goal_history?.length && (
            <Disclosure summary="Previous goals" contentClassName="flex flex-col">
              {s.goal_history.map((prior) => (
                <div key={prior.revision} className="flex flex-col gap-1 border-t py-3 text-sm">
                  <div data-user-content="" className="wrap-anywhere">{prior.text}</div>
                  <Note>{goalRevision(prior)}</Note>
                  <GoalScope goal={prior} />
                </div>
              ))}
            </Disclosure>
          )}
        </CardBody>
      </Card>

      <TooltipProvider>
        <Card title="Rules" label="Rules" right={<Button size="sm" variant="secondary" onClick={() => setDialog({ kind: "rule" })} disabled={act.busy}><Icon name="plus" size={16} />Add rule</Button>}>
          {active.length === 0 && <EmptyState title="No rules for this session" />}
          {active.map((rule) => (
            <SessionRuleRow
              key={rule.uid}
              rule={rule}
              busy={act.busy}
              edit={() => setDialog({ kind: "rule", uid: rule.uid })}
              remove={() => void run(["constraint", "remove"], [rule.id])}
            />
          ))}
        </Card>
      </TooltipProvider>

      {orgBlocks.length > 0 && (
        <Card title="Rule blocks" label="Rule blocks">
          {orgBlocks.map((b) => (
            <SettingRow
              key={b.id}
              className="items-center"
              title={<span data-user-content="" className="block truncate font-normal">{b.label}</span>}
              description={<span data-user-content="" className="block truncate font-mono">{humanize(b.result)}{b.path ? ` at ${b.path}` : ""}</span>}
              control={
                <>
                  {b.answer ? <Badge>Answered: {humanize(b.answer)}</Badge> : b.replies.length > 0 ? <Badge tone="warn">Waiting for you</Badge> : <Badge>Blocked</Badge>}
                  <time dateTime={b.at} className="w-16 text-right text-xs text-muted-foreground tabular-nums">{clock(b.at)}</time>
                </>
              }
            />
          ))}
        </Card>
      )}

      {ackChoices.length > 0 && (
        <Card title="Answer a block" label="Answer a block">
          <CardBody className="flex flex-col gap-4">
            <div role="group" aria-label="Blocks waiting for you" className="flex flex-col gap-3">
              {ackChoices.map((c) => (
                <Label key={c.key} className="cursor-pointer font-normal wrap-anywhere">
                  <Checkbox
                    checked={ackIds.has(c.id)}
                    onCheckedChange={(checked) =>
                      setAckIds((set) => {
                        const next = new Set(set);
                        if (checked === true) next.add(c.id);
                        else next.delete(c.id);
                        return next;
                      })
                    }
                  />
                  <span className="flex flex-col gap-0.5">
                    <span data-user-content="">{c.label}</span>
                    {c.detail && <span className="text-xs text-muted-foreground">{c.detail}</span>}
                  </span>
                </Label>
              ))}
            </div>
            <RadioGroup aria-label="Answer" value={ackKind ?? ""} onValueChange={(value) => setAckKind(value as AckKind)} className="flex flex-wrap gap-x-6 gap-y-2">
              {([["exception", "Allow as an exception"], ["wrong", "This block is wrong"]] as const).map(([value, label]) => (
                <Label key={value} className="cursor-pointer font-normal">
                  <RadioGroupItem value={value} aria-label={label} />
                  {label}
                </Label>
              ))}
            </RadioGroup>
            <Field label="Reason" htmlFor={reasonId}>
              <Textarea id={reasonId} placeholder="Required" value={ackReason} onChange={(e) => setAckReason(e.target.value)} />
            </Field>
            <div className="flex justify-end">
              <Button
                variant="primary"
                size="sm"
                onClick={() =>
                  ackKind &&
                  void run(["ack"], [...ackIds, ackKind, ackReason.trim()]).then((ok) => {
                    if (ok) {
                      setAckIds(new Set());
                      setAckReason("");
                      setAckKind(null);
                    }
                  })
                }
                disabled={act.busy || !ackReady}
              >
                Send answer
              </Button>
            </div>
          </CardBody>
        </Card>
      )}

      <SessionProtection
        key={`${s.session_ref}:${JSON.stringify(s.protection)}`}
        value={s.protection}
        sessionRef={s.session_ref}
        adding={dialog?.kind === "protect"}
        onAdding={(adding) => setDialog(adding ? { kind: "protect" } : null)}
        onChange={() => { session.reload(); onChange?.(); }}
      />

      <Disclosure summary="Technical details" onOpenChange={(open) => { if (open) instructions.load(); }}>
        <KeyValue className="select-text" items={technical} />
      </Disclosure>

      {!dialog && <ErrorNote message={act.error} />}

      {dialog?.kind === "goal" && (
        <Modal
          label="Edit goal"
          title="Edit goal"
          actions={
            <>
              <Button variant="secondary" onClick={close} disabled={act.busy}>Cancel</Button>
              <Button variant="primary" disabled={act.busy || !draft.trim() || (hasGoal && draft.trim() === goal.text)} onClick={() => void saveGoal()}>Save</Button>
            </>
          }
        >
          <Textarea value={draft} onChange={(e) => setDraft(e.target.value)} rows={4} aria-label="Goal" autoFocus />
          <ErrorNote message={act.error} />
        </Modal>
      )}
      {dialog?.kind === "rule" && (
        <Modal
          label={editing ? "Edit rule for this chat" : "Add rule for this chat"}
          title={editing ? "Edit rule for this chat" : "Add rule for this chat"}
          actions={
            <>
              <Button variant="secondary" onClick={close} disabled={act.busy}>Cancel</Button>
              <Button variant="primary" disabled={act.busy || !draft.trim() || (!!editing && draft.trim() === editing.text)} onClick={() => void saveRule()}>{editing ? "Save" : "Add rule"}</Button>
            </>
          }
        >
          <Field label="Rule" htmlFor={ruleId}>
            <Textarea id={ruleId} value={draft} onChange={(e) => setDraft(e.target.value)} placeholder="For example: Don’t change package.json" rows={3} autoFocus />
          </Field>
          <ErrorNote message={act.error} />
        </Modal>
      )}
    </>
  );
}
