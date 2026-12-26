import { useEffect, useState } from "react";
import { Dialog, DialogContent, DialogTitle } from "@/components/ui/dialog";
import { useApp, useDevice, type RunCli } from "../app-context";
import { isTimeline, type TimelineActivityDoc, type TimelineContent, type TimelineDoc, type TimelineEvidence, type TimelineGovernance, type TimelineItem } from "../cli/types";
import { Button } from "../ui/controls";
import { Icon } from "../ui/icons";
import { Heading, Note, Stack } from "../ui/layout";
import { ErrorNote, Loading, when } from "../ui/parts";
import { PreserveEvidence } from "./EvidenceArchive";
import { OccurrenceList } from "./mark-wrong";
import { reviewReason, type TimelineSelection } from "./SessionActivityList";
import { type Agent, commandNotice, decide, emittedAllow, executionText, CapturedText, findingTrigger, goalCheckText, HoldOutcomeDetails, StatusMark, statusOf, TOOL_OUTPUT_FINDING } from "./timeline-actions";

const failureText: Record<string, string> = {
  snapshot_expired: "This is out of date. Refresh to see the latest.",
  evidence_unreadable: "The stored evidence could not be read. Retry or refresh the view.",
  index_unavailable: "Catalyst couldn’t load this chat’s history. Try again.",
  response_too_large: "There’s too much to show at once. Search for something narrower, or choose Use previews.",
  query_budget_exceeded: "This chat has a lot of history and took too long to load. Try again.",
  activity_not_found: "This activity is no longer available in the current view.",
  evidence_not_found: "This evidence is not available in the selected view.",
  upgrade_required: "Update Catalyst to see this chat’s history.",
  app_upgrade_required: "Update the Catalyst app to use the session timeline.",
  invalid_query: "That search is too long. Try a shorter one.",
  invalid_snapshot: "This may be out of date. Refresh to see the latest.",
};
const UPGRADES = ["upgrade_required", "app_upgrade_required"];
export class TimelineReadError extends Error {
  /** `snapshot` is the older CLI's view, still readable as Raw trace when only the list is newer. */
  constructor(readonly code: string, readonly snapshot?: string) { super(failureText[code] ?? "The timeline could not be read. Retry the request."); }
}
export function timelineError(error: unknown): TimelineReadError {
  return error instanceof TimelineReadError ? error : new TimelineReadError("read_failed");
}
export async function readTimeline(runCli: RunCli, args: string[], mode: TimelineDoc["mode"], sessionRef: string, snapshot?: string, stdin?: Record<string, unknown>): Promise<TimelineDoc> {
  const out = await runCli(args, stdin).done;
  if (out.kind === "error") throw new TimelineReadError(out.code, out.session_ref === sessionRef ? out.snapshot : undefined);
  if (out.kind !== "document" || !isTimeline(out.body) || out.body.mode !== mode) throw new TimelineReadError("upgrade_required");
  if (out.body.session_ref !== sessionRef || (snapshot && (!("snapshot" in out.body) || out.body.snapshot !== snapshot))) throw new TimelineReadError("invalid_snapshot");
  return out.body;
}
export function TimelineFailure({ error, onRetry, onRefresh, onPreviews }: { error: TimelineReadError | null; onRetry: () => void; onRefresh: () => void; onPreviews?: () => void }) {
  if (!error) return null;
  if (error.code === "response_too_large" && onPreviews) return <Stack gap="sm" className="items-start"><ErrorNote message={error.message} /><Button variant="secondary" size="sm" onClick={onPreviews}>Use previews</Button></Stack>;
  const refresh = error.code === "snapshot_expired" || error.code === "invalid_snapshot";
  return <Stack gap="sm" className="items-start"><ErrorNote message={error.message} />{!UPGRADES.includes(error.code) && <Button variant="secondary" size="sm" onClick={refresh ? onRefresh : onRetry}>{refresh ? "Refresh" : "Retry"}</Button>}</Stack>;
}
/** A captured field or record: the design system's snippet block, bounded in height, wrapping
 *  anywhere so long captured content never widens the modal. */
const SNIPPET = "max-h-70 w-full max-w-full overflow-auto rounded-md bg-snippet p-3 font-mono text-xs whitespace-pre-wrap wrap-anywhere text-snippet-foreground";
const FIELD = "flex min-w-0 flex-col gap-2";
const SECTION = "flex min-w-0 flex-col gap-3";
/** Every section after the first is ruled off from the one above it. */
const RULED = `${SECTION} border-t pt-5`;

