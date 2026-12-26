import { useEffect, useState } from "react";
import { useApp } from "../app-context";
import type { ProtectionLifecycleBridge, ProtectionLifecycleState } from "../platform/types";
import { Button } from "../ui/controls";
import { Callout } from "../ui/callout";
import { ErrorNote } from "../ui/parts";
import { SettingsItem } from "./settings-rows";

export function useProtectionLifecycleStatus(bridge?: ProtectionLifecycleBridge) {
  const [state, setState] = useState<ProtectionLifecycleState>();
  const [statusError, setStatusError] = useState<string | null>(null);
  const [revision, setRevision] = useState(0);

  useEffect(() => {
    setState(undefined);
    setStatusError(null);
    if (!bridge) return;
    let mounted = true;
    let observed = false;
    let unsubscribe: (() => void) | undefined;
    void bridge.subscribe((state) => {
      observed = true;
      if (mounted) {
        setState(state);
        setStatusError(null);
      }
    }).then((stop) => {
      if (!mounted) { stop(); return; }
      unsubscribe = stop;
      return bridge.status().then((state) => {
        if (mounted && !observed) setState(state);
      });
    }).catch((error: unknown) => {
      if (mounted && !observed) setStatusError(String(error));
    });
    return () => { mounted = false; unsubscribe?.(); };
  }, [bridge, revision]);

  const recheck = () => {
    setState(undefined);
    setStatusError(null);
    setRevision((current) => current + 1);
  };
  return { state, setState, statusError, recheck };
}

export function ProtectionLifecycle({ bridge }: { bridge: ProtectionLifecycleBridge }) {
  const { platform } = useApp();
  const { state, setState, statusError } = useProtectionLifecycleStatus(bridge);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  async function change(action: "pause" | "resume") {
    setBusy(true);
    setError(null);
    try {
      setState(await bridge.change(action));
    } catch (error) {
      setError(String(error));
    } finally {
      setBusy(false);
    }
  }

  if (state?.phase === "uninstalling") {
    return <SettingsItem title="Removal is incomplete" description="Finish removing Catalyst before changing protection." />;
  }
  const paused = state?.phase === "paused";
  const resuming = state?.phase === "resuming" || state?.phase === "recovery_required";
  const pausing = state?.phase === "pausing" || state?.phase === "preparing";
  const active = state?.phase === "active";
  const label = paused ? "Resume" : resuming ? "Try resuming again" : pausing ? "Try pausing again" : "Pause";
  const title = paused ? "Catalyst is paused" : "Pause Catalyst";
  const detail = paused
    ? "Your agents run without checks. Your settings, rules and history are kept."
    : "Pause checks so your agents run without them. Your settings, rules and history are kept.";

  return <SettingsItem title={title} description={detail} control={<>
      <Button variant="secondary" size="sm" disabled={busy || state?.busy || (!paused && !pausing && !resuming && !(active && state?.eligible))}
        onClick={() => void change(paused || resuming ? "resume" : "pause")}>
        {label}
      </Button>
      {pausing && <Button variant="secondary" size="sm" disabled={busy || state?.busy} onClick={() => void change("resume")}>Resume</Button>}
    </>}>
      <div className="mt-1 flex flex-col gap-1 text-xs text-muted-foreground empty:hidden">
        {state?.reason && !state.eligible && <p>{state.reason}</p>}
        {state?.pending_admin && !state.busy && <p>{platform.strings.proxyApproval}</p>}
        {state?.busy && <p role="status">{state.message}</p>}
        <ErrorNote message={error ?? statusError ?? (!state?.busy && state?.message ? state.message : null)} />
      </div>
    </SettingsItem>;
}

/** The banner every page shows while Catalyst is paused, with Resume. Nothing shows otherwise, and
 *  nothing on a page that shows its own paused callout (`hidden`: Overview). */
export function PausedBanner({ bridge, hidden = false }: { bridge?: ProtectionLifecycleBridge; hidden?: boolean }) {
  const { state, setState } = useProtectionLifecycleStatus(bridge);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  if (hidden || !bridge || state?.phase !== "paused") return null;
  const resume = async () => {
    setBusy(true);
    setError(null);
    try {
      setState(await bridge.change("resume"));
    } catch (error) {
      setError(String(error));
    } finally {
      setBusy(false);
    }
  };
  return <Callout tone="warn" label="Catalyst is paused" title="Catalyst is paused"
    action={<Button variant="primary" size="sm" disabled={busy || state.busy} onClick={() => void resume()}>Resume</Button>}>
    Agents aren’t being checked. Actions run without Catalyst until you resume.
    {error && <ErrorNote message={error} />}
  </Callout>;
}
