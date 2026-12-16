import { useEffect, useRef, useState } from "react";
import { Checkbox } from "@/components/ui/checkbox";
import { Input } from "@/components/ui/input";
import { useApp } from "../app-context";
import type { BackupPreview, BackupRuleChange, BackupRuleChanges, BackupStatus } from "../platform/types";
import { setAppearance, useAppearance } from "../theme";
import { Callout } from "../ui/callout";
import { Button, PopUp } from "../ui/controls";
import { Badge, ErrorNote, Modal, Spinner, type Tone } from "../ui/parts";
import { useProtectionLifecycleStatus } from "./ProtectionLifecycle";

type Action = "export" | "import";

const errors: Record<string, string> = {
  invalid_request: "Check the passphrase and try again.",
  invalid_backup: "OpenBox couldn’t unlock or verify this backup. Check the passphrase and make sure you selected a supported OpenBox backup.",
  protected_destination: "Choose a location outside OpenBox’s managed data folders.",
  busy: "Wait for the current OpenBox operation to finish and try again.",
  protection_transition: "Finish pausing or resuming OpenBox, then try again.",
  pending_recovery: "OpenBox needs to finish recovering an interrupted restore. Choose Retry Recovery.",
  preview_changed: "The backup preview expired or the destination changed. Choose the backup again and review the new preview.",
  transfer_failed: "OpenBox couldn’t complete the transfer. Try again.",
  governed_session: "OpenBox was opened from a coding agent’s session, so it won’t change anything. Quit OpenBox and open it again yourself.",
  rules_loosening_unconfirmed: "The restore wasn’t confirmed, so nothing was changed. Choose Restore Data to be asked again.",
};

const RULE_CHANGE: { key: "removed" | "changed" | "added"; label: string; tone: Tone }[] = [
  { key: "removed", label: "Removed", tone: "err" },
  { key: "changed", label: "Changed", tone: "warn" },
  { key: "added", label: "Added", tone: "gray" },
];

/** The rules a loosening restore names in its warning: the removed and changed ones, at most three. */
function looseningNames(rules: BackupRuleChanges) {
  const named = [...rules.removed, ...rules.changed].map((rule: BackupRuleChange) => `“${rule.title || rule.id}”`);
  const shown = named.slice(0, 3);
  const more = named.length - shown.length;
  if (more > 0) return `${shown.join(", ")} and ${more} more`;
  return shown.length > 1 ? `${shown.slice(0, -1).join(", ")} and ${shown.at(-1)}` : shown[0] ?? "";
}

/** The restore review's personal rules: what it adds, removes or changes, and, when it removes or
 *  weakens one, that the system will ask to confirm before anything changes. */
function RuleChanges({ rules, systemConfirm }: { rules: BackupRuleChanges; systemConfirm: string }) {
  const rows = RULE_CHANGE.flatMap(({ key, label, tone }) => rules[key].map((rule) => ({ key, label, tone, rule })));
  return <>
    {rows.length > 0 && <div className="grid gap-1">
      <p>Personal rules</p>
      <ul aria-label="Personal rule changes" className="grid max-h-36 gap-1 overflow-auto">
        {rows.map(({ key, label, tone, rule }) => <li className="flex min-w-0 items-center gap-2" key={`${key}:${rule.id}`}>
          <Badge tone={tone}>{label}</Badge>
          <span className="min-w-0 truncate" title={rule.title || rule.id} data-user-content="">{rule.title || rule.id}</span>
        </li>)}
      </ul>
    </div>}
    {rules.loosening && <Callout tone="warn">
      <p>Restoring removes or weakens rules that protect your work{rows.length > 0 && <>, including <span data-user-content="">{looseningNames(rules)}</span></>}. Nothing changes until you confirm. {systemConfirm}</p>
    </Callout>}
  </>;
}

export function useBackupStatus(enabled: boolean) {
  const { platform } = useApp();
  const [status, setStatus] = useState<BackupStatus | null>(null);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    let live = true;
    if (enabled) void platform.backupTransfer?.status().then((next) => {
      if (live) setStatus(next);
    }).catch(() => { if (live) setFailed(true); });
    return () => { live = false; };
  }, [enabled, platform]);
  return { status, failed };
}

