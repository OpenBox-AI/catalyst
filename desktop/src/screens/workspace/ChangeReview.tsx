import { useEffect, useMemo, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from "@/components/ui/collapsible";
import { Dialog, DialogContent, DialogDescription, DialogHeader, DialogTitle, DialogTrigger } from "@/components/ui/dialog";
import { NativeSelect, NativeSelectOption } from "@/components/ui/native-select";
import { Textarea } from "@/components/ui/textarea";
import { useApp } from "../../app-context";
import type { WorkspaceReply } from "../../platform/workspace";
import { Icon } from "../../ui/icons";
import { toolName } from "../../ui/parts";
import ReviewEvidence from "./ReviewEvidence";
import { reviewLines } from "./review-lines";
import { explanation, type Conversation } from "./store";

type Review = Extract<WorkspaceReply, { kind: "review" }>;
type Change = Review["changes"][number];
type Selection = { side: "before" | "after"; line: number };
const pageSize = 100;

function Comparison({ change, selected, choose }: {
  change: Change; selected?: Selection; choose: (value: Selection) => void;
}) {
  const [page, setPage] = useState(0);
  const before = change.before ?? (change.status === "created" ? "" : undefined);
  const after = change.after ?? (change.status === "deleted" ? "" : undefined);
  const diff = useMemo(() => before == null || after == null ? undefined : reviewLines(before, after), [before, after]);
  return <div className="min-w-0 space-y-2">
    <p data-user-content="" className="font-medium wrap-anywhere">
      {change.previousPath && <><bdi>{change.previousPath}</bdi> → </>}<bdi>{change.path}</bdi> · {change.status}
      {change.dirty && " · Already changed"}{change.untracked && " · New file"}
    </p>
    {!diff ? <p>Text comparison unavailable for this file.</p> : !diff.rows.length ? <p>No text differences.</p> : <>
      <p className="text-xs text-muted-foreground">− Before · + After · Select a changed line to comment.</p>
      {diff.coarse && <p className="text-xs">Large change. The middle section is shown as one replacement.</p>}
      <div role="region" aria-label="Changed lines" tabIndex={0} className="max-h-[34dvh] overflow-auto rounded-lg border font-mono text-xs" data-user-content="">
        {diff.rows.slice(page * pageSize, (page + 1) * pageSize).map(({ side, line, text, gap }, i) => {
          const content = <>
            <span className="w-14 shrink-0 text-right text-muted-foreground">{line} {side === "before" ? "−" : side === "after" ? "+" : " "}</span>
            <bdi className="min-w-0 whitespace-pre-wrap wrap-anywhere">{text.replace(/\r?\n$/, "")}</bdi>
            {side !== "context" && (!text.endsWith("\n") || text.endsWith("\r\n")) && <span className="text-muted-foreground">{text.endsWith("\n") ? "CRLF" : "No newline"}</span>}
          </>;
          return <div key={i}>
            {gap && <p className="bg-muted px-3 text-muted-foreground">…</p>}
            {side === "context" ? <div className="flex gap-2 px-2 py-1 text-muted-foreground">{content}</div> :
              <Button type="button" variant="ghost" aria-pressed={selected?.side === side && selected.line === line}
                aria-label={"Comment on " + side + " line " + line + " " + text}
                className={"h-auto min-h-7 w-full justify-start rounded-none px-2 py-1 text-left font-mono text-xs aria-pressed:ring-2 aria-pressed:ring-inset aria-pressed:ring-ring " +
                  (side === "before" ? "bg-destructive/10" : "bg-primary/10")}
                onClick={() => choose({ side, line })}>{content}</Button>}
          </div>;
        })}
      </div>
      {diff.rows.length > pageSize && <div className="flex items-center justify-between text-xs">
        <Button variant="outline" size="sm" disabled={!page} onClick={() => setPage(page - 1)}>Previous</Button>
        Page {page + 1} of {Math.ceil(diff.rows.length / pageSize)}
        <Button variant="outline" size="sm" disabled={(page + 1) * pageSize >= diff.rows.length} onClick={() => setPage(page + 1)}>Next</Button>
      </div>}
    </>}
    {change.before != null && <Collapsible>
      <CollapsibleTrigger asChild><Button variant="outline" size="sm"><Icon name="file" />Earlier version</Button></CollapsibleTrigger>
      <CollapsibleContent className="space-y-2 pt-2">
        <p className="text-xs text-muted-foreground">Compare with your current file before copying any lines back.</p>
        <pre tabIndex={0} data-user-content="" className="max-h-48 overflow-auto rounded-md bg-muted p-3 text-xs">{change.before || "Empty file"}</pre>
      </CollapsibleContent>
    </Collapsible>}
  </div>;
}

export default function ChangeReview({ row }: { row: Conversation }) {
  const { platform, workspace } = useApp();
  const [open, setOpen] = useState(false);
  const [turn, setTurn] = useState("");
  const [review, setReview] = useState<Review>();
  const [error, setError] = useState("");
  const [file, setFile] = useState(0);
  const [selected, setSelected] = useState<Selection>();
  const [text, setText] = useState("");
  const [refresh, setRefresh] = useState(0);
  const [sending, setSending] = useState(false);
  const lock = useRef(false);
  const change = review?.changes[file];
  const blocked = row.busy || row.turn || row.queue?.length || row.uncertainTurn || row.pending || row.cancelling ||
    row.disconnected || row.refreshingFailed || (row.mode && row.mode !== "execute");
  useEffect(() => {
    if (!open) return;
    let stale = false;
    setError("");
    setReview(undefined);
    setSelected(undefined);
    setText("");
    setFile(0);
    void platform.workspaceSession({ action: "review", id: crypto.randomUUID(), run: row.run, generation: row.generation,
      ...(turn && { turn }) }).then(result => {
      if (stale) return;
      if (result.kind === "unsupported" && result.reason === "accountChanged") workspace.dispose();
      if (result.kind === "review") setReview(result);
      else setError(explanation(result));
    }).catch(() => { if (!stale) setError("Couldn’t check the files. Refresh to try again."); });
    return () => { stale = true; };
  }, [open, turn, refresh, row.run, row.generation, row.turn, platform, workspace]);

  const tooLong = new TextEncoder().encode(text).length > 4000;
  async function send() {
    if (!review?.version || !change || !selected || blocked || lock.current || review.drift || !text.trim() || tooLong) return;
    lock.current = true;
    setSending(true);
    try {
      const ok = await workspace.requestRevision(row.run, { version: review.version, path: change.path,
        ...selected, text, ...(turn && { turn }) });
      if (ok) { setText(""); setOpen(false); }
      else setError("We can’t confirm your comment reached the agent. Check the chat and refresh before sending again.");
    } catch { setError("We’re not sure your request was delivered. Check the chat before sending another."); }
    finally { lock.current = false; setSending(false); }
  }
  return <Dialog open={open} onOpenChange={value => {
    if (lock.current) return;
    setOpen(value);
    if (!value) { setReview(undefined); setSelected(undefined); setText(""); }
  }}>
    <DialogTrigger asChild><Button type="button" variant="outline" size="sm"><Icon name="file" />Review changes</Button></DialogTrigger>
    <DialogContent className="max-h-[90dvh] min-w-0 grid-cols-1 overflow-y-auto sm:max-w-3xl">
      <DialogHeader>
        <DialogTitle>Review changes</DialogTitle>
        <DialogDescription>This compares files on this {platform.strings.device} only. Catalyst can’t tell who made each change or undo it safely.</DialogDescription>
      </DialogHeader>
      <div className="flex flex-wrap items-center gap-2 [&_[data-slot=native-select-wrapper]]:min-w-0 [&_[data-slot=native-select-wrapper]]:flex-1">
        <NativeSelect aria-label="Review scope" value={turn} disabled={sending} onChange={event => { setText(""); setTurn(event.target.value); }}>
          <NativeSelectOption value="">Entire conversation</NativeSelectOption>
          {row.messages.map((message, i) => i >= row.messages.length - 4 && message.turn !== row.turn && <NativeSelectOption key={message.turn} value={message.turn}>
            Turn {i + 1} · {message.text.slice(0, 64) || "Attachment"}
          </NativeSelectOption>)}
        </NativeSelect>
        <Button variant="outline" size="sm" disabled={sending} onClick={() => setRefresh(n => n + 1)}><Icon name="refresh" />Refresh</Button>
      </div>
      <ReviewEvidence key={turn} row={row} turn={turn} />
      {error && <p role="alert" className="text-sm">{error}</p>}
      {!review && !error && <p role="status">Comparing files…</p>}
      {review && <div className="min-w-0 space-y-3 text-sm">
        <p data-user-content="" className="wrap-anywhere">{review.changes.length} {review.changes.length === 1 ? "file" : "files"} · {review.git}</p>
        {review.incomplete && <p role="status">Some files may be missing, such as hidden, private, generated or very large files.</p>}
        {review.drift && <p role="alert">The project changed since this comparison. Refresh and check the current files.</p>}
        {!change ? <p>No changes found in the files compared.</p> : <>
          <div className="[&_[data-slot=native-select-wrapper]]:w-full">
            <NativeSelect aria-label="Changed file" value={file} disabled={sending} onChange={event => {
              setFile(Number(event.target.value)); setSelected(undefined); setText("");
            }}>
              {review.changes.map((item, i) => <NativeSelectOption key={i} value={i}>{item.status} · {item.path}</NativeSelectOption>)}
            </NativeSelect>
          </div>
          <Comparison key={file} change={change} selected={selected} choose={point => {
            if (!sending && (point.side !== selected?.side || point.line !== selected.line)) {
              setText("");
              setSelected(point);
            }
          }} />
          {selected && <div className="space-y-2 border-t pt-3">
            <p>Comment on {selected.side} line {selected.line}</p>
            <Textarea aria-label="Comment" value={text} disabled={sending} onChange={e => setText(e.target.value)} />
            <p className="text-xs text-muted-foreground">Send your comment to {toolName(row.provider)} with the line it’s about. The agent may change files.</p>
            {tooLong && <p role="alert">Keep the comment under 4,000 characters.</p>}
            {blocked && <p role="status">You can send this when the chat is connected, in Make changes mode, and not busy.</p>}
            <Button disabled={!!blocked || sending || !!error || !review.version || review.drift || !text.trim() || tooLong} onClick={send}>Send to agent</Button>
          </div>}
        </>}
      </div>}
    </DialogContent>
  </Dialog>;
}
