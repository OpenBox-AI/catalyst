import { toJpeg, toPng } from "html-to-image";

/** Images a developer can attach; anything else is turned away. */
export const IMAGE_TYPES = ["image/png", "image/jpeg", "image/gif", "image/webp"];
/** PNG and JPEG files up to this size are sent as they are; others are re-encoded smaller. */
const KEEP_AS_IS = 1_500_000;
const MAX_SIDE = 2000;

/** Above this many characters a capture is sent as a JPEG instead (the app takes 4 MB of base64 per image). */
const MAX_PNG_URL = 3_000_000;

/**
 * A picture of the OpenBox window only, drawn from the page itself: nothing
 * else on the screen is in it and macOS asks for no permission. Dialogs (the
 * feedback window included) are left out, and the app's own fonts are used.
 */
export async function captureApp(): Promise<string> {
  // Dialogs portal to <body>, outside this root, so the capture leaves them out.
  const root = document.querySelector<HTMLElement>("[data-capture-root]") ?? document.body;
  const options = {
    pixelRatio: Math.min(2, window.devicePixelRatio || 1),
    backgroundColor: getComputedStyle(document.body).backgroundColor,
    filter: (node: HTMLElement) => !(node instanceof HTMLElement && node.hasAttribute("data-finops-private")),
  };
  const png = await toPng(root, options);
  return png.length <= MAX_PNG_URL ? png : toJpeg(root, { ...options, quality: 0.9 });
}

function readAsDataUrl(file: Blob): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => resolve(String(reader.result));
    reader.onerror = () => reject(reader.error ?? new Error("unreadable image"));
    reader.readAsDataURL(file);
  });
}

function load(src: string): Promise<HTMLImageElement> {
  return new Promise((resolve, reject) => {
    const img = new Image();
    img.onload = () => resolve(img);
    img.onerror = () => reject(new Error("not an image"));
    img.src = src;
  });
}

/**
 * A picked, pasted or dropped image as a PNG or JPEG data URL. A small PNG or
 * JPEG stays as it is; anything larger, or another format, is redrawn as a
 * JPEG at most 2000 pixels on its longer side.
 */
export async function imageFromFile(file: Blob): Promise<string> {
  const url = await readAsDataUrl(file);
  if ((file.type === "image/png" || file.type === "image/jpeg") && file.size <= KEEP_AS_IS) return url;
  const img = await load(url);
  const scale = Math.min(1, MAX_SIDE / Math.max(img.naturalWidth, img.naturalHeight));
  const canvas = document.createElement("canvas");
  canvas.width = Math.max(1, Math.round(img.naturalWidth * scale));
  canvas.height = Math.max(1, Math.round(img.naturalHeight * scale));
  const ctx = canvas.getContext("2d");
  if (!ctx) throw new Error("no canvas");
  ctx.fillStyle = "#fff";
  ctx.fillRect(0, 0, canvas.width, canvas.height);
  ctx.drawImage(img, 0, 0, canvas.width, canvas.height);
  return canvas.toDataURL("image/jpeg", 0.85);
}
