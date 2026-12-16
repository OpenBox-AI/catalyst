import { useEffect, useRef, useState, type ReactNode } from "react";
import { Button } from "@/components/ui/button";
import type { StartupUpgradeBridge, StartupUpgradeState } from "../platform/types";
import { Spinner } from "./parts";
import { ManagedEngine } from "./ManagedEngine";

const checking: StartupUpgradeState = {
  phase: "checking",
  message: "Checking your OpenBox setup…",
};
const slowAfterMs = 30_000;
const stopLoadingAfterMs = 60_000;

function failed(error: unknown): StartupUpgradeState {
  return { phase: "blocked", message: String(error) };
}

export default function StartupUpgrade({ bridge, children }: { bridge: StartupUpgradeBridge; children: ReactNode }) {
  const [state, setState] = useState(checking);
  const [wait, setWait] = useState<"normal" | "slow" | "expired">("normal");
  const terminalEventVersion = useRef(0);
  const retrying = useRef(false);
  const loading = state.phase !== "ready" && state.phase !== "blocked";

  useEffect(() => {
    let active = true;
    let receivedEvent = false;
    let unsubscribe: (() => void) | undefined;
    const connect = async () => {
      unsubscribe = await bridge.subscribe((next) => {
        receivedEvent = true;
        if (active) {
          if (next.phase === "ready" || next.phase === "blocked") terminalEventVersion.current += 1;
          setState(next);
        }
      });
      if (!active) {
        unsubscribe();
        return;
      }
      const current = await bridge.status();
      if (active && !receivedEvent) setState(current);
    };
    void connect().catch((error: unknown) => {
      if (active && !receivedEvent) setState(failed(error));
    });
    return () => {
      active = false;
      unsubscribe?.();
    };
  }, [bridge]);

  useEffect(() => {
    if (!loading) return;
    const slow = window.setTimeout(() => setWait("slow"), slowAfterMs);
    const expired = window.setTimeout(() => setWait("expired"), stopLoadingAfterMs);
    return () => {
      window.clearTimeout(slow);
      window.clearTimeout(expired);
    };
  }, [loading]);

  if (state.phase === "ready") {
    return bridge.managedEngine ? <ManagedEngine bridge={bridge.managedEngine}>{children}</ManagedEngine> : children;
  }
  // The window stops spinning even if the native bridge has not sent a decision.
  const expired = loading && wait === "expired";
  const blocked = state.phase === "blocked" || expired;
  const timedOut = expired || state.reason === "startup_timeout";
  // Retrying can't help: the app keeps the agent's environment until it is reopened.
  const openedFromAgent = blocked && state.reason === "governed_session";
  const title = openedFromAgent
    ? "Reopen OpenBox Outside the Agent"
    : timedOut ? "OpenBox Needs More Time"
    : blocked ? "OpenBox Couldn’t Finish Updating" : "Preparing OpenBox";
  const retry = async () => {
    if (retrying.current) return;
    retrying.current = true;
    const version = terminalEventVersion.current;
    setWait("normal");
    setState(checking);
    try {
      const next = await bridge.retry();
      if (terminalEventVersion.current === version) setState(next);
    } catch (error: unknown) {
      if (terminalEventVersion.current === version) setState(failed(error));
    } finally {
      retrying.current = false;
    }
  };
  const message = expired
    ? "OpenBox hasn’t finished checking protection. If this message stays on screen, close and reopen OpenBox."
    : state.message;
  return (
    <main className="grid min-h-dvh place-items-center bg-background px-6 text-foreground">
      <div className="flex w-full max-w-md flex-col gap-4">
        <div role={blocked ? "alert" : "status"} className="flex flex-col gap-2">
          <h1 className="text-xl font-semibold">{title}</h1>
          <p className="text-sm text-muted-foreground">{message}</p>
          {!blocked && wait === "slow" && <p className="text-sm text-muted-foreground">This is taking longer than usual.</p>}
        </div>
        {!blocked && <Spinner />}
        {blocked && !openedFromAgent && !expired && (
          <Button className="self-end" disabled={state.retry_pending} onClick={() => void retry()}>
            {timedOut ? "Try Again" : "Retry Update"}
          </Button>
        )}
      </div>
    </main>
  );
}
