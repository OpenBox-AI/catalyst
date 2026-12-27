import { useEffect, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { useApp, useCli } from "../../app-context";
import { isSession, type AttentionItem, type SessionDoc } from "../../cli/types";
import { toolName } from "../../ui/parts";
import { ALLOW_ONCE, KEEP_BLOCKED, decisionKind } from "../../ui/sections";
import { useShell } from "../../ui/window";
import { Decision } from "../Attention";

export function canAnswer(doc: SessionDoc, item: AttentionItem) {
  const a = item.action;
  return !doc.archived && !doc.backup_id && item.resolved_at === undefined && item.outcome === undefined && !!item.question_id && !!item.id &&
    doc.tool === item.provider && doc.session_ref === item.session_ref && item.session_ref === a.session_ref &&
    (a.type === "answer" || a.type === "allow_drift_once" && a.goal_revision === doc.goal.revision) &&
    item.question_id === a.question_id && doc.questions?.filter(q => q.id === item.id || q.question_id === item.question_id).length === 1;
}

export function stillPending(doc: SessionDoc, item: AttentionItem, fresh: SessionDoc) {
  const next = fresh.questions?.find(q => q.id === item.id);
  return fresh.session_ref === doc.session_ref && fresh.session_id === doc.session_id && fresh.tool === doc.tool &&
    fresh.project_root === doc.project_root && fresh.goal.revision === doc.goal.revision &&
    !!next && canAnswer(doc, item) && canAnswer(fresh, next) && next.question_id === item.question_id && next.asked_at === item.asked_at &&
    next.summary === item.summary && next.kind === item.kind && next.target === item.target &&
    next.activity_id === item.activity_id && next.reason === item.reason && next.check_id === item.check_id &&
    JSON.stringify(next.paths) === JSON.stringify(item.paths) && next.action.type === item.action.type &&
    next.action.type !== "open_session" && item.action.type !== "open_session" && next.action.reason_required === item.action.reason_required;
}

interface Props {
  doc: SessionDoc;
  /** Decisions are paused (the conversation lost its connection, or the record is a restored copy). */
  blocked: boolean;
  refresh: () => void;
  /** A question to bring into view and focus, by id. */
  review?: string;
}

/**
 * The session's paused actions, inline in its conversation: "<agent> is waiting for you", what was
 * stopped and why, and Keep blocked / Allow one retry. Each answer re-reads the session first and is
 * confirmed by reading it again; it is never retried by itself.
 */
export default function SessionDecisions({ doc, blocked, refresh, review }: Props) {
  const { documents, attention } = useApp();
  const shell = useShell();
  const action = useCli();
  const lock = useRef(false);
  const alive = useRef(true);
  const disabledNow = useRef(blocked);
  disabledNow.current = blocked;
  const section = useRef<HTMLDivElement>(null);
  const [notice, setNotice] = useState("");
  const [uncertain, setUncertain] = useState<string>();
  const [saved, setSaved] = useState<string>();
  useEffect(() => { alive.current = true; return () => { alive.current = false; }; }, []);
  useEffect(() => {
    if (!review) return;
    const element = Array.from(section.current?.querySelectorAll<HTMLElement>("[data-question]") ?? []).find(el => el.dataset.question === review);
    element?.focus();
    element?.scrollIntoView?.({ block: "nearest" });
  }, [review]);

  async function reconcile(item: AttentionItem) {
    const fresh = await documents.load(["session", "show", "--session-ref", doc.session_ref], isSession);
    if (!alive.current) return;
    if (fresh && stillPending(doc, item, fresh)) {
      setUncertain(undefined);
      setNotice("The same request is still waiting. Review it before answering.");
    } else setNotice("Couldn’t confirm the same request. Check Decisions.");
    refresh();
  }

  async function answer(item: AttentionItem, verdict: "continue" | "stop", reason: string) {
    const route = item.action;
    if (blocked || lock.current || saved || uncertain === item.id || attention.pending.has(item.id) || !canAnswer(doc, item) ||
      (route.type !== "answer" && route.type !== "allow_drift_once") || (route.reason_required && !reason.trim())) return;
    lock.current = true;
    setSaved(item.id);
    setNotice("Checking this decision…");
    const args = ["session", "show", "--session-ref", doc.session_ref];
    try {
      const fresh = await documents.load(args, isSession);
      if (!alive.current) return;
      if (disabledNow.current || !fresh || !stillPending(doc, item, fresh)) {
        setNotice("The request changed or is no longer available. No answer sent.");
        return;
      }
      const why = reason ? ["--reason=" + reason] : [];
      const result = await action.run(route.type === "answer"
        ? ["session", "answer", "--session-ref", doc.session_ref, ...why, route.question_id, verdict]
        : ["session", "drift", "allow-once", "--session-ref", doc.session_ref, "--goal-revision", String(route.goal_revision), ...why, route.question_id]);
      const after = await documents.load(args, isSession);
      const confirmed = after?.session_ref === doc.session_ref && after.session_id === doc.session_id && after.tool === doc.tool &&
        after.project_root === doc.project_root && !after.archived && !after.backup_id && after.questions && !after.questions.some(q => q.id === item.id || q.question_id === item.question_id);
      if (result?.kind === "result" && result.ok && confirmed) {
        setNotice(verdict === "stop" ? "Catalyst saved your decision to keep this blocked." : "Saved. See the timeline for what happened next.");
      } else {
        if (!confirmed) setUncertain(item.id);
        setNotice(confirmed ? "The request closed. Check Decisions for the recorded answer." : "We couldn’t confirm your answer was saved. Refresh and check before trying again.");
      }
    } catch { setUncertain(item.id); setNotice("Couldn’t verify the decision. Check Decisions before retrying."); }
    finally {
      lock.current = false;
      documents.reloadArgs(["attention"]);
      documents.reloadArgs(["status", "--summary"]);
      documents.reloadArgs(["session", "list"]);
      if (alive.current) { setSaved(undefined); refresh(); }
    }
  }

  const questions = doc.questions?.filter(q => q.session_ref === doc.session_ref && q.provider === doc.tool) ?? [];
  if (!questions.length && !notice) return null;
  const agent = toolName(doc.tool);
  return <div ref={section} className="flex flex-col gap-3">
    {questions.map(item => {
      const disabled = blocked || uncertain === item.id || !!saved || action.busy || attention.pending.has(item.id);
      return <section key={item.id} aria-label="Decision needed" data-question={item.id} tabIndex={-1}
        className="overflow-hidden rounded-xl border border-ring bg-tint-brand focus:ring-2 focus:ring-ring">
        <p className="px-4 pt-3 text-xs font-semibold text-tint-brand-foreground">
          {agent} is waiting for you<span className="font-normal text-muted-foreground"> · {decisionKind(item.kind)}</span>
        </p>
        <div className="bg-card">
          {uncertain === item.id && <div className="px-4 pt-3"><Button variant="outline" size="sm" onClick={() => void reconcile(item)}>Refresh decision</Button></div>}
          <Decision item={item} pending={attention.pending.has(item.id)} disabled={disabled} answers={reason =>
            canAnswer(doc, item) ? <>
              <Button size="sm" variant="outline" disabled={disabled || reason === null} onClick={() => void answer(item, "continue", reason ?? "")}>{ALLOW_ONCE}</Button>
              {item.action.type === "answer" && <Button size="sm" disabled={disabled || reason === null} onClick={() => void answer(item, "stop", reason ?? "")}>{KEEP_BLOCKED}</Button>}
              {/* A drift pause stays blocked while unanswered: Keep blocked sends nothing. */}
              {item.action.type === "allow_drift_once" && <Button size="sm" disabled={disabled} onClick={() => setNotice(`Kept blocked. ${agent} can’t do this unless you allow it.`)}>{KEEP_BLOCKED}</Button>}
            </> : !doc.archived && !doc.backup_id && <Button variant="outline" onClick={() => shell.navigate("attention")}>Open Decisions</Button>} />
        </div>
      </section>;
    })}
    {notice && <p role="status" className="text-sm text-muted-foreground">{notice}</p>}
  </div>;
}
