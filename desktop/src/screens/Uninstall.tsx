import { useEffect, useRef, useState } from "react";
import { STATUS_SUMMARY_ARGS, useApp, useCli, useDevice } from "../app-context";
import { messageOf } from "../cli/bridge";
import { isStatus, type EventLine } from "../cli/types";
import { clearOnboardingProgress } from "../onboarding-progress";
import type { SetupState } from "../platform/types";
import { clearDesktopStorage, lastLaneFailure, lastRemovalCounts, recordRemovalCounts, rememberLaneFailure, type RemovalCounts } from "../desktop-reset";
import { Callout } from "../ui/callout";
import { BackupButton } from "./BackupData";
import { Button } from "../ui/controls";
import { Explain } from "../ui/explain";
import { Note, Page, Stack } from "../ui/layout";
import { SettingsItem } from "./settings-rows";
import { Toolbar, Window } from "../ui/window";
import { AdminCard, Badge, ConfirmDialog, ErrorNote, StepList, toolName, adminManualOf, adminPlanOf, adminPurposeOf, useAdminFlow, type AdminPurpose, type Tone } from "../ui/parts";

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
  return <Window toolbar={<Toolbar title="Protection" subtitle="Removal details" page="protection" onBack={onBack} />}>
    <Page>
      <ErrorNote message={error ?? lastLaneFailure()} />
      <Note>{journal || (error ? "Catalyst couldn’t check its setup record." : "Checking setup…")}</Note>
      <Button variant="secondary" onClick={onBack}>Back to Remove Catalyst</Button>
    </Page>
  </Window>;
}

type Outcome = keyof RemovalCounts;

/** The CLI's row labels for what a run did; every other row is its inventory of what it meant to remove. */
const REMOVED = new Set(["removed", "deleted", "restored"]);
const RETAINED = new Set(["kept", "left alone"]);
const REPORTED: Outcome[] = ["removed", "retained", "failed"];
const RELAY_RESIDUE = "Relay";

/** What one untyped step says happened to its item, for a CLI that sends no typed outcomes. An inventory
 *  row, or a skipped step, is not an outcome, so it is unknown rather than taken as removed. */
function labelledOutcome(step: EventLine): Outcome {
  const name = String(step.name ?? "");
  const status = String(step.status ?? "");
  if (status === "failed" || status === "error" || name.startsWith("NOT ")) return "failed";
  if (REMOVED.has(name)) return "removed";
  if (RETAINED.has(name)) return "retained";
  return "unknown";
}

interface RemovalItem { outcome: Outcome; text: string }

/**
 * What happened to each item. The CLI plans every item with a typed outcome and reports it again by the
 * same `item`, so the two are one entry, and an item planned but never reported is unknown. Its other
 * plan rows (a file that was not there, a lane) are not receipt items. Administrator steps and leftover
 * relay trust are remaining work.
 */
export function removalItems(events: EventLine[]): RemovalItem[] {
  const steps = events.filter((e) => e.event === "step" && e.status !== "needs_admin" && e.name !== RELAY_RESIDUE);
  const typed = steps.some((e) => typeof e.outcome === "string");
  const items = new Map<string, RemovalItem>();
  steps.forEach((step, n) => {
    const text = (typeof step.detail === "string" && step.detail) || String(step.name ?? "");
    if (typed && typeof step.item === "string" && typeof step.outcome === "string") {
      const outcome = REPORTED.find((o) => o === step.outcome) ?? "unknown";
      const before = items.get(step.item);
      // One path can hold several things: a failure on any of them stays, and a plan row never undoes a report.
      if (before && (before.outcome === "failed" || outcome === "unknown")) return;
      items.set(step.item, { outcome, text });
      return;
    }
    const outcome = labelledOutcome(step);
    if (typed && outcome === "unknown") return;
    items.set(`step:${n}`, { outcome, text });
  });
  return [...items.values()];
}