export function EvidenceRecord({ evidence }: { evidence: TimelineEvidence }) {
  return <section className={FIELD} aria-label="Evidence record">
    <Heading level={5}>{evidence.record.stage}</Heading>
    <Note>{evidence.record.provider ?? "Agent didn’t say"} · {when(evidence.record.ts)}</Note>
    {evidence.record.err && <p className="text-sm">{evidence.record.err}</p>}
    {evidence.representation.truncated && <Note>Shortened to fit.</Note>}
    <pre data-slot="captured-content" className={SNIPPET}>{JSON.stringify(evidence.record, null, 2)}</pre>
  </section>;
}
export function EvidenceDetail({ sessionRef, snapshot, evidenceId, onRefresh }: { sessionRef: string; snapshot: string; evidenceId: string; onRefresh: () => void }) {
  const { runCli } = useApp();
  const [data, setData] = useState<TimelineEvidence | null>(null);
  const [error, setError] = useState<TimelineReadError | null>(null);
  const [revision, retry] = useState(0);
  const [bodies, setBodies] = useState(false);
  useEffect(() => {
    let live = true; setError(null);
    void readTimeline(runCli, ["timeline", "--session-ref", sessionRef, "--snapshot", snapshot, "--evidence-id", evidenceId, ...(bodies ? ["--bodies"] : [])], "evidence", sessionRef, snapshot).then((doc) => {
      if (doc.mode !== "evidence" || doc.evidence.evidence_id !== evidenceId) throw new TimelineReadError("evidence_not_found");
      if (live) setData(doc.evidence);
    }).catch((e: unknown) => { if (live) setError(timelineError(e)); });
    return () => { live = false; };
  }, [runCli, sessionRef, snapshot, evidenceId, bodies, revision]);
  return <><TimelineFailure error={error} onRetry={() => retry((n) => n + 1)} onRefresh={onRefresh} onPreviews={bodies ? () => setBodies(false) : undefined} />{!data && !error && <Loading label="Loading evidence…" lines={2} />}{data && <EvidenceRecord evidence={data} />}{data?.representation.truncated && !bodies && <div><Button variant="secondary" size="sm" onClick={() => setBodies(true)}>Show everything</Button></div>}</>;
}

/** Claim a refusal only for a complete write that applied a block or halt. */
function plainCheck(check: TimelineGovernance, activity: TimelineItem, agent: Agent): string {
  const who = check.source === "safety" ? "a Catalyst safety check" : check.source === "local_constraints" ? "this chat’s rules" : "your rules";
  const Who = who.charAt(0).toUpperCase() + who.slice(1);
  const applied = decide(check.applied);
  const reached = activity.status !== "conflicting" && activity.status !== "block_not_applied" &&
    check.emitted && check.refused && check.write_state === "complete" && (applied === "block" || applied === "halt");
  switch (decide(check.verdict)) {
    case "block":
      if (activity.hold_outcome?.source === "catalyst" && reached) return "Catalyst denied the original attempt.";
      if (activity.hold_outcome && check.source === "personal_warn" && reached) return "Catalyst paused this so you could decide.";
      return reached ? `Blocked by ${who}. ${agent.name} got the message, so this didn’t run.` : `${Who} blocked this, but we can’t confirm ${agent.name} stopped. Check the result below.`;
    case "halt": return reached ? `Stopped by ${who}. ${agent.name} got the message, so this didn’t run.` : `${Who} stopped this, but we can’t confirm ${agent.name} stopped. Check the result below.`;
    case "warn": return `Warning from ${who}.`;
    case "hold": return `Held for ${activity.hold_outcome ? "a decision" : "your approval"} by ${who}.`;
    case "allow": return `Allowed by ${who}.`;
    case "not_checked": return `${Who} couldn’t decide on this one.`;
    case "unknown": return "Catalyst made a decision this version of the app can’t show. Update Catalyst to see it.";
  }
}
const capturedValue = (field: TimelineContent | undefined) => (field?.state === "captured" ? field.value ?? "" : undefined);
/** A captured reason as the tail of a sentence: trimmed, without its own closing full stop. */
const reasonText = (reason: string | undefined) => reason?.trim().replace(/\.$/, "") ?? "";
/** The verdicts whose reason a developer needs: OpenBox stopped, held or warned about the action, or a
 *  check could not decide on it. */
const EXPLAINED = new Set(["block", "halt", "hold", "warn", "not_checked"]);

/** One captured field: its name (left out where the section's own heading already names it), the
 *  captured text, and what was cut or redacted. */
function CapturedField({ name, field, shortened, tool }: { tool?: string; name?: string; field: TimelineContent; shortened?: boolean }) {
  return <section className={FIELD}>{name && <Heading level={5}>{name}</Heading>}
    <CapturedText value={field.value ?? ""} tool={tool} className={SNIPPET} slot="captured-content" />
    {field.redacted && <Note>Secrets were removed before saving.</Note>}
    {field.truncated && <Note>The source was truncated when recorded.</Note>}
    {shortened && <Note>Preview shortened for display; the stored source may contain more.</Note>}
  </section>;
}

