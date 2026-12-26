import type { WorkspaceAttachment } from "../../platform/workspace";

const bytes = (value: string) => new TextEncoder().encode(value).length;
export const reference = /(?:^|\s)@([^\s@:]+)(?::(\d+)(?:-(\d+))?)?(?=\s|$)/u;
export const hasReference = (text: string) => reference.test(text);


export function attachmentError(items: WorkspaceAttachment[], text: string) {
  if (items.length > 8) return "Attach up to eight items at a time.";
  if (items.some(item => bytes(item.name) > 256 || !item.name || !item.data)) return "Files can’t be empty, and names must be shorter.";
  if (items.reduce((n, item) => n + bytes(item.name + item.mime + item.data), 0) > 88 * 1024 ||
      bytes(JSON.stringify({ attachments: items, text })) > 127 * 1024) {
    return "The message is too large. Remove an attachment or select a smaller area.";
  }
  if (bytes(text) > 65536) return "Shorten the message to 64 KiB or less.";
  return undefined;
}

export function excludeFile(name: string) {
  return name.startsWith("@") || name.split(/[\\/]/).some(part =>
    /^(?:\.|node_modules$|target$|dist$|build$|id_(?:rsa|ed25519)|credentials(?:\.|$))|\.(?:pem|key|p12|pfx|keystore)$/i.test(part));
}

function decode(file: File) {
  return new Promise<ArrayBuffer>((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(reader.result as ArrayBuffer);
    reader.onerror = () => reject(new Error("Couldn’t read the selected file."));
    reader.readAsArrayBuffer(file);
  });
}

function loaded(element: HTMLVideoElement | HTMLImageElement, event: string) {
  return new Promise<void>((resolve, reject) => {
    const timer = setTimeout(fail, 12000);
    function done() {
      clearTimeout(timer);
      element.removeEventListener(event, pass);
      element.removeEventListener("error", fail);
    }
    function pass() { done(); resolve(); }
    function fail() { done(); reject(new Error("Couldn’t open this file. Try a PNG, JPEG or MP4.")); }
    element.addEventListener(event, pass);
    element.addEventListener("error", fail);
  });
}

function capture(source: HTMLImageElement | HTMLVideoElement, name: string, budget: number): WorkspaceAttachment {
  const [width, height] = source instanceof HTMLImageElement ? [source.naturalWidth, source.naturalHeight] : [source.videoWidth, source.videoHeight];
  if (!width || !height || width * height > 34_000_000) throw new Error("Select a smaller image or recording.");
  const canvas = document.createElement("canvas");
  const context = canvas.getContext("2d");
  if (!context) throw new Error("Image preview is unavailable.");
  for (let scale = Math.min(1, 1600 / Math.max(width, height), Math.sqrt(1_000_000 / (width * height))); scale > 0.015; scale *= 0.75) {
    canvas.width = Math.max(1, Math.round(width * scale));
    canvas.height = Math.max(1, Math.round(height * scale));
    context.fillStyle = "white";
    context.fillRect(0, 0, canvas.width, canvas.height);
    context.drawImage(source, 0, 0, canvas.width, canvas.height);
    const data = canvas.toDataURL("image/jpeg", 0.86).split(",")[1];
    if (data && data.length <= budget) return { name, mime: "image/jpeg", data };
  }
  throw new Error("Select a smaller image.");
}

export async function prepareFile(file: File, seconds?: number): Promise<WorkspaceAttachment> {
  const name = file.webkitRelativePath || file.name;
  if (excludeFile(name) || !file.size) throw new Error("Hidden, sensitive or empty files can’t be attached.");
  const video = file.type.startsWith("video/");
  const image = file.type.startsWith("image/");
  if (file.size > (video ? 256 * 1024 * 1024 : image ? 20 * 1024 * 1024 : 65536)) throw new Error("File too large. Select a shorter clip, smaller image or text excerpt.");
  if (!image && !video) {
    const data = new TextDecoder("utf-8", { fatal: true }).decode(await decode(file));
    if (data.includes("\0") || !data.trim()) throw new Error("Choose a plain text file.");
    return { name, mime: "text/plain", data };
  }
  if (image && !/^image\/(png|jpeg|webp)$/i.test(file.type)) throw new Error("Choose a PNG, JPEG or WebP image.");
  const url = URL.createObjectURL(file);
  try {
    if (video) {
      const player = document.createElement("video");
      player.muted = true;
      player.preload = "auto";
      const ready = loaded(player, "loadeddata");
      player.src = url;
      await ready;
      if (!Number.isFinite(player.duration) || player.duration > 1800 || seconds == null || !Number.isFinite(seconds) || seconds < 0 || seconds >= player.duration)
        throw new Error("Choose a time inside a recording up to 30 minutes long.");
      if (seconds > 0) {
        const seek = loaded(player, "seeked");
        player.currentTime = seconds;
        await seek;
      }
      return capture(player, name + " at " + seconds.toFixed(2) + "s.jpg", 26000);
    }
    const img = new Image();
    const ready = loaded(img, "load");
    img.src = url;
    await ready;
    return capture(img, name, 82000);
  } finally { URL.revokeObjectURL(url); }
}
