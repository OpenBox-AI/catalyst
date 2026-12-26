import { useEffect, useRef, useState, type ClipboardEvent, type DragEvent, type KeyboardEvent } from "react";
import { cn } from "cn";
import { Button as ShadButton } from "@/components/ui/button";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { Textarea } from "@/components/ui/textarea";
import { useApp } from "../app-context";
import { isBetaBuild } from "../beta";
import type { FeedbackKind } from "../platform/types";
import { messageOf } from "../cli/bridge";
import { Button, Field, SegmentedControl } from "./controls";
import { IMAGE_TYPES, captureApp, imageFromFile } from "./images";
import { Icon } from "./icons";
import { Note } from "./layout";
import { Badge, ErrorNote, Modal, Spinner } from "./parts";

const MAX_MESSAGE = 5000;
export const MAX_IMAGES = 5;
/** The kinds of feedback, as the chips name them. */
const KINDS: { value: FeedbackKind; label: string }[] = [
  { value: "broke", label: "Something broke" }, { value: "confusing", label: "Confusing" }, { value: "idea", label: "Idea" }, { value: "other", label: "Other" },
];

/**
 * Send feedback, from Help or from ⇧⌘F anywhere. ⇧⌘F opens it with the area the developer selected
 * (macOS's own screenshot), shown on top with Retake; from Help, Capture an Area… takes one. Without a
 * capture, a screenshot of this window goes instead (on unless turned off). Then: what kind of feedback
 * it is, the message, images from a file, a paste or a drop (each shown before sending and removable; up
 * to five in all, captures included), whether the OpenBox and macOS versions go with it, and an optional
 * reply address. ⌘↩ sends. Sent, it offers Send Another.
 */
