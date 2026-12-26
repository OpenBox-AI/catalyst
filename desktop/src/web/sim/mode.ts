// `?data=sim` (and the offline file): the app over the simulated CLI, in memory. Setup, protecting an
// agent, rules and Costs changes all work against the simulation; nothing on this Mac is read or changed.
// The page's storage is the in-memory shim, so a reload starts from the same simulated Mac.
import { resetStorage } from "./storage-shim";
import { WorkspaceGovernance } from "./workspace-governance";
import { simulatedWorkspace } from "./workspace";
import { sessionList } from "./sample-story";
import { createBridge } from "../../cli/bridge";
import { noIngestTransport } from "../../cli/index-freshness";
import { directReadTransport } from "../../cli/store-read";
import { type OnboardingStep, clearOnboardingProgress, markOnboardingComplete } from "../../onboarding-progress";
import { stringsFor } from "../../platform/strings";
import { windowsStrings } from "../../platform/windows/strings";
import { openFromUrl, type WebMode } from "../mode";
import { browserPlatform } from "../platform";
import type { SetupState } from "../../platform/types";
import { freshMachine, simulatedDownloads, simulatedSetup, PROVIDERS, resetState, setUpMachine, transport, type Provider } from "./cli";

const STEPS: readonly OnboardingStep[] = ["beta", "welcome", "admin", "account", "agents", "settings", "done", "scan", "vault", "multiplayer", "ready"];
// The simulation keeps no local store, so every cached read takes the CLI path, as on a Mac without one.
const noStore = async () => ({ kind: "fallback" as const, reason: "store_missing" });

/** `?onboarding=<step>` opens setup at that step on a fresh simulated Mac; otherwise the Mac is set up.
 *  Start Over makes it a fresh one again, whatever the page shows. `?os=windows` shows the screens, the
 *  tours and this page's own note in Windows wording ("this PC"), as the fixtures page does.
 *  `&signedOut=codex,muse` signs those agents' own CLIs out, `&missing=codex` leaves those not installed,
 *  and `&signInFails=1` makes the simulated
 *  browser refuse a sign-in. `&adminFails=1` fails the administrator step on the engine's signature, and
 *  `&adminFails=cancelled` as a declined administrator prompt. */
export function simMode(query: URLSearchParams): WebMode {
  const strings = stringsFor(navigator.userAgent, query.get("os"));
  const setupStep = STEPS.find((s) => s === query.get("onboarding"));
  const useDownloads = setupStep === "welcome" || setupStep === "agents" || query.get("agentDownloads") === "1";
  const signedOut = (query.get("signedOut") ?? (useDownloads ? PROVIDERS.join(",") : "")).split(",")
    .filter((p): p is Provider => (PROVIDERS as string[]).includes(p));
  const downloads = useDownloads ? {
    runtimes: { "claude-code": "missing" as const, codex: "missing" as const, muse: "missing" as const },
    failDownload: PROVIDERS.find((p) => p === query.get("failDownload")),
  } : {};
  const missing = (query.get("missing") ?? "").split(",").filter((p): p is Provider => (PROVIDERS as string[]).includes(p));
  resetState({ ...(setupStep ? freshMachine(strings) : setUpMachine(strings)), ...downloads, signedOut, missing,
    signInOutcome: query.get("signInFails") === "1" ? "fail" : "approve" });
  if (setupStep) clearOnboardingProgress();
  else markOnboardingComplete("standalone");
  const governance = new WorkspaceGovernance();
  const bridge = createBridge(directReadTransport(noIngestTransport(governance.transport(transport)), noStore));
  const scenario = query.get("setupState");
  const setup = { ...simulatedSetup };
  if (scenario === "recovery_required" || scenario === "rolled_back" || scenario === "awaiting_browser") {
    setup.setupStatus = async () => ({ phase: scenario, message: "Simulated setup state for interface review; no native installation ran.",
      ...(scenario === "awaiting_browser" ? { browser: { url: "https://example.com", code: "DEMO-1234" } } : {}) });
  }
  const windows = strings === windowsStrings;
  if (query.get("adminFails") === "1") {
    setup.finishOnboarding = async () => ({ phase: "rolled_back", message: "Simulated setup restored.", admin_failure: { ok: false, prompted: false, kind: "engine_signature", may_have_applied: false,
      detail: windows
        ? "this copy of OpenBox cannot install its engine: the Windows signature is invalid. Nothing was changed"
        : "this copy of OpenBox cannot install its engine: /Applications/OpenBox.app/Contents/MacOS/openbox is not signed with the hardened runtime (codesign -o runtime). Nothing was changed" } });
  } else if (query.get("adminFails") === "cancelled") {
    // What a declined prompt reports: the CLI's own message on Windows, osascript's on macOS.
    setup.finishOnboarding = async ({ providers }) => ({ phase: "rolled_back", message: "Simulated setup restored.", admin_failure: { ok: false, prompted: true, kind: "cancelled", may_have_applied: false,
      detail: windows
        ? `the administrator step was declined, so OpenBox's hooks were not installed for ${providers.join(", ")}. Nothing was changed; anything installed before keeps working. Run the same command again to retry`
        : "The administrator prompt was cancelled, so this administrator step changed nothing." } });
  }
  if (query.get("setupFails") === "1") {
    setup.finishOnboarding = async () => ({ phase: "rolled_back", message: "Simulated installation failed. The simulated machine is unchanged.", error: "Could not finish setting up the second agent." } satisfies SetupState);
  }
  return {
    runCli: bridge.runCli,
    platform: {
      ...browserPlatform({ setup, ...(useDownloads ? { agentDownloads: simulatedDownloads } : {}), runAdmin: () => bridge.runCli(["status", "--summary"]), chooseFolder: async () => "/workspace/openbox", strings }),
      workspaceSimulation: true,
      workspaceSession: simulatedWorkspace(sessionList, setup.setupPrerequisites, governance),
      // ?workspaceSupport=untested: Claude Code lacks a required command option.
      ...(query.get("workspaceSupport") === "untested" ? {
        workspaceAgentSupport: async (provider: string) => provider === "claude-code"
          ? { provider, installed: true, version: "2.1.353", source: "external-verified", ok: false, missing: "streaming JSON input" }
          : { provider, installed: true, version: provider === "codex" ? "0.172.0" : "1.5.0", source: "bundled", ok: provider === "codex", missing: provider === "codex" ? null : "source" },
      } : {}),
    },
    setupStep,
    label: `Simulated data · nothing on this ${strings.device} is read or changed`,
    afterRender: () => void openFromUrl(query),
    startOver: () => {
      resetState({ ...freshMachine(strings), ...downloads, signedOut });
      governance.clear();
      resetStorage();
    },
  };
}
