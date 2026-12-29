import { createContext, useContext, useEffect, useRef, useState, type ContextType, type ReactNode } from "react";
import { AlertDialog, AlertDialogAction, AlertDialogCancel, AlertDialogContent, AlertDialogDescription, AlertDialogFooter, AlertDialogHeader, AlertDialogTitle, AlertDialogTrigger } from "@/components/ui/alert-dialog";
import { Button } from "@/components/ui/button";
import type { ManagedEngineBridge, ManagedEngineStatus } from "../platform/types";
import { Callout } from "./callout";
import { SettingRow } from "./layout";
import { Card } from "./parts";

const updateLabel = "Update checks";
const ManagedEngineContext = createContext<{
  status: ManagedEngineStatus | null;
  busy: boolean;
  notice: boolean;
  dismiss: () => void;
  reconcile: (update: boolean, recover?: boolean) => void;
} | null>(null);

function canUpdate(status: ManagedEngineStatus) {
  return status.state === "available" || status.state === "recovery";
}

function hasComponentIssues(status: ManagedEngineStatus) {
  return status.components?.some(({ state }) => state !== "current") ?? false;
}

function isCurrent(status: ManagedEngineStatus) {
  return status.state === "current" && !hasComponentIssues(status);
}

const componentStateLabel = {
  stale: "Update needed",
  missing: "Missing",
  unverified: "Couldn’t check",
};

function ManagedComponentIssues({ status, className }: { status: ManagedEngineStatus; className?: string }) {
  const issues = status.components?.flatMap(({ name, state }) =>
    state === "current" ? [] : <li key={name}>{name} · {componentStateLabel[state]}</li>,
  );
  if (!issues?.length) return null;
  return (
    <ul aria-label="Catalyst parts that need attention" className={className}>
      {issues}
    </ul>
  );
}

export function ManagedEngine({ bridge, children }: { bridge: ManagedEngineBridge; children: ReactNode }) {
  const [status, setStatus] = useState<ManagedEngineStatus | null>(null);
  const [notice, setNotice] = useState(false);
  const [busy, setBusy] = useState(false);
  const running = useRef(false);
  useEffect(() => {
    let active = true;
    let finished = false;
    let unsubscribe: (() => void) | undefined;
    const show = (next: ManagedEngineStatus) => {
      setStatus(next);
      setNotice(next.state !== "updating" && (canUpdate(next) || hasComponentIssues(next)));
    };
    const connect = async () => {
      // Listen first, so an update that ends in between is not missed.
      unsubscribe = await bridge.subscribe?.((next) => {
        finished = true;
        if (active) show(next);
      });
      if (!active) {
        unsubscribe?.();
        return;
      }
      const current = await bridge.status();
      if (active && !finished) show(current);
    };
    void connect().catch((error: unknown) => {
      if (active && !finished) setStatus({ state: "blocked", message: String(error) });
    });
    return () => {
      active = false;
      unsubscribe?.();
    };
  }, [bridge]);

  async function reconcile(update: boolean, recover = false) {
    if (running.current) return;
    running.current = true;
    setBusy(true);
    setNotice(true);
    try {
      setStatus(recover ? await bridge.reconcile(false, true) : await bridge.reconcile(update));
    } catch (error: unknown) {
      setStatus((current) => ({ ...(current ?? { state: "blocked" }), message: String(error) }));
    } finally {
      running.current = false;
      setBusy(false);
    }
  }

  return (
    <ManagedEngineContext.Provider value={{ status, busy, notice, dismiss: () => setNotice(false), reconcile }}>
      {children}
    </ManagedEngineContext.Provider>
  );
}

function engineAction(engine: NonNullable<ContextType<typeof ManagedEngineContext>>, status: ManagedEngineStatus) {
  if (status.state === "recovery" && status.recovery_impact) {
    return (
      <AlertDialog>
        <AlertDialogTrigger asChild>
          <Button size="sm" disabled={engine.busy}>Repair checks</Button>
        </AlertDialogTrigger>
        <AlertDialogContent>
          <AlertDialogHeader>
            <AlertDialogTitle>Repair Catalyst?</AlertDialogTitle>
            <AlertDialogDescription>{status.recovery_impact}</AlertDialogDescription>
          </AlertDialogHeader>
          <AlertDialogFooter>
            <AlertDialogCancel>Cancel</AlertDialogCancel>
            <AlertDialogAction onClick={() => engine.reconcile(false, true)}>Continue to administrator approval</AlertDialogAction>
          </AlertDialogFooter>
        </AlertDialogContent>
      </AlertDialog>
    );
  }
  if (canUpdate(status)) {
    return <Button size="sm" disabled={engine.busy} onClick={() => engine.reconcile(true)}>{updateLabel}</Button>;
  }
  if (status.state === "blocked") {
    return <Button size="sm" variant="secondary" disabled={engine.busy} onClick={() => engine.reconcile(false)}>Check again</Button>;
  }
  return null;
}

export function ManagedEngineNotice() {
  const engine = useContext(ManagedEngineContext);
  const status = engine?.status;
  if (!engine || !status || !engine.notice || status.state === "unmanaged") return null;
  const current = isCurrent(status);
  const title = current ? "Catalyst is up to date"
    : status.state === "available" ? "Catalyst update available" : "Catalyst needs attention";
  const progress = canUpdate(status) ? "Waiting for administrator approval and checking Catalyst…" : "Checking Catalyst…";
  return (
    <Callout
      label="Catalyst update"
      tone={current ? "neutral" : "warn"}
      title={title}
      action={(
        <div className="flex shrink-0 items-center gap-2">
          <Button size="sm" variant="ghost" disabled={engine.busy} onClick={engine.dismiss}>
            {current ? "Dismiss" : "Later"}
          </Button>
          {engineAction(engine, status)}
        </div>
      )}
    >
      <div role="status" className="grid gap-1">
        <span>{engine.busy ? progress : status.message}</span>
        <ManagedComponentIssues status={status} />
      </div>
    </Callout>
  );
}

export function ManagedEngineCard() {
  const engine = useContext(ManagedEngineContext);
  const status = engine?.status;
  if (!engine || !status || status.state === "unmanaged") return null;
  if (status.state === "updating") {
    return (
      <Card title="Catalyst background service">
        <SettingRow title="Updating" description={status.message || undefined} />
      </Card>
    );
  }
  return (
    <Card title="Catalyst background service">
      <SettingRow
        title={isCurrent(status) ? "Up to date" : status.state === "available" ? "Update available" : "Needs attention"}
        description={status.message || undefined}
        control={engineAction(engine, status)}
      >
        <ManagedComponentIssues status={status} className="mt-1 list-disc pl-5 text-xs text-muted-foreground" />
      </SettingRow>
    </Card>
  );
}
