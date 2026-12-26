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
  invalid_backup: "Catalyst couldn’t unlock or verify this backup. Check the passphrase and make sure you selected a supported Catalyst backup.",
  protected_destination: "Choose a folder Catalyst doesn’t use itself, such as Documents.",
  busy: "Catalyst is busy. Wait a moment and try again.",
  protection_transition: "Finish pausing or resuming Catalyst, then try again.",
  pending_recovery: "Catalyst needs to finish recovering an interrupted restore. Choose Retry recovery.",
  preview_changed: "The backup preview expired or the destination changed. Choose the backup again and review the new preview.",
  transfer_failed: "Catalyst couldn’t complete the transfer. Try again.",
  governed_session: "Catalyst was opened by a coding agent, so it won’t change anything. Quit Catalyst and open it again yourself.",
  rules_loosening_unconfirmed: "The restore wasn’t confirmed, so nothing was changed. Choose Restore data to be asked again.",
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
    {(rules.added.length > 0 || rules.changed.length > 0) && <p data-slot="rules-probation">
      Restored Block rules go back into testing: Catalyst checks them but stops nothing until you activate them again on the Rules page.
    </p>}
    {rules.loosening && <Callout tone="warn">
      <p>Restoring removes or weakens rules that protect your work{rows.length > 0 && <>, including <span data-user-content="">{looseningNames(rules)}</span></>}. Nothing changes until you confirm. {systemConfirm}</p>
    </Callout>}
  </>;
}

/** What a restore replaces on a device that already holds OpenBox data: the backup's own contents. */
const REPLACED = ["Chat history, usage and costs", "Saved records", "Personal rules", "Settings you can move"];
/** What no backup carries: it stays with the machine it was made on (the backup ADR's allowlist). */
const excluded = (device: string) => ["Login credentials", `Security keys for this ${device}`, "Activity not yet sent", "Activity not yet stored when the backup was made", "Your agents’ own chat history and sign-ins"];

