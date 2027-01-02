import { useEffect, useRef, useState } from "react";
import { Input } from "@/components/ui/input";
import { Icon } from "../../ui/icons";
import { Button } from "@/components/ui/button";
import type { WorkspaceAttachment } from "../../platform/workspace";
import type { Draft } from "./command-picker";
import { attachmentError, excludeFile, notFound, prepareFile, undecided, unsettled, type CheckFiles, type Mention } from "./attachments";
import AttachmentList from "./AttachmentList";
import VideoFrames from "./VideoFrames";

export type ReadContext = (path: string, start?: number, end?: number) => Promise<string>;

/** What the developer has to decide about the @ words in a message, checked shortly after typing stops. */
export function useMentions(draft: Draft, check?: CheckFiles) {
  const [known, setKnown] = useState<{ check?: CheckFiles; present: Map<string, boolean | undefined> }>({ present: new Map() });
  const open = unsettled(draft);
  const words = open.map(m => m.path).join("\n");
  useEffect(() => {
    if (!words || !check) return;
    let stale = false;
    const timer = setTimeout(() => {
      const paths = words.split("\n");
      check(paths).then(reply => {
        if (!stale && reply.kind === "files") setKnown({ check, present: new Map(paths.map((path, i) => [path, reply.present[i]])) });
      }, () => {});
    }, 250);
    return () => { stale = true; clearTimeout(timer); };
  }, [words, check]);
  return undecided(open, path => check && known.check === check ? known.present.get(path) : undefined);
}

export function keepAsText(draft: Draft): Draft {
  return { ...draft, asText: [...draft.asText ?? [], ...unsettled(draft).map(m => m.raw)] };
}

export function useAttachments(draft: Draft, change: (next: Draft) => void, recipient: string, disabled?: boolean, read?: ReadContext, check?: CheckFiles) {
  const input = useRef<HTMLInputElement>(null);
  const folder = useRef<HTMLInputElement>(null);
  const [error, setError] = useState("");
  const [video, setVideo] = useState<File>();
  const [choices, setChoices] = useState<File[]>();
  const [skipped, setSkipped] = useState(0);
  const pending = useRef(0);
  const latest = useRef(draft);
  latest.current = draft;
  const changeRef = useRef(change);
  changeRef.current = change;
  useEffect(() => () => {
    pending.current++;
    if (latest.current.preparing) changeRef.current({ ...latest.current, preparing: false });
  }, []);
  const items = draft.attachments ?? [];
  const { found: [match], missing: [absent] } = useMentions(draft, check);
  function finish(add: WorkspaceAttachment[], reviewed?: Mention) {
    const current = latest.current;
    const attachments = [...(current.attachments ?? []), ...add];
    const problem = attachmentError(attachments, current.text);
    const text = reviewed ? (current.text.slice(0, reviewed.index) + current.text.slice(reviewed.index + reviewed.raw.length).replace(/^\s/, "")).trim() : current.text;
    change(problem ? { ...current, preparing: false } : { ...current, preparing: false, attachments, text });
    setError(problem ?? "");
    setVideo(undefined);
    setChoices(undefined);
  }
  async function load(task: () => Promise<WorkspaceAttachment[]>, ref?: Mention) {
    const op = ++pending.current;
    change({ ...draft, preparing: true });
    setError("");
    try {
      const added = await task();
      if (op === pending.current) finish(added, ref);
    } catch {
      if (op !== pending.current) return;
      setError(ref ? "Couldn’t verify that project file or line range. Check the path." :
        "Couldn’t attach this selection. Use a smaller image, UTF-8 file or compatible recording.");
      change({ ...latest.current, preparing: false });
    }
  }
  function add(files: File[]) {
    if (!files.length || disabled || video || draft.preparing && !choices) return;
    if (files.length + items.length > 8) return setError("Choose up to eight items per message.");
    if (files.some(f => f.type.startsWith("video/"))) {
      if (files.length !== 1 || !files[0] || files[0].size > 256 * 1024 * 1024 || excludeFile(files[0].name))
        return setError("Choose a single recording up to 256 MiB.");
      setError("");
      setVideo(files[0]);
      setChoices(undefined);
      change({ ...draft, preparing: true });
      return;
    }
    setChoices(undefined);
    void load(async () => {
      const added: WorkspaceAttachment[] = [];
      for (const file of files) added.push(await prepareFile(file));
      return added;
    });
  }
  const inactive = disabled || draft.preparing;
  return {
    add,
    buttons: <>
      <Input hidden ref={input} type="file" multiple aria-label="Choose attachments" onChange={e => {
        add(Array.from(e.target.files ?? [])); e.target.value = "";
      }} />
      <Input hidden ref={folder} type="file" multiple {...{ webkitdirectory: "" }} aria-label="Choose folder files" onChange={e => {
        const files = Array.from(e.target.files ?? []);
        e.target.value = "";
        if (!files.length) return;
        const eligible = files.filter(f => !excludeFile(f.webkitRelativePath) && f.size && f.size <= 65536).slice(0, 100);
        setSkipped(files.length - eligible.length);
        setChoices(eligible);
        change({ ...draft, preparing: true });
      }} />
      <Button type="button" size="icon-sm" variant="ghost" aria-label="Attach files" title="Attach files" disabled={inactive} onClick={() => input.current?.click()}><Icon name="clip" size={16} /></Button>
      <Button type="button" size="icon-sm" variant="ghost" aria-label="Select files from folder" title="Select files from folder" disabled={inactive} onClick={() => folder.current?.click()}><Icon name="folder" size={16} /></Button>
    </>,
    undecided: !!(match || absent),
    preview: <div className="space-y-1 text-xs not-empty:p-2">
      {items.length > 0 && <>
        <p className="text-muted-foreground">Sharing with {recipient}. Images are sent as smaller previews.</p>
        <AttachmentList items={items} remove={inactive ? undefined : i => {
          setError(""); change({ ...draft, attachments: items.filter((_, index) => index !== i) });
        }} />
      </>}
      {match && read && <Button type="button" variant="outline" size="sm" disabled={inactive} onClick={() => void load(async () => [{
        name: match.raw, mime: "text/plain", data: await read(match.path, match.start, match.end),
      }], match)}>Preview {match.raw}</Button>}
      {!match && absent && <p role="status">{notFound(absent)}</p>}
      {(match || absent) && <Button type="button" size="sm" variant="ghost" disabled={inactive} onClick={() => change(keepAsText(draft))}>Keep @ mentions as text</Button>}
      {video && <VideoFrames file={video} onAdd={finish} onCancel={() => finish([])} />}
      {choices && <div className="max-h-44 overflow-auto">
        <p>{skipped} {skipped === 1 ? "file" : "files"} left out (hidden, private, empty, too large, or over the 100-file limit).</p>
        <Button type="button" size="sm" variant="outline" onClick={() => finish([])}>Cancel selection</Button>
        {choices.map(file => <Button key={file.webkitRelativePath} type="button" className="block" size="sm" variant="ghost" onClick={() => add([file])}>{file.webkitRelativePath}</Button>)}
      </div>}
      {error && <p role="alert" className="text-tint-error-foreground">{error}</p>}
    </div>,
  };
}
