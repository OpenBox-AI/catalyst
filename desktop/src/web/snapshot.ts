// `?data=snapshot` (formerly real-data.html): replays a capture of this Mac's real CLI output
// (read from real-data-snapshot/snapshot.json) through the app's own bridge.
// Read-only by construction: nothing here runs the CLI, so every write answers with an error.
// Requests the capture does not hold are kept in window.__realDataMisses so a later capture can add them.
// Its storage is the in-memory shim, so nothing it saves reaches the live page.
import "./sim/storage-shim";
import { createBridge, type CliTransport } from "../cli/bridge";
import { type OnboardingStep, clearOnboardingProgress, markOnboardingComplete } from "../onboarding-progress";
import { openFromUrl, type WebMode } from "./mode";
import { browserPlatform } from "./platform";

type Entry = { lines: string[]; code: number; stderr: string };
type Snapshot = { captured_at?: string; entries: Record<string, Entry> };

/** `--as-of` is the time of the click, so a capture cannot hold it exactly: match without it. */
const withoutAsOf = (args: string[]) => args.filter((a, i) => a !== "--as-of" && args[i - 1] !== "--as-of");
const wait = (ms: number) => new Promise((resolve) => window.setTimeout(resolve, ms));
const STEPS: readonly OnboardingStep[] = ["beta", "welcome", "admin", "account", "agents", "settings", "done", "scan", "vault", "multiplayer", "ready"];

/** Loads the capture and answers the app's reads from it. */
export async function snapshotMode(query: URLSearchParams): Promise<WebMode> {
  // No capture yet (or an unreadable one) replays nothing: every read then says it is not in the snapshot.
  const snapshot: Snapshot = await fetch("/real-data-snapshot/snapshot.json").then((r) => (r.ok ? r.json() : { entries: {} })).catch(() => ({ entries: {} }));
  const misses = new Map<string, { args: string[]; stdin: string | null }>();
  (window as unknown as { __realDataMisses: () => unknown[] }).__realDataMisses = () => [...misses.values()];
  const loose = new Map<string, Entry>();
  for (const [k, entry] of Object.entries(snapshot.entries)) {
    const [args, stdin] = JSON.parse(k) as [string[], string | null];
    loose.set(JSON.stringify([withoutAsOf(args), stdin]), entry);
  }

  const transport: CliTransport = {
    async run(args, stdin, onLine) {
      const k = JSON.stringify([args, stdin ?? null]);
      const entry = snapshot.entries[k] ?? loose.get(JSON.stringify([withoutAsOf(args), stdin ?? null]));
      if (!entry) {
        misses.set(k, { args: withoutAsOf(args), stdin: stdin ?? null });
        return { code: 1, stderr: `not in the captured snapshot: ${args.join(" ")}` };
      }
      entry.lines.forEach(onLine);
      return { code: entry.code, stderr: entry.stderr };
    },
  };
  const bridge = createBridge(transport);

  const statusLine = snapshot.entries[JSON.stringify([["status", "--summary"], null])]?.lines.find((l) => l.includes("\"mode\""));
  const mode = statusLine && JSON.parse(statusLine).mode === "standalone" ? "standalone" : "org";
  const setupStep = STEPS.find((s) => s === query.get("onboarding"));
  if (setupStep) clearOnboardingProgress();
  else markOnboardingComplete(mode);

  /** Opens what the URL names (`openFromUrl`); with ?meter=1 it then writes the word meter's JSON into
   *  the page for scripts/copy-sweep.mjs. */
  async function afterRender() {
    await openFromUrl(query);
    if (query.get("meter")) {
      await wait(2500);
      const { measure } = await import("../testing/word-meter");
      const out = document.createElement("pre");
      out.id = "meter-result";
      out.hidden = true;
      out.textContent = JSON.stringify(measure(document.getElementById("root") ?? document.body));
      document.body.append(out);
    }
  }

  return {
    runCli: bridge.runCli,
    platform: browserPlatform({
      runAdmin: () => bridge.runCli(["status", "--summary"]),
      chooseFolder: async () => null,
      // Notifications are read-only here, as every write is.
      notificationsOn: true,
    }),
    setupStep,
    label: `Captured real data${snapshot.captured_at ? ` from ${snapshot.captured_at}` : ""} · read-only replay`,
    afterRender: () => void afterRender(),
  };
}