function PlainList({ label, items }: { label: string; items: string[] }) {
  return <div className="grid gap-1">
    <p>{label}</p>
    <ul aria-label={label} className="list-disc pl-5 text-muted-foreground">
      {items.map((item) => <li key={item}>{item}</li>)}
    </ul>
  </div>;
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
        setError("Catalyst couldn’t finish recovering. Close any open agent chats and try again.");
      } else {
        onRecovered(status);
      }
    } catch {
      setError("Recovery is unavailable while another Catalyst operation is in progress.");
    } finally {
      setBusy(false);
    }
  }
  return <>
    <Callout tone="warn" action={<Button size="sm" disabled={busy} onClick={() => void retry()}>{busy && <Spinner />}Retry recovery</Button>}>
      A restore was interrupted. Choose Retry recovery before doing anything else.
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
  const title = action === "export" ? "Export backup" : "Restore backup";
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
        : "Catalyst couldn’t complete the transfer. Try again.");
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
    void run(pausingNow ? "Pausing Catalyst…" : "Resuming Catalyst…", async () => {
      try {
        protection.setState(await lifecycle.change(action));
      } catch {
        setError(pausingNow ? "Catalyst couldn’t pause. Try again." : "Catalyst couldn’t resume. Try again.");
        protection.recheck();
      }
    });
  };
  const apply = () => {
    if (!canApply || !preview || (preview.populated && !acknowledged)) return;
    void run("Restoring Catalyst data…", async () => {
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
    ? state.message || pending || "Waiting for Catalyst…"
    : pending ?? (step === "review" && checkingProtection ? "Checking Catalyst protection…" : null);
  const protectionMessage = state?.message === "Pause Catalyst was cancelled." ? null : state?.message;
  let reviewAction;
  if (step === "review") {
    if (canApply) {
      reviewAction = <Button variant={preview?.populated || preview?.rules?.loosening ? "danger" : "primary"} disabled={!!pending || (preview?.populated && !acknowledged)} onClick={apply}>
        {paused ? "Replace data" : "Restore data"}
      </Button>;
    } else if (needsPause || pausing) {
      reviewAction = <Button variant="primary" disabled={!!pending || !!state?.busy} onClick={() => changeProtection("pause")}>
        {pausing ? "Retry pause" : "Pause Catalyst"}
      </Button>;
    } else if (resuming || state?.pending_admin) {
      reviewAction = <Button variant="primary" disabled={!!pending || !!state?.busy} onClick={() => changeProtection("resume")}>Retry resume</Button>;
    } else if (protection.statusError) {
      reviewAction = <Button variant="secondary" onClick={protection.recheck}>Check again</Button>;
    }
  }

  return <>
    <Button ref={trigger} variant="secondary" size={size} onClick={enter}>{title}</Button>
    {open && <Modal label={title} title={title} actions={<>
      <Button variant="secondary" onClick={close} disabled={!!pending}>{completed ? "Done" : "Cancel"}</Button>
      {step === "choose" && <Button variant="primary" disabled={!!pending} onClick={choose}>Choose backup…</Button>}
      {step === "unlock" && <Button variant="primary" disabled={!!pending} onClick={unlock}>{action === "export" ? "Save backup…" : "Review backup"}</Button>}
      {reviewAction}
      {step === "recovery" && <Button variant="primary" disabled={!!pending} onClick={() => void run("Recovering Catalyst data…", async () => {
        const status = await transfer.recover();
        if (status.recoveryRequired) throw "pending_recovery";
        setStep(action === "export" ? "unlock" : "choose");
      })}>Retry recovery</Button>}
    </>}>
      {step === "choose" && <p className="text-sm">Select an encrypted Catalyst backup. You’ll review its contents and what will change before restoring.</p>}
      {step === "unlock" && <>
        {action === "export" && <>
          <p className="text-sm">Save your chat history, costs, personal rules and settings in one encrypted file. You can keep working while it saves; the last few minutes may be missing.</p>
          <p className="text-sm">Keep this passphrase somewhere safe. You’ll need it to restore the backup.</p>
        </>}
        {fields(action === "export" ? "Recovery passphrase" : "Backup passphrase", action === "export")}
      </>}
      {step === "review" && preview && <div className="grid gap-3 text-sm">
        <p>{preview.sessions} sessions · {preview.entries} backup entries</p>
        <p>Created {new Date(preview.createdAt).toLocaleString()} · Catalyst {preview.sourceVersion}</p>
        {preview.repositories && preview.repositories.length > 0 && <div className="grid gap-1">
          <p>Original project folders</p>
          <ul className="max-h-28 overflow-auto text-muted-foreground">
            {preview.repositories.map((repository) => <li className="wrap-anywhere" key={repository} data-user-content="">{repository}</li>)}
          </ul>
        </div>}
        {preview.sourceMode && <p>{preview.sourceMode === "cloud" ? "Organization setup" : "Personal setup"}{preview.sourceOrganization && <span data-user-content=""> · {preview.sourceOrganization}</span>}</p>}
        {preview.populated && <PlainList label={`Replaced on this ${platform.strings.device}`} items={REPLACED} />}
        <PlainList label="Not in this backup" items={excluded(platform.strings.device)} />
        {preview.rules && <RuleChanges rules={preview.rules} systemConfirm={platform.strings.systemConfirm} />}
        {!!outsideRetention && <p>{outsideRetention} {outsideRetention === 1 ? "session falls" : "sessions fall"} outside the selected retention window and may expire after restore.</p>}
        <p>After restoring, set up your agents again in Protection. The backup doesn’t change your agents’ own settings. Catalyst lists them afterward so you can choose which to apply.</p>
        {(needsPause || pausing) && <Callout tone="warn">Pause Catalyst before replacing data. Your agents run without checks while it’s paused.</Callout>}
        {paused && <Callout>Catalyst is paused. Resume it in Settings when you’ve finished restoring.</Callout>}
        {resuming && <Callout tone="warn">Finish resuming Catalyst before continuing.</Callout>}
        {protection.statusError && <ErrorNote title="Couldn’t check protection" message="Check Catalyst protection again before restoring." />}
        {protectionMessage && !state?.busy && !pending && <ErrorNote title="Catalyst protection" message={protectionMessage} />}

        {preview.populated ? <>
          <Callout tone="warn">Restoring replaces this {platform.strings.device}’s current Catalyst history and settings.</Callout>
          <label className="grid gap-1">
            How long to keep history
            <PopUp label="How long to keep history" value={keepRetention ? "keep" : "adopt"} onChange={(value) => setKeepRetention(value === "keep")}
              disabled={!!pending} items={[
                { value: "keep", label: `Keep ${preview.destinationRetentionDays} days (current)` },
                { value: "adopt", label: `Use ${preview.retentionDays} days (from backup)` },
              ]} />
          </label>
          {canApply && <label className="flex items-start gap-2">
            <Checkbox checked={acknowledged} onCheckedChange={(checked) => setAcknowledged(checked === true)} disabled={!!pending} />
            I understand restoring replaces my current history and settings.
          </label>}
        </> : <p>History retention in the backup is {preview.retentionDays} days.</p>}
        <p className="text-muted-foreground">Cancel keeps this {platform.strings.device}’s current history and settings. Nothing changes until you restore.</p>
      </div>}
      {step === "saved" && <p className="text-sm">Backup saved. Keep it and its passphrase somewhere safe; you’ll need both to restore.</p>}
      {step === "restored" && <p className="text-sm">Your restored history is ready to browse.</p>}
      {progress && <p className="flex items-center gap-2 text-sm" role="status"><Spinner />{progress}</p>}
      <ErrorNote message={error} />
    </Modal>}
  </>;
}
