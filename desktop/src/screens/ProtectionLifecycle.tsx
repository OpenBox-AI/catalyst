import { useEffect, useState } from "react";
import { useApp } from "../app-context";
import type { ProtectionLifecycleBridge, ProtectionLifecycleState } from "../platform/types";
import { Button } from "../ui/controls";
import { Callout } from "../ui/callout";
import { ErrorNote, Spinner } from "../ui/parts";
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

/** A Resume that stopped part way, or a pause whose record needs recovery. */
const unfinished = (phase: string | undefined) => phase === "resuming" || phase === "recovery_required";

/** Whether the status document's phase is one the paused callout speaks for. */
export const pausedOrUnfinished = (phase: string | undefined) => phase === "paused" || unfinished(phase);

/**
 * Catalyst is paused, or a Resume didn't finish: what that means for the agents, why Resume stopped, and the
 * way back. The host answers a failed Resume with a normal status that carries a `message`, and keeps the
 * phase, so this stays until protection is back, also after the app restarts. `phase` is what the status
 * document says, for the moment before the host answers and for a build with no pause control: it can't
 * tell a Resume that stopped from one that is running. The host also answers `recovery_required` when it
 * could not read the state at all, so that is a failed Resume only after one was tried here.
 */
export function PausedCallout({ bridge, phase: known, onResumed, onOpenSettings }: {
  bridge?: ProtectionLifecycleBridge; phase?: string; onResumed?: () => void; onOpenSettings?: () => void;
}) {
  const { platform } = useApp();
  const { state, setState, statusError } = useProtectionLifecycleStatus(bridge);
  const [tried, setTried] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const phase = state && state.phase !== "checking" ? state.phase : known;
  if (!pausedOrUnfinished(phase)) return null;
  const running = busy || Boolean(state?.busy);
  const asking = Boolean(bridge) && !state && !statusError;
  const failed = unfinished(phase) && !running && !asking;
  const unknown = phase === "recovery_required" && !tried;
  const title = phase === "paused" ? "Catalyst is paused"
    : running ? "Resuming Catalyst…"
    : asking || !bridge || state?.pending_admin ? "Catalyst hasn’t resumed yet"
    : unknown ? "Catalyst needs your attention" : "Catalyst couldn’t resume";
  const reason = error ?? (running ? null : state?.message || (failed && state?.pending_admin ? platform.strings.proxyApproval : null));
  const resume = async () => {
    if (!bridge) { onOpenSettings?.(); return; }
    setBusy(true);
    setTried(true);
    setError(null);
    try {
      const next = await bridge.change("resume");
      setState(next);
      if (next.phase === "active") onResumed?.();
    } catch (error) {
      setError(String(error));
    } finally {
      setBusy(false);
    }
  };
  return <Callout tone="warn" label={title} title={title}
    action={<Button variant="primary" size="sm" disabled={running || (asking && unfinished(phase))} onClick={() => void resume()}>{running && <Spinner />}{failed ? "Try resuming again" : "Resume"}</Button>}>
    {unfinished(phase) ? (unknown && failed ? "Catalyst couldn’t confirm that your agents are being checked." : "Some agents may still run without checks.") : "Agents aren’t being checked. Actions run without Catalyst until you resume."}
    {reason && <ErrorNote message={reason} />}
  </Callout>;
}

/** The paused callout on every page. Nothing shows without a pause control, or on a page that shows its
 *  own (`hidden`: Overview). */
export function PausedBanner({ bridge, hidden = false }: { bridge?: ProtectionLifecycleBridge; hidden?: boolean }) {
  return hidden || !bridge ? null : <PausedCallout bridge={bridge} />;
}
