import { useId, useLayoutEffect, useRef, useState, type ReactNode } from "react";
import { useAttachments, type ReadContext } from "./useAttachments";
import type { CheckFiles } from "./attachments";
import { Icon } from "../../ui/icons";
import { Button } from "@/components/ui/button";
import { Textarea } from "@/components/ui/textarea";
import type { WorkspaceCommand, WorkspaceProvider } from "../../platform/workspace";
import { toolName } from "../../ui/parts";
import { choices, edit, insert, submission, tokens, type Catalog, type Draft } from "./command-picker";

export { submission, type Draft };

interface Props {
  provider: WorkspaceProvider;
  draft: Draft;
  onChange: (draft: Draft) => void;
  catalog?: Catalog;
  onSend: () => void;
  onStop?: () => void;
  onQueue?: () => void;
  onReload?: () => void;
  disabled?: boolean;
  readContext?: ReadContext;
  /** Tells which @ words name a project file. Must stay the same function between renders. */
  checkFiles?: CheckFiles;
  initial?: boolean;
  autoFocus?: boolean;
  /** The message box's accessible name and placeholder, when the caller words them itself. */
  label?: string;
  placeholder?: string;
  /** Controls shown before Send (the session mode, on a new session). */
  extra?: ReactNode;
  /** Initial composers send through this button too (the Workspace start view). */
  sendButton?: boolean;
  /** Send stays off while the caller can't send yet (the agent is still being checked). */
  sendDisabled?: boolean;
}

function origin(source: string) {
  switch (source.toLowerCase()) {
    case "personal": case "user": return "Personal";
    case "project": case "repo": return "Project";
    default: return "";
  }
}

