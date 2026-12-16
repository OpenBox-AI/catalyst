import { useEffect, useRef, useState } from "react";
import { STATUS_SUMMARY_ARGS, useApp, useCli } from "../app-context";
import { messageOf } from "../cli/bridge";
import { isStatus } from "../cli/types";
import { clearOnboardingProgress } from "../onboarding-progress";
import type { SetupState } from "../platform/types";
import { clearDesktopStorage, lastLaneFailure, rememberLaneFailure } from "../desktop-reset";
import { Callout } from "../ui/callout";
import { Button } from "../ui/controls";
import { Disclosure } from "../ui/disclosure";
import { Note, Page, SettingRow, Stack } from "../ui/layout";
import { Toolbar, Window } from "../ui/window";
import { AdminCard, Card, ConfirmDialog, ErrorNote, StepList, adminManualOf, adminPlanOf, adminPurposeOf, useAdminFlow, type AdminPurpose } from "../ui/parts";

type Phase = "idle" | "confirm" | "incomplete";

/** The administrator step an uninstall is still waiting for. */
interface PendingAdmin {
  plan: string;
  manual: string[];
  purpose: AdminPurpose;
}

/** Ordinary protection status may ingest or migrate data. A window reopened
 * during uninstall can diagnose its journal and last failed lane directly. */
export function UninstallDiagnostics({ onBack }: { onBack: () => void }) {
  const { platform } = useApp();
  const [journal, setJournal] = useState("");
  const [error, setError] = useState<string | null>(null);
  useEffect(() => {
    let live = true;
    void platform.setupStatus(true).then((state) => {
      if (!live) return;
      const settled = ["idle", "complete", "rolled_back"].includes(state.phase);
      setJournal(settled ? "No setup recovery is pending." : state.message);
      setError(settled ? null : state.error ?? null);
    }, (e: unknown) => { if (live) setError(messageOf(e)); });
    return () => { live = false; };
  }, [platform]);
  return <Window toolbar={<Toolbar title="Protection" subtitle="Uninstall diagnostics" page="protection" onBack={onBack} />}>
    <Page>
      <ErrorNote message={error ?? lastLaneFailure()} />
      <Note>{journal || (error ? "The setup journal could not be verified." : "Checking the setup journal…")}</Note>
      <Button variant="secondary" onClick={onBack}>Back to Uninstall</Button>
    </Page>
  </Window>;
}

interface UninstallProps {
  onOpenHealth?: () => void;
  onUninstalled: () => void;
}

export default function Uninstall(props: UninstallProps) {
  const { platform: { uninstall } } = useApp();
  if (uninstall.launch) return <ExternalUninstall launch={uninstall.launch} />;
  return <InAppUninstall {...props} clearDesktopState={uninstall.clearDesktopState} />;
}

/**
 * Purge OpenBox's state, run the administrator step when one is pending, then
 * resume the purge. The app keeps its stable CLI so onboarding can start again.
 */
