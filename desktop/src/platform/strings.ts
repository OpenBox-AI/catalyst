import { macosStrings } from "./macos/strings";
import type { PlatformStrings } from "./types";
import { windowsStrings } from "./windows/strings";

/** WebView2 and Windows browsers name Windows in their user agent. Only preview pages
 *  pass an explicit OS so either set of strings can be checked on the same computer. */
export function stringsFor(userAgent: string, previewOS?: string | null): PlatformStrings {
  if (previewOS === "windows") return windowsStrings;
  if (previewOS === "macos") return macosStrings;
  return userAgent.includes("Windows") ? windowsStrings : macosStrings;
}

/** Fills fixed copy written with "{device}" ("Redacted on this {device}") with this computer's word. */
export function withDevice(text: string, device: string): string {
  return text.replaceAll("{device}", device);
}