export function BackupRecovery({ onRecovered }: { onRecovered: (status: BackupStatus) => void }) {
  const transfer = useApp().platform.backupTransfer;
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  async function retry() {
    if (!transfer || busy) return;
    setBusy(true);
    setError(null);
    try {
      const status = await transfer.recover();
      if (status.recoveryRequired) {
        setError("OpenBox couldn’t finish recovery. Close any active coding sessions and try again.");
      } else {
        onRecovered(status);
      }
    } catch {
      setError("Recovery is unavailable while another OpenBox operation is in progress.");
    } finally {
      setBusy(false);
    }
  }
  return <>
    <Callout tone="warn" action={<Button size="sm" disabled={busy} onClick={() => void retry()}>{busy && <Spinner />}Retry Recovery</Button>}>
      OpenBox couldn’t verify backup recovery. Finish recovery before exporting, restoring or changing setup.
    </Callout>
    <ErrorNote message={error} />
  </>;
}

export function BackupButton({ action, onRestored, size, canPauseProtection }: {
  action: Action;
  onRestored?: () => void;
  size?: "sm";
  canPauseProtection?: boolean;
}) {
  const { platform, storage } = useApp();
  const appearance = useAppearance(storage);
  const transfer = platform.backupTransfer;
  const [open, setOpen] = useState(false);
  const [step, setStep] = useState<"choose" | "unlock" | "review" | "saved" | "restored" | "recovery">("choose");
  const [preview, setPreview] = useState<BackupPreview | null>(null);
  const [acknowledged, setAcknowledged] = useState(false);
  const [keepRetention, setKeepRetention] = useState(true);
  const [pending, setPending] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const running = useRef(false);
  const trigger = useRef<HTMLButtonElement>(null);
  const passphrase = useRef<HTMLInputElement>(null);
  const confirm = useRef<HTMLInputElement>(null);

  const lifecycle = canPauseProtection && action === "import" && open ? platform.protectionLifecycle : undefined;
  const protection = useProtectionLifecycleStatus(lifecycle);
  const state = protection.state;
  const checkingProtection = !!lifecycle && !protection.statusError && (!state || state.phase === "checking");
  const pausing = state?.phase === "preparing" || state?.phase === "pausing";
  const resuming = state?.phase === "resuming" || state?.phase === "recovery_required";
  const paused = state?.phase === "paused" && !state.busy && !state.pending_admin;
  const needsPause = state?.phase === "active" && state.eligible;
  const canApply = !lifecycle || paused || (state?.phase === "active" && !state.eligible && !state.busy && !state.pending_admin);

  if (!transfer) return null;
  const title = action === "export" ? "Export Backup" : "Restore Backup";
  const clear = () => {
    if (passphrase.current) passphrase.current.value = "";
    if (confirm.current) confirm.current.value = "";
  };
  const close = () => {
    clear();
    if (step !== "restored" && step !== "saved") void transfer.cancel().catch(() => undefined);
    setOpen(false);
    requestAnimationFrame(() => trigger.current?.focus());
  };
  const run = async (message: string, job: () => Promise<void>, applying = false) => {
    if (running.current) return;
    running.current = true;
    setPending(message);
    setError(null);
    try {
      await job();
    } catch (problem) {
      if (problem === "pending_recovery") {
        setStep("recovery");
      } else if (problem === "protection_transition") {
        if (lifecycle) protection.recheck();
      } else if (problem === "rules_loosening_unconfirmed") {
        // The reviewed backup is kept, so the developer can be asked again.
      } else if (problem === "preview_changed" || (applying && problem !== "busy")) {
        setStep("choose");
      }
      setError(typeof problem === "string" && Object.hasOwn(errors, problem)
        ? errors[problem]!
        : "OpenBox couldn’t complete the transfer. Try again.");
    } finally {
      setPending(null);
      running.current = false;
    }
  };
  const enter = () => {
    setError(null);
    setPreview(null);
    setAcknowledged(false);
    setKeepRetention(true);
    setStep(action === "export" ? "unlock" : "choose");
    setOpen(true);
  };
  const choose = () => void run("Opening the file panel…", async () => {
    if (await transfer.choose() === "selected") setStep("unlock");
  });
  const readPassphrase = (requireConfirmation: boolean) => {
    const secret = passphrase.current?.value ?? "";
    const repeated = confirm.current?.value ?? "";
    clear();
    if (!secret || (requireConfirmation && secret !== repeated)) {
      setError(requireConfirmation ? "Enter the same recovery passphrase in both fields." : "Enter the backup passphrase.");
      passphrase.current?.focus();
      return null;
    }
    return secret;
  };
  const unlock = () => {
    const secret = readPassphrase(action === "export");
    if (secret === null) return;
    if (action === "export") {
      void run("Saving the encrypted backup…", async () => {
        if (await transfer.export(secret, appearance) === "saved") setStep("saved");
      });
    } else {
      void run("Verifying the backup…", async () => {
        const details = await transfer.preview(secret);
        setPreview(details);
        setAcknowledged(false);
        setKeepRetention(true);
        setStep("review");
      });
    }
  };
  const changeProtection = (action: "pause" | "resume") => {
    if (!lifecycle || state?.busy) return;
    const pausingNow = action === "pause";
    void run(pausingNow ? "Pausing OpenBox…" : "Resuming OpenBox…", async () => {
      try {
        protection.setState(await lifecycle.change(action));
      } catch {
        setError(pausingNow ? "OpenBox couldn’t pause. Try again." : "OpenBox couldn’t resume. Try again.");
        protection.recheck();
      }
    });
  };
  const apply = () => {
    if (!canApply || !preview || (preview.populated && !acknowledged)) return;
    void run("Restoring OpenBox data…", async () => {
      const outcome = await transfer.apply({
        handle: preview.handle,
        keepRetention: preview.populated && keepRetention,
      });
      if (outcome.appearance) setAppearance(outcome.appearance, storage);
      if (onRestored) {
        setOpen(false);
        onRestored();
      } else setStep("restored");
    }, true);
  };

  const fields = (label: string, confirmation: boolean) => (
    <div className="grid gap-3">
      <label className="grid gap-1 text-sm">
        {label}
        <Input ref={passphrase} type="password" autoComplete={confirmation ? "new-password" : "off"} maxLength={1024} disabled={!!pending} />
      </label>
      {confirmation && <label className="grid gap-1 text-sm">
        Confirm passphrase
        <Input ref={confirm} type="password" autoComplete="new-password" maxLength={1024} disabled={!!pending} />
      </label>}
    </div>
  );
  const outsideRetention = preview && (preview.populated && keepRetention ? preview.sessionsOutsideDestinationRetention : preview.sessionsOutsideSourceRetention);
  const completed = step === "saved" || step === "restored";
  const progress = step === "review" && state?.busy
    ? state.message || pending || "Waiting for OpenBox…"
    : pending ?? (step === "review" && checkingProtection ? "Checking OpenBox protection…" : null);
  const protectionMessage = state?.message === "Pause OpenBox was cancelled." ? null : state?.message;
  let reviewAction;
  if (step === "review") {
    if (canApply) {
      reviewAction = <Button variant={preview?.populated || preview?.rules?.loosening ? "danger" : "primary"} disabled={!!pending || (preview?.populated && !acknowledged)} onClick={apply}>
        {paused ? "Replace Data" : "Restore Data"}
      </Button>;
    } else if (needsPause || pausing) {
      reviewAction = <Button variant="primary" disabled={!!pending || !!state?.busy} onClick={() => changeProtection("pause")}>
        {pausing ? "Retry Pause" : "Pause OpenBox"}
      </Button>;
    } else if (resuming || state?.pending_admin) {
      reviewAction = <Button variant="primary" disabled={!!pending || !!state?.busy} onClick={() => changeProtection("resume")}>Retry Resume</Button>;
    } else if (protection.statusError) {
      reviewAction = <Button variant="secondary" onClick={protection.recheck}>Check Again</Button>;
    }
  }

  return <>
    <Button ref={trigger} variant="secondary" size={size} onClick={enter}>{title}</Button>
    {open && <Modal label={title} title={title} actions={<>
      <Button variant="secondary" onClick={close} disabled={!!pending}>{completed ? "Done" : "Cancel"}</Button>
      {step === "choose" && <Button variant="primary" disabled={!!pending} onClick={choose}>Choose Backup…</Button>}
      {step === "unlock" && <Button variant="primary" disabled={!!pending} onClick={unlock}>{action === "export" ? "Save Backup…" : "Review Backup"}</Button>}
      {reviewAction}
      {step === "recovery" && <Button variant="primary" disabled={!!pending} onClick={() => void run("Recovering OpenBox data…", async () => {
        const status = await transfer.recover();
        if (status.recoveryRequired) throw "pending_recovery";
        setStep(action === "export" ? "unlock" : "choose");
      })}>Retry Recovery</Button>}
    </>}>
      {step === "choose" && <p className="text-sm">Select an encrypted OpenBox backup. You’ll review its contents and what will change before restoring.</p>}
      {step === "unlock" && <>
        {action === "export" && <>
          <p className="text-sm">Save committed session history and FinOps data, personal rules, portable settings and retained evidence in one encrypted backup. You can keep coding. Recent activity still waiting to be stored may be missing.</p>
          <p className="text-sm">Keep this passphrase somewhere safe. You’ll need it to restore the backup.</p>
        </>}
        {fields(action === "export" ? "Recovery passphrase" : "Backup passphrase", action === "export")}
      </>}
      {step === "review" && preview && <div className="grid gap-3 text-sm">
        <p>{preview.sessions} sessions · {preview.entries} backup entries</p>
        <p>Created {new Date(preview.createdAt).toLocaleString()} · OpenBox {preview.sourceVersion}</p>
        {preview.repositories && preview.repositories.length > 0 && <div className="grid gap-1">
          <p>Original repository locations</p>
          <ul className="max-h-28 overflow-auto text-muted-foreground">
            {preview.repositories.map((repository) => <li className="wrap-anywhere" key={repository} data-user-content="">{repository}</li>)}
          </ul>
        </div>}
        {preview.sourceMode && <p>{preview.sourceMode === "cloud" ? "Organization setup" : "Personal setup"}{preview.sourceOrganization && <span data-user-content=""> · {preview.sourceOrganization}</span>}</p>}
        {preview.rules && <RuleChanges rules={preview.rules} systemConfirm={platform.strings.systemConfirm} />}
        {!!outsideRetention && <p>{outsideRetention} {outsideRetention === 1 ? "session falls" : "sessions fall"} outside the selected retention window and may expire after restore.</p>}
        <p>After restoring, you can reconnect coding tools and review permissions for this device in Protection.</p>
        {(needsPause || pausing) && <Callout tone="warn">Pause OpenBox before replacing data. Coding agents run directly while protection is paused.</Callout>}
        {paused && <Callout>OpenBox is paused. Resume protection in Settings after you finish restoring.</Callout>}
        {resuming && <Callout tone="warn">Finish resuming OpenBox before continuing.</Callout>}
        {protection.statusError && <ErrorNote title="Couldn’t check protection" message="Check OpenBox protection again before restoring." />}
        {protectionMessage && !state?.busy && !pending && <ErrorNote title="OpenBox protection" message={protectionMessage} />}

        {preview.populated ? <>
          <Callout tone="warn">Restoring replaces this device’s current OpenBox history and portable setup.</Callout>
          <label className="grid gap-1">
            History retention
            <PopUp label="History retention" value={keepRetention ? "keep" : "adopt"} onChange={(value) => setKeepRetention(value === "keep")}
              disabled={!!pending} items={[
                { value: "keep", label: `Keep current preference · ${preview.destinationRetentionDays} days` },
                { value: "adopt", label: `Use backup preference · ${preview.retentionDays} days` },
              ]} />
          </label>
          {canApply && <label className="flex items-start gap-2">
            <Checkbox checked={acknowledged} onCheckedChange={(checked) => setAcknowledged(checked === true)} disabled={!!pending} />
            I understand that restoring replaces the current history and portable setup.
          </label>}
        </> : <p>History retention in the backup is {preview.retentionDays} days.</p>}
      </div>}
      {step === "saved" && <p className="text-sm">Your encrypted backup was saved. Keep it and its recovery passphrase available for reinstall or transfer.</p>}
      {step === "restored" && <p className="text-sm">Your restored history is ready to browse.</p>}
      {progress && <p className="flex items-center gap-2 text-sm" role="status"><Spinner />{progress}</p>}
      <ErrorNote message={error} />
    </Modal>}
  </>;
}
