// The default data mode: this Mac's real OpenBox, through the same transport stack the desktop app
// builds in src/cli/bridge.ts, with the Tauri commands replaced by the web bridge (`server.ts`). Reads
// and writes behave as in the app; native-only actions, and the uninstall steps only the signed app
// can finish, are browser stand-ins.
import type { SetupPrerequisites } from "../../platform/types";
import { createBridge } from "../../cli/bridge";
import { noIngestTransport } from "../../cli/index-freshness";
import { directReadTransport } from "../../cli/store-read";
import type { OnboardingStep } from "../../onboarding-progress";
import { openFromUrl, type WebMode } from "../mode";
import { browserPlatform } from "../platform";
import { desktopOnlyStandIns, httpStoreReader, httpTransport, liveBinary } from "./client";

const STEPS: readonly OnboardingStep[] = ["beta", "welcome", "admin", "account", "agents", "settings", "done", "scan", "vault", "multiplayer", "ready"];

export async function liveMode(query: URLSearchParams): Promise<WebMode> {
  const bridge = createBridge(directReadTransport(noIngestTransport(desktopOnlyStandIns(httpTransport())), httpStoreReader));
  const setupPrerequisites = async (): Promise<SetupPrerequisites> => {
    const result = await bridge.runCli(["setup", "prerequisites"]).done;
    if (result.kind !== "document") throw new Error("Could not check setup prerequisites.");
    const document = result.body as unknown as SetupPrerequisites;
    return { ...document, setup_blocked_reason: document.setup_blocked_reason ?? "Finish setup in the Catalyst desktop app. This browser view only checks prerequisites." };
  };
  const setupStep = STEPS.find((s) => s === query.get("onboarding"));
  // A governed hook can belong to a partial installation. Preserve existing completion evidence;
  // visiting this preview neither creates nor clears it. Native setup is required to finish.
  const { bin, source } = await liveBinary().catch(() => ({ bin: null, source: null }));
  return {
    runCli: bridge.runCli,
    platform: browserPlatform({ setup: { setupPrerequisites } }),
    setupStep,
    label: bin ? `Live · ${bin}${source === "OPENBOX_BIN" ? " (OPENBOX_BIN)" : ""}` : "Live · no openbox CLI found",
    afterRender: () => void openFromUrl(query),
  };
}
