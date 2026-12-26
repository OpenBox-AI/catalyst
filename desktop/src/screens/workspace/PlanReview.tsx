import { useEffect, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { Textarea } from "@/components/ui/textarea";
import { useApp } from "../../app-context";
import { toolName } from "../../ui/parts";
import { canApprove, completedPlan, type Conversation } from "./store";

type Props = { row: Conversation; onStarted?: (run: string) => void };

export default function PlanReview({ row, onStarted }: Props) {
  const mounted = useRef(true);
  useEffect(() => {
    mounted.current = true;
    return () => { mounted.current = false; };
  }, []);
  const plan = completedPlan(row);
  if (plan) return <Editor key={plan.turn} row={row} onStarted={run => { if (mounted.current) onStarted?.(run); }} plan={plan} />;
  if (row.executedPlan?.turn && row.executedPlan.turn === row.messages.at(-1)?.turn) {
    return <p role="status" className="text-sm text-muted-foreground">The plan is running in a new chat.</p>;
  }
  return null;
}

function Editor({ row, onStarted, plan }: Props & { plan: { turn: string; text: string } }) {
  const { workspace } = useApp();
  const [text, setText] = useState(plan.text);
  const tooLong = new TextEncoder().encode(text).length > 65536;
  async function approve() {
    const run = await workspace.executePlan(row.run, plan.turn, text);
    if (run) onStarted?.(run);
  }
  return <section aria-label="Review plan" className="max-h-[44dvh] space-y-3 overflow-auto rounded-xl border bg-card p-4 text-sm">
    <h3 className="font-semibold">Review plan</h3>
    <p className="text-muted-foreground">Approving starts a new chat with {toolName(row.provider)}, which can run commands and change
      files. Only the plan below is sent.</p>
    <p data-user-content="" className="wrap-anywhere"><bdi>{row.folder.path}</bdi>{row.account && <> · <bdi>{row.account}</bdi></>}</p>
    <Textarea data-plan="" aria-label="Plan" disabled={row.busy} className="max-h-72 min-h-32 resize-y" value={text}
      onChange={event => setText(event.target.value)} />
    {row.planFailure?.turn === plan.turn && <p role="alert">{row.planFailure.message}</p>}
    {tooLong && <p role="alert">This plan is too long. Shorten it and try again.</p>}
    {!!row.queue?.length && <p role="status">Finish or remove queued follow-ups before approving.</p>}
    <Button type="button" disabled={!canApprove(row) || !text.trim() || tooLong || text.includes("\0")} onClick={approve}>Approve and start</Button>
  </section>;
}