type DetailBodyProps = { sessionRef: string; snapshot: string; data: TimelineActivityDoc; selection: TimelineSelection; agent: Agent; bodies: boolean; busy: boolean; onBodies: () => void; onOpenGoal?: () => void; onMarkedWrong?: (activityId: string, occurrenceId: string) => void };

function DetailBody({ sessionRef, snapshot, data, selection, agent, bodies, busy, onBodies, onOpenGoal, onMarkedWrong }: DetailBodyProps) {
  const { activity, content } = data;
  const device = useDevice();
  const checks = [...new Set(data.checks.map((check) => plainCheck(check, activity, agent)))];
  const findings = activity.findings ?? [];
  const outputFinding = findings.some((finding) => finding.tool_output);
  const denied = activity.status === "denied";
  const reason = reasonText(capturedValue(content.reason) || activity.check_reason);
  // The agent's own refusal already carries its reason in its sentence; say it once.
  const checkReason = !denied && reason !== "" && (activity.status === "not_checked" || activity.status === "warning" || data.checks.some((check) => EXPLAINED.has(decide(check.verdict))));
  // The list may have read a judgement the activity read did not: either says where it stands.
  const goalCheck = activity.goal_check ?? selection.goalCheck;
  const input = activity.kind === "tool" ? content.input : content.input ?? content.prompt;
  const fields = ([["Input", input], ["Output", content.output]] as const).flatMap(([name, field]) => (field?.state === "captured" ? [{ name, field, key: field === content.prompt ? "prompt" : name.toLowerCase() }] : []));
  const captureOff = [content.input, content.output, content.prompt].some((field) => field?.state === "capture_disabled");
  const notice = commandNotice(activity, input);
  const inputOutput = fields.length > 0 || captureOff || !!notice;
  // What the agent showed the developer mid-turn: a message the conversation cut opens here.
  const message = content.message?.state === "captured" || content.message?.state === "capture_disabled" ? content.message : undefined;
  const truncated = Object.values(data.representation_truncated ?? {}).some(Boolean);
  // One button reads every field in full; it closes the last section that shows captured text.
  const loadFull = !bodies && truncated && <div><Button variant="secondary" size="sm" disabled={busy} onClick={onBodies}>Load full content</Button></div>;
  return <>
    {(checks.length > 0 || findings.length > 0 || denied || selection.review || goalCheck) && <section className={RULED}><Heading level={4}>Catalyst checks</Heading>
      {checks.map((sentence) => <p key={sentence} className="text-sm">{sentence}</p>)}
      {outputFinding && <p className="text-sm">{TOOL_OUTPUT_FINDING}</p>}
      {findings.length > 0 && <p data-slot="finding-trigger" className="text-sm wrap-anywhere">Trigger{" "}{[...new Set(findings.map(findingTrigger))].join(", ")}</p>}
      {activity.status === "not_checked" && activity.check_reason && reasonText(activity.check_reason) !== reason && <p className="text-sm">{activity.check_reason}</p>}
      {checkReason && <p data-slot="check-reason" className="text-sm whitespace-pre-wrap wrap-anywhere">Reason: {reason}.</p>}
      {activity.kind === "tool" && activity.status === "not_checked" && <p className="text-sm">
        {data.checks.some(emittedAllow) && "Catalyst allowed this. "}{executionText[activity.execution]}
      </p>}
      {goalCheck && <p data-slot="goal-check" className="text-sm text-muted-foreground">{goalCheckText(goalCheck)}</p>}
      {denied && <p className="text-sm">Catalyst did not decide this one: {agent.product} refused it itself.{reason ? ` Reason: ${reason}.` : ""}</p>}
      {selection.review && <p className="text-sm">{selection.label}{selection.review.reason ? ` because ${reviewReason(selection.review.reason, agent)}` : ""}.</p>}
      {onOpenGoal && data.checks.some((check) => check.source === "local_constraints") && <div><Button variant="link" className="h-auto px-0" onClick={onOpenGoal}>Open Goal & rules</Button></div>}
    </section>}
    {activity.hold_outcome && <section className={RULED}><Heading level={4}>What happened after the pause</Heading>
      <HoldOutcomeDetails outcome={activity.hold_outcome} />
    </section>}
    {data.occurrences?.length ? <section data-slot="detail-occurrences" className={RULED}><Heading level={4}>Was it wrong?</Heading>
      <Note>If a check shouldn’t have stopped this, mark it wrong. Your answer stays on this {device}.</Note>
      <OccurrenceList occurrences={data.occurrences} onMarked={(id) => onMarkedWrong?.(selection.id, id)} />
    </section> : null}
    {message && <section className={RULED}><Heading level={4}>Message</Heading>
      {message.state === "captured" ? <CapturedField field={message} shortened={data.representation_truncated?.message} /> : <Note>Not saved — turn on Save prompts and commands in Settings › Privacy</Note>}
      {!inputOutput && loadFull}
    </section>}
    {inputOutput && <section className={RULED}><Heading level={4}>Input and output</Heading>
      {notice && <section className={FIELD}><Heading level={5}>Input</Heading><Note>{notice}</Note></section>}
      {fields.map(({ name, field, key }) => <CapturedField key={name} name={name} field={field} tool={key === "input" ? activity.tool : undefined} shortened={data.representation_truncated?.[key]} />)}
      {!notice && fields.length === 0 && <Note>Not saved — turn on Save prompts and commands in Settings › Privacy</Note>}
      {loadFull}
    </section>}
    <div className="border-t pt-5"><PreserveEvidence sessionRef={sessionRef} snapshot={snapshot} activityId={selection.id} /></div>
  </>;
}

