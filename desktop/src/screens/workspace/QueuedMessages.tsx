import { Button } from "@/components/ui/button";
import { Textarea } from "@/components/ui/textarea";
import { useApp } from "../../app-context";
import { Icon } from "../../ui/icons";
import { toolName } from "../../ui/parts";
import type { Conversation } from "./store";

export default function QueuedMessages({ row }: { row: Conversation }) {
  const { workspace } = useApp();
  const { run, queue = [], queuePaused, lastQueuedTurn } = row;
  const delivery = lastQueuedTurn && row.messages.at(-1)?.turn === lastQueuedTurn
    ? row.uncertainTurn === lastQueuedTurn ? "Not sure it was sent"
      : row.events.some(event => event.turn === lastQueuedTurn && !["error", "cancelled"].includes(event.type))
        ? `Received by ${toolName(row.provider)}` : "Sent"
    : undefined;
  if (!queue.length && !delivery) return null;
  const blocked = row.busy || !!row.pending || !!row.uncertainTurn || row.disconnected || row.cancelling || row.refreshingFailed;
  return <section aria-label="Follow-up messages" className="mb-2 min-w-0 text-xs">
    {delivery && <p role="status" className="py-1 text-muted-foreground">{delivery}</p>}
    {queue.length > 0 && <div className="rounded-lg border bg-card px-3 py-2">
      <div className="flex flex-wrap items-center gap-2">
        <Icon name="clock" size={14} />
        <span role="status" className="mr-auto">{queue.length} queued · {queuePaused ? "Paused" : `Sends when ${toolName(row.provider)} finishes its current reply`}</span>
        {queuePaused
          ? <Button type="button" size="sm" variant="outline" disabled={blocked} onClick={() => void workspace.resumeQueue(run)}>
            {row.turn ? "Resume queue" : "Send next and resume"}
          </Button>
          : <Button type="button" size="sm" variant="ghost" disabled={row.busy} onClick={() => workspace.pauseQueue(run)}>Pause queue</Button>}
      </div>
      <ol className="max-h-44 overflow-y-auto">
        {queue.map(({ id, draft }, index) => <li key={id} className="flex flex-wrap items-center gap-1 border-t py-2">
          <div className="min-w-0 flex-1 basis-40" data-user-content="">
            <Textarea data-queued="" aria-label={"Queued message " + (index + 1)} maxLength={65536} rows={1} disabled={row.busy}
              className="max-h-28 min-h-8 resize-y text-sm" value={draft.text}
              onFocus={() => workspace.pauseQueue(run)}
              onChange={event => workspace.changeQueued(run, id, { text: event.target.value })} />
            {draft.attachments?.map((item, i) => <bdi className="block wrap-anywhere text-muted-foreground" key={i}>{item.name}</bdi>)}
          </div>
          {row.queueSending === id ? <span role="status">Sending…</span> : <>
            <Button type="button" size="icon-sm" variant="ghost" disabled={row.busy || index === 0}
              aria-label={"Move message " + (index + 1) + " up"} onClick={() => workspace.changeQueued(run, id, "up")}>
              <Icon name="down" className="rotate-180" />
            </Button>
            <Button type="button" size="icon-sm" variant="ghost" disabled={row.busy || index + 1 === queue.length}
              aria-label={"Move message " + (index + 1) + " down"} onClick={() => workspace.changeQueued(run, id, "down")}>
              <Icon name="down" />
            </Button>
            <Button type="button" size="icon-sm" variant="ghost" disabled={row.busy}
              aria-label={"Remove message " + (index + 1)} onClick={() => workspace.changeQueued(run, id, "remove")}>
              <Icon name="close" />
            </Button>
          </>}
        </li>)}
      </ol>
    </div>}
  </section>;
}