function InAppUninstall({ onOpenHealth, onUninstalled, clearDesktopState }: UninstallProps & { clearDesktopState(): Promise<void> }) {
  const { platform, scan, uninstallPending, beginUninstall, resetSession } = useApp();
  const cli = useCli();
  const check = useCli();
  const [phase, setPhase] = useState<Phase>(uninstallPending ? "incomplete" : "idle");
  const [pending, setPending] = useState<PendingAdmin | null>(null);
  const [cleanupPending, setCleanupPending] = useState(false);
  const [cleanupBusy, setCleanupBusy] = useState(false);
  const [lastFailure, setLastFailure] = useState(() => uninstallPending ? lastLaneFailure() : null);
  const cleanupRunning = useRef(false);
  const [recovery, setRecovery] = useState<SetupState | null>(null);
  const [recoveryBusy, setRecoveryBusy] = useState(false);
  const [checkingJournal, setCheckingJournal] = useState(uninstallPending);
  const [journalError, setJournalError] = useState<string | null>(null);
  const [recoveryNotice, setRecoveryNotice] = useState<Pick<SetupState, "message" | "error"> | null>(null);
  const recoveryRunning = useRef(false);
  const mounted = useRef(true);

  async function inspectRecovery() {
    setCheckingJournal(true);
    setJournalError(null);
    try {
      const state = await platform.setupStatus(true);
      if (mounted.current) {
        setRecovery(["idle", "complete", "rolled_back"].includes(state.phase) ? null : state);
        if (state.phase === "rolled_back") setRecoveryNotice(state);
      }
    } catch (e) {
      if (mounted.current) setJournalError(`Could not check the setup journal. ${messageOf(e)}`);
    } finally {
      if (mounted.current) setCheckingJournal(false);
    }
  }
  useEffect(() => {
    mounted.current = true;
    // A previous confirmed uninstall can reopen here after the app closes.
    if (uninstallPending) void inspectRecovery();
    return () => { mounted.current = false; };
  }, []);

  async function recoverSetup() {
    if (recoveryRunning.current) return;
    recoveryRunning.current = true;
    setRecoveryBusy(true);
    setRecoveryNotice(null);
    try {
      const state = await platform.retrySetupRecovery();
      if (!mounted.current) return;
      if (["idle", "complete", "rolled_back"].includes(state.phase)) {
        setRecovery(null);
        if (state.phase === "rolled_back") setRecoveryNotice(state);
        cli.setError(null);
      } else setRecovery(state);
    } catch (e) {
      if (mounted.current) setRecovery({ phase: "recovery_required", message: `Setup recovery could not finish: ${messageOf(e)}` });
    } finally {
      recoveryRunning.current = false;
      if (mounted.current) setRecoveryBusy(false);
    }
  }
  // Closing the dialog leaves the uninstall unfinished, with a way back in.
  const admin = useAdminFlow(
    () => {
      setPending(null);
      void uninstall();
    },
    () => setPhase("incomplete"),
  );

  async function finish() {
    if (cleanupRunning.current) return;
    cleanupRunning.current = true;
    setCleanupBusy(true);
    try {
      const out = await check.run(STATUS_SUMMARY_ARGS);
      if (!out || out.kind !== "document" || !isStatus(out.body)) {
        if (out && out.kind !== "error") cli.setError("The CLI returned an incomplete cleanup status.");
        return setPhase("incomplete");
      }
      const status = out.body;
      const remaining = [
        ...(status.admin_pending ? ["administrator approval"] : []),
        ...status.tools.filter((tool) => tool.governed).map((tool) => `${tool.provider} protection`),
        ...status.lanes.map((lane) => `the ${lane.lane} lane`),
        ...(status.relay?.active !== false ? ["relay shutdown"] : []),
        ...(status.relay?.consent !== "not_asked" ? ["relay consent reset"] : []),
        ...(status.analytics?.consent !== "not_asked" ? ["analytics consent reset"] : []),
      ];
      if (remaining.length) {
        cli.setError(`Cleanup still needs to verify ${remaining.join(", ")}.`);
        return setPhase("incomplete");
      }
      setPending(null);
      setCleanupPending(true);
      cli.setError(null);
      try {
        await clearDesktopState();
        clearOnboardingProgress();
        scan.clear();
        clearDesktopStorage();
      } catch (e) {
        cli.setError(`Desktop cleanup could not finish: ${messageOf(e)}`);
        return setPhase("incomplete");
      }
      setCleanupPending(false);
      onUninstalled();
      resetSession();
    } finally {
      cleanupRunning.current = false;
      setCleanupBusy(false);
    }
  }

  async function uninstall() {
    setRecoveryNotice(null);
    try {
      beginUninstall();
    } catch (e) {
      cli.setError(`Uninstall could not start: ${messageOf(e)}`);
      return;
    }
    const out = await cli.run(["uninstall", "--purge-home"], { confirm: true });
    if (!out || out.kind !== "result" || !out.ok) {
      if (out?.kind === "error" && out.code === "lane_cleanup_failed") {
        rememberLaneFailure(out.message);
        setLastFailure(out.message);
      }
      setPhase("incomplete");
      await inspectRecovery();
      return;
    }
    rememberLaneFailure(null);
    setLastFailure(null);
    setRecovery(null);
    setPhase("idle");
    const plan = out.body.pending_admin === true ? adminPlanOf(out.events) : null;
    if (plan) {
      const next = { plan, manual: adminManualOf(out.events), purpose: adminPurposeOf(out.events) };
      setPending(next);
      admin.request(next.plan, next.manual, next.purpose);
    } else await finish();
  }

  return (
    <Stack>
      {phase === "incomplete" && (
        <Callout
          tone="warn"
          title="Uninstall isn't finished"
          action={
            checkingJournal || journalError ? (
              <Button variant="primary" size="sm" onClick={() => void inspectRecovery()} disabled={checkingJournal}>
                {checkingJournal ? "Checking Setup…" : "Check Again"}
              </Button>
            ) : recovery ? (
              <Button variant="primary" size="sm" onClick={() => void recoverSetup()} disabled={recoveryBusy || cli.busy || check.busy}>
                {recoveryBusy ? "Restoring Setup…" : "Retry Recovery"}
              </Button>
            ) : pending ? (
              <Button variant="primary" size="sm" onClick={() => admin.request(pending.plan, pending.manual, pending.purpose)} disabled={admin.busy}>
                Finish Uninstall
              </Button>
            ) : cleanupPending ? (
              <Button variant="primary" size="sm" onClick={() => void finish()} disabled={cleanupBusy || cli.busy || check.busy}>
                Finish Cleanup
              </Button>
            ) : (
              <>
                <Button variant="primary" size="sm" onClick={() => void uninstall()} disabled={cli.busy || check.busy}>Retry Uninstall</Button>
                {onOpenHealth && <Button variant="tertiary" size="sm" onClick={onOpenHealth}>Open Diagnostics</Button>}
              </>
            )
          }
        >
          {checkingJournal ? "Checking whether the previous setup needs recovery."
            : journalError ? "Check the setup journal before retrying uninstall."
            : recovery
            ? `${recovery.message || "Restore the interrupted setup first."} Then retry uninstall.`
            : pending
            ? `The system proxy setting and the OpenBox certificate are still on this ${platform.strings.device}, so the OpenBox command-line tool was kept.`
            : cleanupPending
              ? "OpenBox was removed, but its desktop history could not be cleared. Finish Cleanup before returning to onboarding."
            : "Cleanup has not been verified. Retry Uninstall to remove the remaining settings and history before starting setup."}
        </Callout>
      )}
      <Card label="Uninstall">
        <SettingRow
          className="items-center"
          title="Uninstall OpenBox"
          control={
            <Button variant="danger-secondary" size="sm" onClick={() => setPhase("confirm")} disabled={checkingJournal || !!journalError || !!recovery || recoveryBusy || cleanupBusy || cli.busy || check.busy || admin.busy}>
              Uninstall…
            </Button>
          }
        />
      </Card>
      {phase !== "confirm" && <StepList events={cli.events} />}
      {recoveryNotice?.message && <Note>{recoveryNotice.message}</Note>}
      {phase !== "confirm" && <ErrorNote message={journalError ?? recovery?.error ?? cli.error ?? check.error ?? recoveryNotice?.error ?? (!checkingJournal && !recovery ? lastFailure : null)} />}
      <AdminCard flow={admin} />
      {phase === "confirm" && (
        <ConfirmDialog
          title="Uninstall OpenBox?"
          icon="trash"
          destructive
          confirmLabel="Uninstall"
          busy={cli.busy || check.busy}
          onConfirm={() => void uninstall()}
          onCancel={() => setPhase("idle")}
        >
          <p>Protection turns off for every agent, and OpenBox&apos;s settings, history and credentials are removed from this {platform.strings.device}.</p>
          <Disclosure summary="Show Details">
            <ul className="list-disc pl-5 text-xs">
              {platform.strings.uninstallRemoves.map((s) => (
                <li key={s}>{s}</li>
              ))}
            </ul>
            <Note className="mt-2">{platform.strings.systemConfirm}</Note>
          </Disclosure>
          <StepList events={cli.events} />
          <ErrorNote message={cli.error} />
        </ConfirmDialog>
      )}
    </Stack>
  );
}

/** The native window owns confirmation, progress, retry and completion. */
function ExternalUninstall({ launch }: { launch(): Promise<void> }) {
  const { uninstallPending } = useApp();
  const opening = useRef(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  async function open() {
    if (opening.current) return;
    opening.current = true;
    setBusy(true);
    setError(null);
    try {
      await launch();
    } catch (e) {
      setError(messageOf(e));
    } finally {
      opening.current = false;
      setBusy(false);
    }
  }
  return <Card label="Uninstall">
    <SettingRow title="Uninstall OpenBox" control={
      <Button variant="danger-secondary" size="sm" disabled={busy} onClick={() => void open()}>
        {busy ? "Opening…" : uninstallPending || error ? "Retry Uninstall" : "Uninstall…"}
      </Button>
    } />
    <ErrorNote message={error} />
  </Card>;
}