type DetailProps = { sessionRef: string; snapshot: string; selection: TimelineSelection; agent: Agent; onClose: () => void; onRefresh: () => void; onOpenGoal?: () => void; onMarkedWrong?: (activityId: string, occurrenceId: string) => void };

/** One action's detail in a modal over the conversation. Closing (the X, Escape or a click outside)
 *  reports `onClose` only once the modal has released focus, so the timeline can return it to the
 *  row that opened it. */
export default function SessionActivityDetail(props: DetailProps) {
  return <ActivityDetail key={`${props.sessionRef}:${props.snapshot}:${props.selection.id}`} {...props} />;
}

function ActivityDetail({ sessionRef, snapshot, selection, agent, onClose, onRefresh, onOpenGoal, onMarkedWrong }: DetailProps) {
  const { runCli } = useApp();
  const [open, setOpen] = useState(true);
  const [data, setData] = useState<TimelineActivityDoc | null>(null);
  const [error, setError] = useState<TimelineReadError | null>(null);
  const [revision, retry] = useState(0);
  const [bodies, setBodies] = useState(false);
  const [busy, setBusy] = useState(true);
  useEffect(() => {
    let live = true; setBusy(true); setError(null);
    void readTimeline(runCli, ["timeline", "--session-ref", sessionRef, "--snapshot", snapshot, "--activity-id", selection.id, ...(bodies ? ["--bodies"] : [])], "activity", sessionRef, snapshot).then((doc) => {
      if (doc.mode !== "activity" || doc.activity.activity_id !== selection.id) throw new TimelineReadError("activity_not_found");
      if (live) setData(doc);
    }).catch((e: unknown) => { if (live) setError(timelineError(e)); }).finally(() => { if (live) setBusy(false); });
    return () => { live = false; };
  }, [runCli, sessionRef, snapshot, selection.id, bodies, revision]);
  const status = data ? statusOf(data.activity.status, agent, data.activity.hold_outcome) : selection.status;
  const at = selection.at;
  return <Dialog open={open} onOpenChange={setOpen}>
    <DialogContent showCloseButton={false} aria-describedby={undefined} aria-busy={busy}
      className="flex max-h-11/12 flex-col gap-0 overflow-hidden rounded-2xl bg-card p-0 shadow-xl sm:max-w-160"
      onCloseAutoFocus={(event) => { event.preventDefault(); onClose(); }}>
      <div className="flex items-center gap-3 border-b px-6 py-4">
        <DialogTitle className="min-w-0 flex-1 font-heading text-base font-semibold wrap-anywhere">{selection.label}</DialogTitle>
        <Button variant="tertiary" size="sm" className="size-8 shrink-0 p-0" aria-label="Close detail" title="Close" onClick={() => setOpen(false)}><Icon name="close" size={18} /></Button>
      </div>
      <div className="flex min-w-0 flex-col gap-5 overflow-y-auto p-6">
        <section className={SECTION}>
          <Note><time dateTime={at}>{when(at)}</time></Note>
          {status && <div className="flex items-center gap-2"><StatusMark status={status} />{status === "ok" && <span className="text-sm text-muted-foreground">Allowed and succeeded</span>}</div>}
        </section>
        <TimelineFailure error={error} onRetry={() => retry((n) => n + 1)} onRefresh={onRefresh} onPreviews={bodies ? () => setBodies(false) : undefined} />
        {busy && !data && <Loading label="Loading activity…" />}
        {data && <DetailBody sessionRef={sessionRef} snapshot={snapshot} data={data} selection={selection} agent={agent} bodies={bodies} busy={busy} onBodies={() => setBodies(true)} onOpenGoal={onOpenGoal} onMarkedWrong={onMarkedWrong} />}
      </div>
    </DialogContent>
  </Dialog>;
}
