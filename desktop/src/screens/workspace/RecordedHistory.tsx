import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { useApp } from "../../app-context";
import type { TimelineItem, TimelineListDoc, TimelinePrompt, TimelineTurnGroup } from "../../cli/timeline-types";
import { Prose } from "../timeline-prose";
import { useMenuCommand } from "../../ui/menu";
import { ToolLogo, Loading, toolName } from "../../ui/parts";
import { readTimeline, timelineError, TimelineFailure, type TimelineReadError } from "../SessionActivityDetail";
import { actionOf, agentOf, executionText, timeOf } from "../timeline-actions";
import { reviewReason } from "../SessionActivityList";
import { prependOlder } from "../timeline-pages";

type Props = { sessionRef: string; tool: string; onTimeline: () => void };
const NOTE = "text-xs text-muted-foreground";
const TEXT = "text-sm leading-relaxed whitespace-pre-wrap wrap-anywhere";

function Prompt({ prompt }: { prompt: TimelinePrompt }) {
  if (prompt.state === "none") return null;
  if (prompt.state !== "captured") {
    return <p className={NOTE}>{{ withheld: "Prompt withheld", injected: "Background task", capture_disabled: "Prompt capture was off", not_recorded: "Your prompt stays in the cloud chat" }[prompt.state]}</p>;
  }
  const value = prompt.command ? [`/${prompt.command}`, prompt.args].filter(Boolean).join(" ") : prompt.text;
  if (!value) return <p className={NOTE}>Prompt unavailable</p>;
  return <div className="ml-auto w-fit max-w-5/6 rounded-2xl bg-tint-brand px-4 py-3">
    <span className="sr-only">You</span>
    <p className={TEXT}>{value}</p>
    {prompt.truncated && <p className={NOTE}>Prompt shortened</p>}
  </div>;
}

function ToolCall({ item, tool }: { item: TimelineItem; tool: string }) {
  const { label, inputPreview, commandNotice, status } = actionOf(item, agentOf(tool), undefined);
  const input = item.content_availability.input;
  return <div className={"space-y-1 rounded-lg border bg-card px-3 py-2 text-sm wrap-anywhere" + (item.execution === "prevented" ? " border-l-4 border-l-destructive" : "")}>
    <p className="font-medium">{label}</p>
    {inputPreview ? <code className="block text-xs whitespace-pre-wrap">{inputPreview}</code>
      : <p className={NOTE}>{commandNotice || "Input unavailable"}</p>}
    <p className={NOTE}>{[
      input?.redacted && "Private details hidden",
      (input?.truncated || item.preview_truncated) && "Input shortened",
      status && status !== "ok" && status.label,
      executionText[item.execution],
    ].filter(Boolean).join(" · ")}</p>
  </div>;
}

function Turn({ group, items, tool }: { group: TimelineTurnGroup; items: Map<string, TimelineItem>; tool: string }) {
  const calls = group.activity_ids.flatMap(id => {
    const item = items.get(id);
    return item?.kind === "tool" ? [{ at: Date.parse(timeOf(item)), node: <ToolCall key={id} item={item} tool={tool} /> }] : [];
  });
  // Entries cover the entire turn even when the oldest part hasn't loaded yet.
  const first = group.continued_before && calls.length ? Math.min(...calls.map(call => call.at)) : -Infinity;
  const messages = group.entries.flatMap(entry => {
    const at = Date.parse(entry.at);
    if (at < first) return [];
    if (entry.kind === "stop" || entry.kind === "could_not_review") {
      const agent = agentOf(tool);
      return [{ at, node: <div key={entry.activity_id} role="note" className="space-y-1 rounded-lg bg-muted px-3 py-2 text-sm wrap-anywhere">
        {entry.kind === "stop" ? <>
          <p className="font-medium">Catalyst stopped the turn</p>
          {entry.question && <p className={TEXT}>{entry.question}</p>}
          {!entry.reached && <p className={NOTE}>The request did not reach {agent.name}.</p>}
        </> : <>
          <p className="font-medium">Catalyst could not review {entry.flagged} flagged {entry.flagged === 1 ? "change" : "changes"}</p>
          {entry.reason && <p className={NOTE}>{reviewReason(entry.reason, agent)}</p>}
        </>}
      </div> }];
    }
    return [{ at, node: <div key={entry.activity_id} className="space-y-1">
      <p className="flex items-center gap-2 text-sm font-semibold"><ToolLogo provider={tool} small />{toolName(tool) || "Agent"}</p>
      <div className="text-sm leading-relaxed wrap-anywhere"><Prose text={entry.text} /></div>
      {entry.truncated && <p className={NOTE}>Message shortened</p>}
    </div> }];
  });
  return <>
    {!group.continued_before && <Prompt prompt={group.prompt} />}
    {[...calls, ...messages].sort((a, b) => a.at - b.at).map(line => line.node)}
    {!!group.omitted_messages && <p className={NOTE}>Messages omitted from this view · {group.omitted_messages}</p>}
  </>;
}