export default function Composer({ provider, draft, onChange, catalog, onSend, onStop, onQueue, onReload, disabled, initial, autoFocus, readContext, checkFiles, label, placeholder, extra, sendButton, sendDisabled }: Props) {
  const id = useId();
  const area = useRef<HTMLTextAreaElement>(null);
  const restore = useRef<number | null>(null);
  const [caret, setCaret] = useState(-1);
  const [active, setActive] = useState("");
  const [composing, setComposing] = useState(false);
  const current = catalog?.provider === provider ? catalog : undefined;
  const token = !disabled && !composing && caret > 0 && tokens(draft.text, provider).find(t => t.start < caret && caret <= t.end);
  const open = !!token && !!current;
  const options = open ? choices(current, token, caret) : [];
  const enabled = options.filter(e => e.enabled);
  const selected = enabled.find(e => e.id === active) ?? enabled[0];
  const activeId = selected && id + "-" + options.indexOf(selected);
  const result = submission(draft, current, provider);
  const error = "error" in result ? result.error : undefined;
  const name = toolName(provider);
  const files = useAttachments(draft, onChange, name, disabled, readContext, checkFiles);
  const canSend = !disabled && !sendDisabled && !composing && !error && !files.undecided && (initial || !!draft.text.trim() || !!draft.attachments?.length);

  useLayoutEffect(() => {
    if (restore.current !== null) {
      area.current?.focus();
      area.current?.setSelectionRange(restore.current, restore.current);
      restore.current = null;
    }
  }, [draft]);

  useLayoutEffect(() => {
    if (activeId) document.getElementById(activeId)?.scrollIntoView?.({ block: "nearest" });
  }, [activeId]);

  function pick(command: WorkspaceCommand) {
    if (!token || !current || !command.enabled) return;
    const next = insert(draft.text, token, command, current.revision);
    const end = next.selection!.end;
    restore.current = next.text[end] === " " ? end + 1 : end;
    setCaret(-1);
    onChange({ ...draft, ...next });
  }

  /** "/ commands": starts a command in an empty message, where the agent's commands and skills are offered. */
  function startCommand() {
    if (disabled || draft.preparing) return;
    if (draft.text.trim()) { area.current?.focus(); return; }
    restore.current = 1;
    setCaret(1);
    onChange(edit(draft, "/"));
  }

  function updateCaret(input: HTMLTextAreaElement) {
    setCaret(input.selectionStart === input.selectionEnd ? input.selectionStart : -1);
    setActive("");
  }

  return <div onDragOver={e => { if (e.dataTransfer.types.includes("Files")) e.preventDefault(); }}
    onDrop={e => { e.preventDefault(); files.add(Array.from(e.dataTransfer.files)); }}
    className="relative min-w-0 rounded-xl border border-input bg-card shadow-xs focus-within:border-ring focus-within:ring-2 focus-within:ring-ring/30">
    {open && <div className="absolute inset-x-0 bottom-full z-10 mb-1 max-h-48 overflow-y-auto rounded-lg border bg-popover p-1 text-sm text-popover-foreground shadow-md">
      <div role="listbox" aria-label="Commands and skills" id={id}>
        {options.map((entry, index) => <div key={entry.id} role="option" id={id + "-" + index}
          aria-selected={entry === selected} aria-disabled={!entry.enabled}
          className="cursor-pointer rounded-md px-3 py-2 wrap-anywhere aria-disabled:cursor-default aria-disabled:text-muted-foreground aria-selected:bg-accent aria-selected:text-accent-foreground"
          onMouseDown={event => event.preventDefault()} onMouseMove={() => entry.enabled && setActive(entry.id)}
          onClick={() => pick(entry)}>
          <div className="flex flex-wrap items-baseline gap-x-2">
            <bdi className="font-medium">{entry.trigger}{entry.label}</bdi>
            <span className="text-xs text-muted-foreground">{entry.hint}</span>
            <span className="ml-auto text-xs">{entry.enabled ? origin(entry.source) : "Unavailable"}</span>
          </div>
          {entry.description && <p className="line-clamp-2 text-xs text-muted-foreground">{entry.description}</p>}
        </div>)}
      </div>
      {!options.length && <p className="p-2 text-muted-foreground">No matching commands or skills</p>}
    </div>}
    <span role="status" className="sr-only">{open && (enabled.length ? enabled.length + " available. Use arrow keys and Enter to select." : "No available matches.")}</span>
    {/* The surrounding composite draws one shared focus ring for the message and controls. */}
    {files.preview}
    <Textarea readOnly={draft.preparing} onPaste={e => {
      if (e.clipboardData.files?.length) {
        e.preventDefault();
        files.add(Array.from(e.clipboardData.files));
      }
    }} data-slot="workspace-message" ref={area} value={draft.text} autoFocus={autoFocus} disabled={disabled}
      aria-label={label ?? (initial ? "First message" : "Message")} aria-describedby={id + "-note"}
      aria-autocomplete="list" aria-controls={open ? id : undefined} aria-activedescendant={activeId}
      placeholder={placeholder ?? (initial ? "First message (optional)" : "Reply to " + name + "…")}
      className="max-h-40 resize-none border-0 shadow-none dark:bg-transparent"
      onBlur={() => setCaret(-1)} onClick={event => updateCaret(event.currentTarget)}
      onKeyUp={event => {
        if (["ArrowLeft", "ArrowRight", "Home", "End"].includes(event.key)) updateCaret(event.currentTarget);
      }}
      onCompositionStart={() => setComposing(true)} onCompositionEnd={() => setComposing(false)}
      onChange={event => {
        updateCaret(event.currentTarget);
        onChange(edit(draft, event.currentTarget.value));
      }}
      onKeyDown={event => {
        if (composing || event.nativeEvent.isComposing || event.keyCode === 229) return;
        if (event.key === "Escape" && open) {
          event.stopPropagation();
          event.preventDefault();
          setCaret(-1);
          return;
        }
        if (event.shiftKey || event.altKey || event.metaKey || event.ctrlKey) return;
        if (open && selected && (event.key === "ArrowDown" || event.key === "ArrowUp")) {
          event.preventDefault();
          const step = event.key === "ArrowDown" ? 1 : -1;
          setActive(enabled[(enabled.indexOf(selected) + step + enabled.length) % enabled.length]!.id);
        } else if (open && selected && (event.key === "Tab" || event.key === "Enter")) {
          event.preventDefault();
          pick(selected);
        } else if (event.key === "Enter") {
          event.preventDefault();
          if (!open && canSend && !event.repeat) { if (onStop) onQueue?.(); else onSend(); }
        }
      }} />
    <div className="flex items-center gap-2 px-3 pt-1 pb-2 text-xs text-muted-foreground">
      {files.buttons}
      <Button type="button" size="sm" variant="ghost" className="h-7 px-2 text-xs text-muted-foreground" disabled={disabled || !!draft.preparing}
        title={current ? undefined : "Start with an empty message to see available commands and skills."} onClick={startCommand}>/ commands</Button>
      <span id={id + "-note"} className="min-w-0 flex-1">
        {draft.attachments?.length && error ? error : !current && initial ? (error ? "Clear the message and start the chat to choose a command or skill." : "") :
          !current && error ? "Commands can’t be checked right now. Remove the command to send your message." :
          !open && error ? error : !current ? "Suggestions unavailable" :
          provider === "codex" ? "$ skills" : ""}
      </span>
      {onReload && <Button type="button" size="icon-sm" variant="ghost" disabled={disabled} aria-label="Reload commands and skills" title="Reload commands and skills" onClick={onReload}><Icon name="refresh" size={16} /></Button>}
      {onStop && onQueue && <Button type="button" size="sm" variant="outline" disabled={!canSend} onClick={onQueue}>Send after this</Button>}
      {extra}
      {(!initial || sendButton) && (onStop ?
        <Button type="button" size="icon-sm" aria-label="Stop" title="Stop" disabled={disabled} onClick={onStop}><span className="size-3 rounded-xs bg-current" /></Button> :
        <Button type="button" size="icon-sm" aria-label="Send" title="Send" disabled={!canSend} onClick={onSend}><Icon name="handoff" className="-rotate-90" size={16} /></Button>)}
    </div>
  </div>;
}