export default function Feedback({ mode, request = 0, onClose }: { mode?: string; request?: number; onClose: () => void }) {
  const { platform } = useApp();
  const copy = platform.strings.feedback;
  const [message, setMessage] = useState("");
  const [email, setEmail] = useState("");
  const [images, setImages] = useState<string[]>([]);
  const [screenshot, setScreenshot] = useState(true);
  const [dragging, setDragging] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [sent, setSent] = useState(false);
  // The area ⇧⌘F (or Capture an Area…) took: only what was selected is sent.
  const [capture, setCapture] = useState<string | null>(null);
  const [capturing, setCapturing] = useState(false);
  const [canCapture, setCanCapture] = useState(true);
  const [kind, setKind] = useState<FeedbackKind | null>(null);
  const [versions, setVersions] = useState(true);
  const picker = useRef<HTMLInputElement>(null);

  const pending = useRef<{ request: number; capture: Promise<string | null> } | null>(null);
  // A capture the shortcut took before opening the form goes in as it opens, in place of this window's.
  useEffect(() => {
    let live = true;
    if (pending.current?.request !== request) pending.current = { request, capture: platform.takeFeedbackCapture() };
    void pending.current.capture.then((taken) => { if (live && taken) { setCapture(taken); setScreenshot(false); setSent(false); } }, () => undefined);
    void platform.screenCaptureAllowed().then((allowed) => { if (live) setCanCapture(allowed); }, () => undefined);
    return () => { live = false; };
  }, [platform, request]);

  /** macOS's interactive screenshot: the area replaces the last one; esc keeps what there was. */
  async function captureArea() {
    setCapturing(true);
    setError(null);
    try {
      const taken = await platform.captureScreenArea();
      if (taken) { setCapture(taken); setScreenshot(false); }
    } catch (e) {
      if (messageOf(e) === "not_allowed") setCanCapture(false);
      else setError(messageOf(e));
    } finally {
      setCapturing(false);
    }
  }

  const room = MAX_IMAGES - images.length - (capture ? 1 : 0);

  /** Adds what fits of read; note is shown first (a refused file type), then any problem reading. */
  async function attach(read: (() => Promise<string>)[], note: string | null = null) {
    setError(read.length > room ? `You can attach up to ${MAX_IMAGES} images.` : note);
    const added: string[] = [];
    for (const r of read.slice(0, Math.max(0, room))) {
      try {
        added.push(await r());
      } catch {
        setError("Catalyst couldn’t read one of the images.");
      }
    }
    setImages((current) => [...current, ...added].slice(0, MAX_IMAGES));
  }

  function attachFiles(files: FileList | File[] | null) {
    const all = Array.from(files ?? []);
    const usable = all.filter((f) => IMAGE_TYPES.includes(f.type));
    const note = usable.length < all.length ? "Only PNG, JPEG, GIF or WebP images can be attached." : null;
    if (usable.length > 0) void attach(usable.map((f) => () => imageFromFile(f)), note);
    else setError(note);
  }

  function onPaste(e: ClipboardEvent<HTMLTextAreaElement>) {
    const pictures = Array.from(e.clipboardData.files).filter((f) => IMAGE_TYPES.includes(f.type));
    if (pictures.length === 0) return;
    // A copied picture carries no text; a copied web page carries both, and its text still goes in.
    if (!e.clipboardData.getData("text/plain")) e.preventDefault();
    void attach(pictures.map((f) => () => imageFromFile(f)));
  }

  function onDrop(e: DragEvent) {
    e.preventDefault();
    setDragging(false);
    attachFiles(e.dataTransfer.files);
  }

  async function send() {
    setBusy(true);
    setError(null);
    try {
      let all = capture ? [capture, ...images] : images;
      if (screenshot && !capture && room > 0) {
        try {
          all = [...images, await captureApp()];
        } catch {
          setError("Catalyst couldn’t take a screenshot of this window. Turn off the screenshot to send without one.");
          return;
        }
      }
      await platform.sendFeedback({ message, email: email.trim() || undefined, images: all.length > 0 ? all : undefined, mode, ...(kind && { kind }), ...(!versions && { include_versions: false }) });
      platform.track("feedback_sent");
      setSent(true);
    } catch (e) {
      setError(messageOf(e));
    } finally {
      setBusy(false);
    }
  }

  /** A fresh form, for the next thing the developer noticed. */
  function another() {
    setSent(false); setMessage(""); setImages([]); setCapture(null); setKind(null); setScreenshot(true); setError(null);
  }
  /** ⌘↩ sends, from anywhere in the form. */
  function onKey(e: KeyboardEvent) {
    if (e.key === "Enter" && (e.metaKey || e.ctrlKey) && message.trim() && !busy) { e.preventDefault(); void send(); }
  }

  if (sent) {
    return (
      <Modal label="Send feedback" title="Send feedback" actions={<>
        <Button variant="secondary" onClick={another}>Send another</Button>
        <Button variant="primary" onClick={onClose} autoFocus>Done</Button>
      </>}>
        <p role="status" className="rounded-lg border border-badge-success-border bg-badge-success-bg px-4 py-3 text-sm text-foreground">Thanks. We read every piece of feedback.</p>
        {copy.captureShortcut && <Note className="text-sm">{copy.captureShortcut}</Note>}
      </Modal>
    );
  }

  return (
    <Modal
      label="Send feedback"
      title={<span className="flex items-center gap-2">Send feedback{isBetaBuild() && <Badge tone="brand">BETA</Badge>}</span>}
      actions={
        <>
          <Button variant="secondary" onClick={onClose} disabled={busy}>
            Cancel
          </Button>
          <Button variant="primary" title={copy.sendShortcut} onClick={() => void send()} disabled={busy || !message.trim()}>
            {busy && <Spinner />}
            {busy ? "Sending…" : "Send"}
          </Button>
        </>
      }
    >
      <div
        className="flex flex-col gap-4"
        onDragOver={(e) => {
          e.preventDefault();
          setDragging(true);
        }}
        onDragLeave={() => setDragging(false)}
        onDrop={onDrop}
        onKeyDown={onKey}
      >
        {capture && <figure className="flex min-w-0 flex-col gap-2">
          <img src={capture} alt="Your capture" className="max-h-48 w-full rounded-lg border bg-secondary object-contain" />
          <figcaption className="flex items-center gap-2">
            <Note className="min-w-0 flex-1">Only the area you selected is sent.</Note>
            <Button size="sm" variant="secondary" onClick={() => void captureArea()} disabled={busy || capturing}>{capturing && <Spinner />}Retake</Button>
            <Button size="sm" variant="tertiary" onClick={() => { setCapture(null); setScreenshot(false); }} disabled={busy || capturing}>Remove</Button>
          </figcaption>
        </figure>}
        <Textarea
          aria-label="Feedback"
          placeholder="What happened, and what did you expect?"
          rows={5}
          value={message}
          maxLength={MAX_MESSAGE}
          onChange={(e) => setMessage(e.target.value)}
          onPaste={onPaste}
          disabled={busy}
          autoFocus
          className={cn("resize-none", dragging && "border-dashed border-ring bg-secondary")}
        />
        <Note className="text-sm">It goes straight to the team. Never include passwords or project contents.</Note>
        <SegmentedControl label="Kind of feedback" value={kind} onChange={setKind} options={KINDS} />
        {!capture && <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
          <label className="flex items-center gap-2 text-sm text-foreground">
            <Checkbox checked={screenshot && room > 0} onCheckedChange={(on) => setScreenshot(on === true)} disabled={busy || room <= 0} />
            Include a screenshot of this window
          </label>
          {copy.captureShortcut && canCapture && <Button size="sm" variant="tertiary" onClick={() => void captureArea()} disabled={busy || capturing || room <= 0}>{capturing && <Spinner />}Capture an area…</Button>}
        </div>}
        {!canCapture && copy.capturePermission && <Note>{copy.capturePermission}</Note>}
        <div className="flex flex-col gap-2">
          {images.length > 0 && (
            <ul className="flex flex-wrap gap-2" aria-label="Attached images">
              {images.map((src, i) => (
                <li key={src.slice(-32) + i} className="relative size-16 overflow-hidden rounded-md border bg-secondary">
                  <img src={src} alt={`Attached image ${i + 1}`} className="size-full object-contain" />
                  <ShadButton
                    type="button"
                    variant="secondary"
                    size="icon-xs"
                    className="absolute top-1 right-1 rounded-full"
                    aria-label={`Remove image ${i + 1}`}
                    onClick={() => setImages((current) => current.filter((_, j) => j !== i))}
                    disabled={busy}
                  >
                    <Icon name="close" />
                  </ShadButton>
                </li>
              ))}
            </ul>
          )}
          <div>
            <Button size="sm" variant="secondary" onClick={() => picker.current?.click()} disabled={busy || room <= 0}>
              Attach image…
            </Button>
          </div>
        </div>
        <label className="flex items-center gap-2 text-sm text-foreground">
          <Checkbox checked={versions} onCheckedChange={(on) => setVersions(on === true)} disabled={busy} />
          {copy.versions}
        </label>
        <Field label="Email (optional)" htmlFor="feedback-email">
          <Input id="feedback-email" type="email" placeholder="So we can reply" value={email} onChange={(e) => setEmail(e.target.value)} disabled={busy} />
        </Field>
        <Input
          ref={picker}
          type="file"
          accept={IMAGE_TYPES.join(",")}
          multiple
          hidden
          className="hidden"
          aria-label="Choose images"
          onChange={(e) => {
            attachFiles(e.target.files);
            e.target.value = "";
          }}
        />
        <ErrorNote message={error} />
      </div>
    </Modal>
  );
}