export default function RecordedHistory(props: Props) {
  return <History key={props.sessionRef} {...props} />;
}

function History({ sessionRef, tool, onTimeline }: Props) {
  const { runCli } = useApp();
  const [data, setData] = useState<TimelineListDoc>();
  const [request, setRequest] = useState<{ before?: TimelineListDoc }>({});
  const [error, setError] = useState<TimelineReadError | null>(null);
  const scroller = useRef<HTMLDivElement>(null);
  const anchor = useRef<number | null>(null);
  useMenuCommand("refresh", () => { setData(undefined); setRequest({}); });

  useEffect(() => {
    let live = true;
    const { before } = request;
    const cursor = before?.page.previous_cursor;
    const flags = before && cursor ? ["--snapshot", before.snapshot, "--cursor", cursor] : ["--from-end"];
    setError(null);
    void readTimeline(runCli, ["timeline", "--session-ref", sessionRef, ...flags], "list", sessionRef, before?.snapshot).then(doc => {
      if (!live || doc.mode !== "list") return;
      const el = scroller.current;
      anchor.current = before && el ? el.scrollHeight - el.scrollTop : null;
      setData(before ? prependOlder(doc, before) : doc);
    }).catch(reason => { if (live) setError(timelineError(reason)); });
    return () => { live = false; };
  }, [request, runCli, sessionRef]);

  useLayoutEffect(() => {
    const el = scroller.current;
    if (el && data) el.scrollTop = el.scrollHeight - (anchor.current ?? 0);
  }, [data]);

  const items = new Map(data?.items.map(item => [item.activity_id, item]));
  const turns = data?.groups.filter(group => group.kind === "turn");
  const loading = !error && (!data || request.before === data);
  return <div ref={scroller} role="region" aria-label="Recorded conversation" tabIndex={0}
    className="min-h-0 min-w-0 flex-1 overflow-y-auto overscroll-contain [overflow-anchor:none]">
    <div className="mx-auto flex max-w-3xl flex-col gap-5 px-5 py-6 sm:px-8" data-user-content="">
      <TimelineFailure error={error} onRetry={() => setRequest({ ...request })} onRefresh={() => { setData(undefined); setRequest({}); }} />
      {loading && !data && <Loading label="Loading recorded history" />}
      {!error && data?.page.previous_cursor && <Button className="self-center" variant="outline" size="sm" disabled={loading}
        onClick={() => setRequest({ before: data })}>{loading ? "Loading earlier history…" : "Load earlier history"}</Button>}
      {turns?.map((group, i) => <Turn key={turns.length - i} group={group} items={items} tool={tool} />)}
      {turns && !turns.some(group => group.prompt.state !== "none" || group.activity_ids.some(id => items.get(id)?.kind === "tool") ||
        group.entries.length > 0) &&
        <p className="text-center text-sm text-muted-foreground">No recorded conversation in this view.</p>}
      {(data || error) && <div className="flex flex-wrap items-center justify-center gap-2 text-xs text-muted-foreground">
        Read-only history · Some activity may be missing.
        <Button variant="link" size="sm" onClick={onTimeline}>View timeline</Button>
      </div>}
    </div>
  </div>;
}
