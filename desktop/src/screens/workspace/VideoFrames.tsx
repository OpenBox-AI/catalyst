import { useEffect, useId, useRef, useState } from "react";
import { Button } from "@/components/ui/button";
import { Input } from "@/components/ui/input";
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from "@/components/ui/dialog";
import type { WorkspaceAttachment } from "../../platform/workspace";
import { attachmentError, excludeFile, prepareFile } from "./attachments";

interface Props {
  file: File;
  onAdd: (items: WorkspaceAttachment[]) => void;
  onCancel: () => void;
}

interface Frame {
  seconds: number;
  image: WorkspaceAttachment;
  selected: boolean;
}

function metadata(file: File, signal: AbortSignal) {
  return new Promise<number>((resolve, reject) => {
    if (!file.type.startsWith("video/") || !file.size || file.size > 256 * 1024 * 1024 ||
      excludeFile(file.webkitRelativePath || file.name)) {
      reject(new Error("Choose a recording under 256 MB."));
      return;
    }
    const video = document.createElement("video");
    const url = URL.createObjectURL(file);
    const timer = setTimeout(fail, 12000);
    function release() {
      clearTimeout(timer);
      signal.removeEventListener("abort", fail);
      video.onloadedmetadata = video.onerror = null;
      video.removeAttribute("src");
      URL.revokeObjectURL(url);
    }
    function fail() {
      release();
      reject(new Error("This recording couldn’t be opened. Try a different format or attach screenshots."));
    }
    signal.addEventListener("abort", fail);
    video.onloadedmetadata = () => {
      const { duration, videoWidth, videoHeight } = video;
      release();
      if (!Number.isFinite(duration) || duration <= 0 || duration > 1800 ||
        !videoWidth || !videoHeight || videoWidth * videoHeight > 34_000_000) {
        reject(new Error("Choose a recording under 30 minutes, at a lower resolution."));
      } else resolve(duration);
    };
    video.preload = "metadata";
    video.muted = true;
    video.src = url;
  });
}

export default function VideoFrames({ file, onAdd, onCancel }: Props) {
  const [frames, setFrames] = useState<Frame[]>([]);
  const [duration, setDuration] = useState(0);
  const [time, setTime] = useState("");
  const [pending, setPending] = useState(true);
  const [error, setError] = useState("");
  const id = useId();
  const active = useRef<AbortSignal | null>(null);

  useEffect(() => {
    const controller = new AbortController();
    const { signal } = controller;
    active.current = signal;
    setFrames([]);
    setDuration(0);
    setTime("");
    setPending(true);
    setError("");
    async function suggest() {
      try {
        const length = await metadata(file, signal);
        if (signal.aborted) return;
        setDuration(length);
        const times = new Set([0.1, 0.5, 0.9].map(fraction => Math.floor(length * fraction * 100) / 100));
        // Keep only one decoder active, even for large recordings.
        for (const seconds of times) {
          const image = await prepareFile(file, seconds);
          if (signal.aborted) return;
          setFrames(previous => [...previous, { seconds, image, selected: true }]);
        }
      } catch (reason) {
        if (!signal.aborted) setError((reason as Error).message);
      } finally {
        if (!signal.aborted) setPending(false);
      }
    }
    void suggest();
    return () => controller.abort();
  }, [file]);

  const chosen = frames.filter(frame => frame.selected).map(frame => frame.image);
  const tooLarge = attachmentError(chosen, "");
  async function preview() {
    const signal = active.current;
    if (!signal || signal.aborted || pending || frames.length >= 8) return;
    const seconds = Number(time);
    if (!time.trim() || !Number.isFinite(seconds) || seconds < 0 || seconds >= duration ||
        Number(seconds.toFixed(2)) !== seconds) {
      setError("Enter a time within the recording using up to two decimal places.");
      return;
    }
    if (frames.some(frame => frame.seconds === seconds)) {
      setError("That time is already shown. Select the frame below.");
      return;
    }
    setPending(true);
    setError("");
    try {
      const image = await prepareFile(file, seconds);
      if (signal.aborted) return;
      setFrames(previous => [...previous, { seconds, image, selected: true }].sort((a, b) => a.seconds - b.seconds));
      setTime("");
    } catch (reason) {
      if (!signal.aborted) setError((reason as Error).message);
    } finally {
      if (!signal.aborted) setPending(false);
    }
  }

  return <Dialog open onOpenChange={open => { if (!open) onCancel(); }}>
    <DialogContent className="max-h-[90vh] overflow-y-auto sm:max-w-xl">
      <DialogHeader>
        <DialogTitle>Choose video frames</DialogTitle>
        <DialogDescription>
          Previewed on this device. When you send your message, your coding agent receives only the selected
          images with the filename and timestamps. The recording, its audio and everything between the frames aren’t sent.
        </DialogDescription>
      </DialogHeader>
      <p className="wrap-anywhere text-sm font-medium"><bdi>{file.name}</bdi>{duration > 0 && " · " + duration.toFixed(2) + " s"}</p>
      {duration > 0 && <>
        <div className="flex flex-wrap items-end gap-2">
          <label htmlFor={id} className="min-w-28 flex-1 text-sm">Time in seconds
            <Input id={id} type="number" min={0} max={(Math.ceil(duration * 100) - 1) / 100}
              step="0.01" value={time} onChange={event => { setTime(event.target.value); setError(""); }}
              onKeyDown={event => {
                if (event.key === "Enter" && !event.nativeEvent.isComposing) {
                  event.preventDefault();
                  if (!pending && frames.length < 8) void preview();
                }
              }} />
          </label>
          <Button type="button" variant="outline" disabled={pending || frames.length >= 8 || !time} onClick={preview}>Preview frame</Button>
        </div>
        <div role="group" aria-label="Frames in time order" className="grid grid-cols-2 gap-2 sm:grid-cols-3">
          {frames.map(frame => {
            const label = frame.seconds.toFixed(2) + " s";
            return <div key={frame.seconds} className="min-w-0 text-center">
              <Button type="button" variant="outline" aria-pressed={frame.selected}
                className="h-auto w-full flex-col gap-1 p-1 aria-pressed:border-primary aria-pressed:bg-accent"
                aria-label={"Frame at " + label}
                onClick={() => setFrames(items => items.map(item => item === frame ? { ...item, selected: !item.selected } : item))}>
                <img alt="" className="aspect-video w-full rounded-sm bg-muted object-contain" src={"data:image/jpeg;base64," + frame.image.data} />
                <span className="tabular-nums">{frame.selected && "✓ "}{label}</span>
              </Button>
              <Button type="button" variant="ghost" size="sm" aria-label={"Remove frame at " + label}
                onClick={() => setFrames(items => items.filter(item => item !== frame))}>Remove</Button>
            </div>;
          })}
        </div>
      </>}
      <p role="status" className="text-sm text-muted-foreground">{pending ? "Preparing local previews…" :
        frames.length === 8 ? "Remove a preview to choose another time." : chosen.length + (chosen.length === 1 ? " frame selected" : " frames selected")}</p>
      {(error || tooLarge) && <p role="alert" className="text-sm text-tint-error-foreground">{error || tooLarge}</p>}
      <DialogFooter>
        <Button type="button" variant="outline" onClick={onCancel}>Cancel</Button>
        <Button type="button" disabled={pending || !chosen.length || !!tooLarge} onClick={() => onAdd(chosen)}>Add to draft</Button>
      </DialogFooter>
    </DialogContent>
  </Dialog>;
}
