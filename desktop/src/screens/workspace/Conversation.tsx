import { useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { useApp } from "../../app-context";
import type { WorkspaceEvent } from "../../platform/workspace";
import { Icon } from "../../ui/icons";
import { ToolLogo, toolName } from "../../ui/parts";
import ChangeReview from "./ChangeReview";
import PlanReview from "./PlanReview";
import { filesIn } from "./attachments";
import QueuedMessages from "./QueuedMessages";
import AgentResponse from "./AgentResponse";
import AttachmentList from "./AttachmentList";
import { Dialog, DialogContent, DialogDescription, DialogTitle } from "@/components/ui/dialog";
import Composer from "./Composer";
import type { Conversation } from "./store";

export const conversationTitle = (row: Conversation) => row.messages[0]?.text.trim().split("\n")[0] || row.messages[0]?.attachments?.[0]?.name || "New chat";
export const folderName = (row: Conversation) => row.folder.path.split(/[\\/]/).pop() || row.folder.path;

function grouped(events: WorkspaceEvent[]) {
  const turns = new Map<string, WorkspaceEvent[]>();
  for (const event of events) {
    const items = turns.get(event.turn) ?? [];
    const last = items.at(-1);
    if (event.type === "text" && last?.type === "text") last.text += event.text;
    else items.push({ ...event });
    turns.set(event.turn, items);
  }
  return turns;
}

/** A turn's events, with each run of consecutive actions (anything but the agent's text) gathered into one group. */
export function runsOf(events: WorkspaceEvent[]) {
  const out: ({ kind: "text"; event: WorkspaceEvent } | { kind: "actions"; events: WorkspaceEvent[] })[] = [];
  for (const event of events) {
    if (event.type === "completed" || event.type === "capabilities") continue;
    if (event.type === "text" || event.type === "error" || event.type === "cancelled" || event.type === "permission") { out.push({ kind: "text", event }); continue; }
    const last = out.at(-1);
    if (last?.kind === "actions") last.events.push(event);
    else out.push({ kind: "actions", events: [event] });
  }
  return out;
}

export const modeName = (mode: Conversation["mode"]) => mode === "ask" ? "Ask" : mode === "plan" ? "Plan only" : "Make changes";

function Activity({ event, row, onFile }: { onFile: (path: string) => void; event: WorkspaceEvent; row: Conversation }) {
  const { workspace } = useApp();
  const detail = event.detail;
  if (detail?.kind === "userQuestion") return <section className="space-y-1 rounded-lg border p-3">
    <h3 className="font-medium">Agent question</h3>
    <p data-user-content="" className="whitespace-pre-wrap">{detail.question}</p>
    <p className="text-xs text-muted-foreground">No answer was sent. Reply in your next message.</p>
  </section>;
  if (detail?.kind === "commandStatus") return <Collapsible className="rounded-lg border" defaultOpen={detail.status === "failed" || !!detail.exitCode}>
    <CollapsibleTrigger asChild><Button variant="ghost" size="sm" className="w-full justify-start">
      <Icon name="tools" size={15} />Command · {detail.status} · {detail.exitCode == null ? "result unknown" : "Exit " + detail.exitCode}
    </Button></CollapsibleTrigger>
    <CollapsibleContent data-user-content="" className="max-h-64 overflow-auto border-t p-3 text-xs">
      {detail.cwd && <p className="mb-2 wrap-anywhere">{detail.cwd}</p>}
      {detail.command && <pre className="whitespace-pre-wrap">{detail.command}</pre>}
      {event.text !== detail.command && <pre className="whitespace-pre-wrap">{event.text}</pre>}
    </CollapsibleContent>
  </Collapsible>;
  switch (event.type) {
    case "text": return <div data-user-content=""><AgentResponse text={event.text} onFile={onFile} /></div>;
    case "error": return <p role="alert">{toolName(row.provider)} didn’t respond. Make sure it’s signed in, then try again.</p>;
    case "cancelled": return <p className="text-muted-foreground">Stopped</p>;
    case "completed": case "capabilities": return null;
    case "permission": {
      const decision = { generation: row.generation, turn: event.turn, actionId: event.actionId };
      const pending = !!row.pending && row.pending === event.actionId && row.turn === event.turn && !row.disconnected && !row.refreshingFailed && !row.uncertainTurn && !row.cancelling;
      return <div className="space-y-2 rounded-xl border bg-card p-4">
        <p className="font-medium">{toolName(row.provider)} · Proposed action</p>
        <p data-user-content="" className="whitespace-pre-wrap">{event.text}</p>
        {pending && <><p className="text-xs text-muted-foreground">This is {toolName(row.provider)}’s own permission question. Catalyst still checks the action either way.</p>
          <div className="flex gap-2"><Button variant="outline" disabled={row.busy} onClick={() => workspace.act(row.run, "permission", { ...decision, allow: false })}>Decline</Button>
            <Button disabled={row.busy} onClick={() => workspace.act(row.run, "permission", { ...decision, allow: true })}>Allow once</Button></div></>}
      </div>;
    }
    default: return <Collapsible className="rounded-lg border" defaultOpen={event.type === "patch"}>
      <CollapsibleTrigger asChild><Button variant="ghost" className="w-full justify-start text-sm">
        <Icon name="down" size={14} /><span className="truncate">{event.type === "patch" ? (event.detail?.kind === "toolProposal" ? "Suggested edit" : "Changes") : event.type === "toolResult" ? (detail?.kind === "toolOutcome" && detail.status !== "unknown" ? "Step · " + detail.status : "Result") : "Started · " + event.text}</span>
      </Button></CollapsibleTrigger>
      <CollapsibleContent><pre data-user-content="" className="max-h-64 overflow-auto border-t bg-muted/50 p-3 text-xs whitespace-pre-wrap wrap-anywhere">{event.text}</pre></CollapsibleContent>
    </Collapsible>;
  }
}

export default function ConversationView({ row, decisions, waiting = false, onStarted }: {
  onStarted?: (run: string) => void;
  row: Conversation;
  /** The session's paused actions, shown inline after the latest turn. */
  decisions?: ReactNode;
  /** A paused action waits for the developer's decision. */
  waiting?: boolean;
}) {
  const { workspace, platform } = useApp();
  const { run, provider, scroll } = row;
  const area = useRef<HTMLDivElement>(null);
  const firstFocus = useRef(true);
  const lastCount = useRef(0);
  const [away, setAway] = useState(scroll.top !== undefined);
  const name = toolName(provider);
  const turns = grouped(row.events);
  const [preview, setPreview] = useState<{ path: string; text: string }>();
  const request = useRef(0);
  const readContext = async (path: string, start?: number, end?: number) => {
    const result = await platform.workspaceSession({ action: "readContext", run, generation: row.generation, path, start, end, id: crypto.randomUUID() });
    if (result.kind === "unsupported" && result.reason === "accountChanged") workspace.dispose();
    if (result.kind !== "context") throw new Error("Unavailable");
    return result.text;
  };
  const checkFiles = useMemo(() => filesIn(platform.workspaceSession, row.folder.project), [platform, row.folder.project]);
  async function onFile(path: string) {
    const id = ++request.current;
    setPreview({ path, text: "Reading…" });
    const text = await readContext(path).catch(() => "Couldn’t open this file.");
    if (id === request.current) setPreview({ path, text });
  }
  const paused = row.busy || row.cancelling || row.disconnected || row.refreshingFailed || !!row.uncertainTurn;
  useEffect(() => {
    if (row.busy || (!firstFocus.current && lastCount.current === row.messages.length)) return;
    lastCount.current = row.messages.length;
    firstFocus.current = false;
    area.current?.parentElement?.querySelector<HTMLTextAreaElement>('textarea[data-slot="workspace-message"]')?.focus({ preventScroll: true });
  }, [row.busy, row.messages.length]);
  useEffect(() => {
    if (row.disconnected || row.busy) return;
    const refresh = () => void workspace.refresh(run);
    refresh();
    const timer = window.setInterval(refresh, row.turn || !row.catalog ? 220 : 1800);
    return () => window.clearInterval(timer);
  }, [run, workspace, row.turn, row.busy, row.disconnected, !!row.catalog]);
  useLayoutEffect(() => {
    const view = area.current!;
    view.scrollTop = scroll.top ?? view.scrollHeight;
    setAway(scroll.top !== undefined);
  }, [scroll, row.events, row.messages, row.turn, waiting]);
  return <div className="relative flex min-h-0 flex-1 flex-col">
    <div ref={area} role="log" aria-label="Conversation" tabIndex={0} className="min-h-0 flex-1 overflow-y-auto" onScroll={e => {
      const el = e.currentTarget;
      const earlier = el.scrollHeight - el.clientHeight - el.scrollTop > 36;
      scroll.top = earlier ? el.scrollTop : undefined;
      setAway(earlier);
    }}>
      <div className="mx-auto flex max-w-3xl flex-col gap-6 px-5 py-6 text-sm leading-relaxed wrap-anywhere sm:px-8">
        <p className="self-center text-xs text-muted-foreground"><bdi>{folderName(row)}</bdi> · {toolName(provider)} · {modeName(row.mode)} mode</p>
        {!row.messages.length && <div className="space-y-2 pt-12 text-center">
          <h2 className="flex items-center justify-center gap-2 text-lg font-semibold"><ToolLogo provider={provider} />{name}</h2>
          <p className="text-muted-foreground">What would you like to work on in <bdi>{folderName(row)}</bdi>?</p>
        </div>}
        {row.gap && <p role="alert">Some earlier agent activity is missing.</p>}
        {row.messages.map(message => <article key={message.turn} className="flex flex-col gap-4">
          <div data-user-content="" className="ml-auto w-fit max-w-5/6 rounded-2xl bg-secondary px-4 py-2.5 whitespace-pre-wrap"><span className="sr-only">You: </span><AttachmentList items={message.attachments} />{message.text}</div>
          <div className="flex items-start gap-3">
            <span className="flex-none pt-0.5"><ToolLogo provider={provider} small /></span>
            <div className="flex min-w-0 flex-1 flex-col gap-3">
              <span className="sr-only">{name}</span>
              {message.skill && <span className="text-xs text-muted-foreground">Command sent</span>}
              {runsOf(turns.get(message.turn) ?? []).map(part => part.kind === "text"
                ? <Activity onFile={onFile} key={part.event.sequence} event={part.event} row={row} />
                : <section key={part.events[0]!.sequence} aria-label="Actions" className="overflow-hidden rounded-lg border bg-card">
                  <p className="flex items-center gap-2 bg-muted px-3 py-1.5 text-xs font-semibold text-muted-foreground"><Icon name="shield" size={14} />{part.events.length} {part.events.length === 1 ? "action" : "actions"}</p>
                  <div className="flex flex-col gap-1 p-1">{part.events.map(event => <Activity onFile={onFile} key={event.sequence} event={event} row={row} />)}</div>
                </section>)}
            </div>
          </div>
        </article>)}
        {decisions}
        <p role="status" className="text-xs text-muted-foreground">{row.disconnected ? "Agent disconnected. Earlier messages are still visible." : row.cancelling ? "Stopping…" : row.pending ? "Waiting for your decision" : row.turn ? name + " is working…" : row.busy ? "Connecting…" : ""}</p>
      </div>
    </div>
    <div className="relative mx-auto w-full max-w-3xl px-5 pb-4 sm:px-8">
      {away && <Button className="absolute bottom-full left-1/2 mb-2 -translate-x-1/2 bg-card shadow-sm" variant="outline" size="sm" onClick={() => {
        scroll.top = undefined;
        area.current!.scrollTop = area.current!.scrollHeight;
        setAway(false);
      }}>Latest<Icon name="down" /></Button>}
      {row.refreshingFailed && <p role="status" className="mb-2 text-sm">Couldn’t refresh this chat. Trying again…</p>}
      {row.error && <p role="alert" className="mb-2 text-sm">{row.error}</p>}
      {(row.disconnected || row.refreshingFailed || row.uncertainTurn) && <Button size="sm" variant="outline" className="mb-2" disabled={row.busy} onClick={() => workspace.reconnect(run)}>Check connection</Button>}
      {preview && <Dialog open onOpenChange={() => { request.current++; setPreview(undefined); }}>
        <DialogContent><DialogTitle className="wrap-anywhere">{preview.path}</DialogTitle>
          <DialogDescription>Project file preview</DialogDescription>
          <pre className="max-h-[60vh] overflow-auto text-xs" data-user-content="">{preview.text}</pre>
        </DialogContent></Dialog>}
      {waiting && <p className="mb-2 flex items-center gap-2 rounded-lg bg-tint-brand px-3 py-2 text-xs text-tint-brand-foreground"><Icon name="shield" size={14} />Decide on the paused action above. The agent stays paused until you do.</p>}
      {row.mode && row.mode !== "execute" && <p className="text-xs text-muted-foreground">{modeName(row.mode)} · Some actions limited</p>}
      {row.mode === "plan" && <PlanReview row={row} onStarted={onStarted} />}
      {!platform.workspaceSimulation && <ChangeReview row={row} />}
      <QueuedMessages row={row} />
      <Composer onQueue={row.pending ? undefined : () => void workspace.enqueue(run)} readContext={readContext} checkFiles={checkFiles} provider={provider} draft={row.draft} catalog={row.catalog} autoFocus disabled={paused}
        onChange={draft => workspace.edit(run, draft)} onSend={() => workspace.send(run)}
        onStop={row.turn && !row.disconnected && !row.cancelling ? () => workspace.act(run, "cancel", { turn: row.turn!, generation: row.generation }) : undefined}
        placeholder={waiting ? "Write your next message…" : undefined}
        onReload={provider === "codex" && !row.turn ? () => workspace.act(run, "reload") : undefined} />
      <p className="mt-2 text-center text-xs text-muted-foreground">{platform.workspaceSimulation ? "Simulation · No files or accounts are changed" : "Catalyst checks each action before it runs."}</p>
    </div>
  </div>;
}
