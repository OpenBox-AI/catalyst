import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import type { WorkspaceEvent } from "../../platform/workspace";
import { Icon } from "../../ui/icons";
import { toolName } from "../../ui/parts";
import { useShell } from "../../ui/window";
import type { Conversation } from "./store";

function proposal(event: WorkspaceEvent) {
  return event.type === "toolStart" || (event.type === "patch" && event.detail?.kind === "toolProposal");
}

// A path mentioned in a command, patch or tool title is not a verified file
// binding. Only join two provider events by their explicit native correlation.
function matches(start: WorkspaceEvent, end: WorkspaceEvent) {
  const a = start.detail, b = end.detail;
  return proposal(start) && end.type === "toolResult" && start.sequence < end.sequence &&
    (a?.kind === "toolProposal" || a?.kind === "commandStatus") && !!a.toolId &&
    (b?.kind === "toolOutcome" || b?.kind === "commandStatus") &&
    b.proposalSequence === start.sequence && b.toolId === a.toolId;
}

function EvidenceItem({ event, events, agent }: { event: WorkspaceEvent; events: WorkspaceEvent[]; agent: string }) {
  const { detail, type, sequence } = event;
  const command = detail?.kind === "commandStatus" ? detail : undefined;
  const status = detail?.kind === "toolOutcome" || detail?.kind === "commandStatus" ? detail.status : "unknown";
  let title: string;
  if (proposal(event)) {
    const results = events.filter(other => matches(event, other));
    title = "Proposed action" + (results.length === 1 ? "" :
      results.length ? " · Conflicting results" : " · Outcome unknown");
  } else if (type === "toolResult") {
    const starts = events.filter(other => matches(other, event));
    const start = starts.length === 1 ? starts[0] : undefined;
    const linked = start && events.filter(other => matches(start, other)).length === 1;
    title = agent + " said " + status + (linked ? " for #" + start.sequence : "");
  } else if (type === "permission") title = agent + " asked permission · answer unknown";
  else if (type === "patch") title = agent + "’s change · not confirmed applied";
  else title = type === "cancelled" ? "Turn cancelled" : "Turn failed";

  return <li className="space-y-1 border-t py-2">
    <p className="font-medium">#{sequence} · {title}</p>
    {command && <>
      <p data-user-content="" className="wrap-anywhere">Directory · {command.cwd || "Unknown"}</p>
      <pre data-user-content="" className="max-h-24 overflow-auto whitespace-pre-wrap">{command.command || "Command unavailable"}</pre>
      {type === "toolResult" && <p>{command.exitCode == null ? "Result unknown" : "Exit " + command.exitCode}
        {command.exitCode != null && command.exitCode !== 0 && status === "completed" && " · Results disagree"}</p>}
    </>}
    {event.text && event.text !== command?.command &&
      <pre data-user-content="" tabIndex={0} className="max-h-32 overflow-auto whitespace-pre-wrap wrap-anywhere">{event.text}</pre>}
    {type === "toolResult" && !event.text && <p>Output unavailable</p>}
  </li>;
}

export default function ReviewEvidence({ row, turn }: { row: Conversation; turn: string }) {
  const shell = useShell();
  const groups = new Map<string, WorkspaceEvent[]>();
  for (const event of row.events) {
    if (event.run !== row.run || event.generation !== row.generation || (turn && turn !== event.turn) ||
      !["toolStart", "toolResult", "permission", "patch", "cancelled", "error"].includes(event.type)) continue;
    const items = groups.get(event.turn) ?? [];
    items.push(event);
    groups.set(event.turn, items);
  }
  const indexes = new Map(row.messages.map((m, i) => [m.turn, i + 1]));
  const ref = row.sessionRef;
  return <section aria-label={`What ${toolName(row.provider)} reported`} className="min-w-0 space-y-2 rounded-lg border p-3 text-xs">
    <h3 className="text-sm font-medium">What {toolName(row.provider)} reported</h3>
    <p className="text-muted-foreground">We can’t tell which files this touched. A passing command doesn’t prove the tests passed.</p>
    {row.gap && <p>Earlier activity is missing.</p>}
    {!groups.size && <p>No tool or command evidence available.</p>}
    <div className="max-h-60 space-y-1 overflow-auto">
      {[...groups].map(([id, events]) => <Collapsible key={id} defaultOpen={!!turn || groups.size === 1}>
        <CollapsibleTrigger asChild>
          <Button type="button" size="sm" variant="ghost" className="w-full justify-start">
            <Icon name="down" />Turn {indexes.get(id) ?? "unknown"} · {events.length} {events.length === 1 ? "event" : "events"}
          </Button>
        </CollapsibleTrigger>
        <CollapsibleContent>
          <ol>{events.map(event => <EvidenceItem key={event.sequence} event={event} events={events} agent={toolName(row.provider)} />)}</ol>
        </CollapsibleContent>
      </Collapsible>)}
    </div>
    <div className="flex flex-wrap items-center gap-1 text-muted-foreground">
      <span>Catalyst hasn’t confirmed these yet.</span>
      {ref ? <Button type="button" size="sm" variant="link" onClick={() => shell.openSession(ref, "receipts")}>
        <Icon name="receipts" />See what Catalyst checked
      </Button> : <span>Available once Catalyst has recorded this chat.</span>}
    </div>
  </section>;
}
