import { describe, expect, it } from "vitest";
import { macosStrings } from "./macos/strings";
import { stringsFor, withDevice } from "./strings";
import { windowsStrings } from "./windows/strings";

const WEBVIEW2 = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0";
const WEBVIEW2_ARM = "Mozilla/5.0 (Windows NT 10.0; ARM64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36 Edg/131.0.0.0";
const WKWEBVIEW = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko)";

describe("platform strings", () => {
  it("picks Windows wording on x64 and arm64 WebView2, and macOS wording elsewhere", () => {
    expect(stringsFor(WEBVIEW2)).toBe(windowsStrings);
    expect(stringsFor(WEBVIEW2_ARM)).toBe(windowsStrings);
    expect(stringsFor(WKWEBVIEW)).toBe(macosStrings);
    expect(windowsStrings.device).toBe("PC");
    expect(macosStrings.device).toBe("Mac");
  });

  it("lets previews select either OS without changing the default for real windows", () => {
    expect(stringsFor(WKWEBVIEW, "windows")).toBe(windowsStrings);
    expect(stringsFor(WEBVIEW2, "macos")).toBe(macosStrings);
    expect(stringsFor(WEBVIEW2, null)).toBe(windowsStrings);
  });

  it("keeps Mac prompts, credentials and shortcut symbols out of the Windows catalog", () => {
    expect(JSON.stringify(windowsStrings)).not.toMatch(/\bMac\b|macOS|Keychain|Touch ID|System Settings|⌘|\/Library\//i);
    expect(windowsStrings.hooksAdmin.explain).toContain("Windows");
  });

  it("fills {device} with this computer's word", () => {
    expect(withDevice("Rules and records stay on this {device}.", "PC")).toBe("Rules and records stay on this PC.");
    expect(withDevice("No device here.", "PC")).toBe("No device here.");
  });
});