export function removalCounts(events: EventLine[]): RemovalCounts {
  const counts: RemovalCounts = { removed: 0, retained: 0, failed: 0, unknown: 0 };
  for (const { outcome } of removalItems(events)) counts[outcome] += 1;
  return counts;
}

const OUTCOMES: { key: Outcome; label: string; tone: Tone }[] = [
  { key: "failed", label: "Failed", tone: "err" },
  { key: "unknown", label: "Unknown", tone: "warn" },
  { key: "retained", label: "Kept", tone: "gray" },
  { key: "removed", label: "Removed", tone: "ok" },
];

const countsText = (c: RemovalCounts) => OUTCOMES.map(({ key, label }) => `${c[key]} ${label.toLowerCase()}`).join(", ");

/**
 * What an unfinished uninstall changed, item by item: removed, retained, failed, or unknown when the CLI
 * listed an item but reported no outcome for it. After a restart only the counts survive, because the
 * items name paths and configuration.
 */
function RemovalReceipt({ events, saved, relayResidue }: { events: EventLine[]; saved: RemovalCounts | null; relayResidue: boolean }) {
  const device = useDevice();
  const items = removalItems(events);
  return <section aria-label="What was removed" data-slot="removal-receipt" className="flex flex-col gap-2 text-sm">
    {items.length > 0 ? <ul aria-label="Removal items" className="flex max-h-64 flex-col gap-1 overflow-y-auto">
      {OUTCOMES.flatMap(({ key, label, tone }) => items.filter((i) => i.outcome === key).map((item, n) =>
        <li key={`${key}:${n}`} data-outcome={key} className="flex min-w-0 items-start gap-2">
          <Badge tone={tone}>{label}</Badge>
          <span className="min-w-0 wrap-anywhere" data-user-content="">{item.text}</span>
        </li>))}
    </ul> : saved && <Note data-slot="removal-counts">The last removal attempt reported {countsText(saved)}. Each item is listed again when you resume removal.</Note>}
    {items.some((i) => i.outcome === "unknown") && <Note>Unknown items were listed for removal, but Catalyst did not report what happened to them.</Note>}
    {relayResidue && <Callout tone="warn" title="Old browser chats setup">
      Parts of the old browser chats setup are still on this {device}. Removing them needs your {device} password.
    </Callout>}
  </section>;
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
  const [savedCounts, setSavedCounts] = useState(() => uninstallPending ? lastRemovalCounts() : null);
  const [remaining, setRemaining] = useState<string[]>([]);
  const cleanupRunning = useRef(false);
  const [recovery, setRecovery] = useState<SetupState | null>(null);
  const [protectionPending, setProtectionPending] = useState(false);
  const [recoveryBusy, setRecoveryBusy] = useState(false);
  const [checkingJournal, setCheckingJournal] = useState(uninstallPending);
  const [journalError, setJournalError] = useState<string | null>(null);
  const [recoveryNotice, setRecoveryNotice] = useState<Pick<SetupState, "message" | "error"> | null>(null);
  const recoveryRunning = useRef(false);
  /** What the system said when a step failed, for Technical details under the plain message. */
  const [detail, setDetail] = useState<string | null>(null);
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
      if (mounted.current) {
        setJournalError("Couldn’t check setup. Try again, or open Diagnostics.");
        setDetail(messageOf(e));
      }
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
      if (mounted.current) {
        setRecovery({ phase: "recovery_required", message: "Couldn’t finish restoring setup." });
        setDetail(messageOf(e));
      }
    } finally {
      recoveryRunning.current = false;
      if (mounted.current) setRecoveryBusy(false);
    }
  }

  // Only the CLI's pre-removal refusal offers Resume. Once removal owns
  // the services, a stale paused status must never offer to restore them.
  async function resumeProtection() {
    if (recoveryRunning.current || !platform.protectionLifecycle) return;
    recoveryRunning.current = true;
    setRecoveryBusy(true);
    cli.setError(null);
    try {
      const state = await platform.protectionLifecycle.change("resume");
      if (!mounted.current) return;
      if (state.phase === "active" && !state.busy) setProtectionPending(false);
      else cli.setError(state.message || "The protection change is still unfinished. Try again.");
    } catch (e) {
      if (mounted.current) cli.setError(messageOf(e));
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
        if (out && out.kind !== "error") cli.setError("Catalyst couldn’t confirm everything was removed. Choose Resume removal.");
        return setPhase("incomplete");
      }
      const status = out.body;
      const left = [
        ...(status.admin_pending ? ["Administrator approval"] : []),
        ...(status.protection_lifecycle ? ["Protection change"] : []),
        ...status.tools.filter((tool) => tool.governed).map((tool) => `Catalyst checks for ${toolName(tool.provider)}`),
        ...status.lanes.map((lane) => `Catalyst’s ${lane.lane} service`),
        ...(status.relay?.active !== false ? ["Old browser chats setup"] : []),
        ...(status.relay?.consent !== "not_asked" ? ["Browser chats choice cleared"] : []),
        ...(status.analytics?.consent !== "not_asked" ? ["Analytics choice cleared"] : []),
      ];
      setRemaining(left);
      if (left.length) {
        cli.setError("Cleanup could not verify every item. Resume removal to finish what is left.");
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
        cli.setError("Couldn’t finish clearing Catalyst’s history. Try again, or open Diagnostics.");
        setDetail(messageOf(e));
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
    setDetail(null);
    try {
      beginUninstall();
    } catch (e) {
      cli.setError("Couldn’t start removing Catalyst. Try again, or open Diagnostics.");
      setDetail(messageOf(e));
      return;
    }
    setRemaining([]);
    setProtectionPending(false);
    const out = await cli.run(["uninstall", "--purge-home"], { confirm: true });
    // Recorded before anything else, so what this attempt changed survives the window closing.
    if (out && out.events.some((e) => e.event === "step")) {
      recordRemovalCounts(removalCounts(out.events));
      setSavedCounts(lastRemovalCounts());
    }
    if (!out || out.kind !== "result" || !out.ok) {
      if (out?.kind === "error" && out.code === "uninstall_protection_pending" && platform.protectionLifecycle) {
        setProtectionPending(true);
        cli.setError(null);
      }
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
          title="Removal is incomplete."
          action={
            checkingJournal || journalError ? (
              <Button variant="primary" size="sm" onClick={() => void inspectRecovery()} disabled={checkingJournal}>
                {checkingJournal ? "Checking setup…" : "Check again"}
              </Button>
            ) : recovery ? (
              <Button variant="primary" size="sm" onClick={() => void recoverSetup()} disabled={recoveryBusy || cli.busy || check.busy}>
                {recoveryBusy ? "Restoring setup…" : "Recover setup"}
              </Button>
            ) : protectionPending ? (
              <Button variant="primary" size="sm" onClick={() => void resumeProtection()} disabled={recoveryBusy || cli.busy || check.busy}>
                {recoveryBusy ? "Resuming protection…" : "Resume protection"}
              </Button>
            ) : pending ? (
              <Button variant="primary" size="sm" onClick={() => admin.request(pending.plan, pending.manual, pending.purpose)} disabled={admin.busy}>
                Finish removal
              </Button>
            ) : cleanupPending ? (
              <Button variant="primary" size="sm" onClick={() => void finish()} disabled={cleanupBusy || cli.busy || check.busy}>
                Finish cleanup
              </Button>
            ) : (
              <>
                <Button variant="primary" size="sm" onClick={() => void uninstall()} disabled={cli.busy || check.busy}>Resume removal</Button>
                {onOpenHealth && <Button variant="tertiary" size="sm" onClick={onOpenHealth}>Open diagnostics</Button>}
              </>
            )
          }
        >
          {checkingJournal ? "Checking whether the previous setup needs recovery."
            : journalError ? "Check setup again before retrying uninstall."
            : recovery
            ? `${recovery.message || "Restore the interrupted setup first."} Then retry uninstall.`
            : protectionPending
            ? "A protection change is unfinished. Resume protection to finish that change, then choose Resume removal."
            : pending?.purpose === "hooks"
            ? "Catalyst still needs administrator approval to finish removing the checks for your agents."
            : pending
            ? `Some of Catalyst’s network settings are still on this ${platform.strings.device}, so part of Catalyst was kept to remove them later. Choose Finish removal.`
            : cleanupPending
              ? "Catalyst was removed, but its history couldn’t be cleared. Choose Finish cleanup before setting up again."
            : "Cleanup has not been verified. Resume removal to remove the remaining settings and history before starting setup."}
          {remaining.length > 0 && <ul aria-label="Still to remove" className="mt-2 list-disc pl-5">
            {remaining.map((item) => <li key={item}>{item}</li>)}
          </ul>}
        </Callout>
      )}
      <SettingsItem
        data-slot="uninstall-row"
        title="Uninstall Catalyst"
        description="Remove the app, its checks and local history."
        control={
          <Button variant="secondary" size="sm" onClick={() => setPhase("confirm")} disabled={checkingJournal || !!journalError || !!recovery || recoveryBusy || cleanupBusy || cli.busy || check.busy || admin.busy}>
            Uninstall
          </Button>
        }
      />
      {phase === "incomplete"
        ? <RemovalReceipt events={cli.events} saved={savedCounts} relayResidue={cli.events.some((e) => e.event === "step" && e.name === RELAY_RESIDUE)} />
        : phase !== "confirm" && <StepList events={cli.events} />}
      {recoveryNotice?.message && <Note>{recoveryNotice.message}</Note>}
      {phase !== "confirm" && <ErrorNote message={journalError ?? recovery?.error ?? cli.error ?? check.error ?? recoveryNotice?.error ?? (!checkingJournal && !recovery ? lastFailure : null)} details={detail} />}
      <AdminCard flow={admin} uninstall />
      {phase === "confirm" && (
        <ConfirmDialog
          title="Uninstall Catalyst?"
          destructive
          cancelLabel="Cancel"
          confirmLabel="Continue"
          busy={cli.busy || check.busy}
          onConfirm={() => void uninstall()}
          onCancel={() => setPhase(uninstallPending ? "incomplete" : "idle")}
        >
          <p>Catalyst checks everything is gone before saying it’s done.</p>
          {platform.strings.device === "Mac" && <p className="text-sm text-muted-foreground">Your {platform.strings.device} will ask for your password.</p>}
          {platform.backupTransfer && (
            <div className="flex flex-wrap items-center gap-2">
              <span className="text-sm">Keep a copy first?</span>
              <BackupButton size="sm" action="export" />
            </div>
          )}
          <p className="text-sm"><Explain question="What else is removed?">
            <p>Catalyst’s links to your agents, your rules, and Catalyst’s files on this {platform.strings.device}. Copies you exported separately stay where you saved them.</p>
            <ul className="list-disc pl-5">
              {platform.strings.uninstallRemoves.map((s) => (
                <li key={s}>{s}</li>
              ))}
            </ul>
            <Note>{platform.strings.systemConfirm}</Note>
          </Explain></p>
          <StepList events={cli.events} />
          <ErrorNote message={cli.error} details={detail} />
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
  return <>
    <SettingsItem data-slot="uninstall-row" title="Uninstall Catalyst" description="Remove the app, its checks and local history." control={
      <Button variant="secondary" size="sm" disabled={busy} onClick={() => void open()}>
        {busy ? "Opening…" : uninstallPending || error ? "Resume removal" : "Uninstall"}
      </Button>
    } />
    <ErrorNote message={error} />
  </>;
}
