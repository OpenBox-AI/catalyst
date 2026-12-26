import { useId, useState } from "react";
import { Input } from "@/components/ui/input";
import { useApp, useDocument } from "../app-context";
import { finopsRequest } from "../cli/finops-client";
import { isFinops, type FinopsDoc } from "../cli/finops-types";
import type { ConfigValue } from "../cli/types";
import { Button, Field, PopUp } from "../ui/controls";
import { ConfirmDialog, ErrorNote, Modal, Spinner } from "../ui/parts";
import { SettingsBlock, SettingsItem, SettingsSection } from "./settings-rows";
import { Locked } from "./Locked";

const KEEP = "Keep detailed records for";
const RETENTION_CHOICES = [7, 30, 90, 365];
const NAMED: Record<number, string> = { 7: "1 week", 30: "1 month", 90: "3 months", 365: "1 year" };
const daysLabel = (days: number) => NAMED[days] ?? `${days} ${days === 1 ? "day" : "days"}`;

/** "seven days", "30 days": how long detailed records cover, in the History sentence. */
const spelled = (days: number) => (days === 7 ? "seven days" : days === 1 ? "one day" : `${days} days`);

const isFinopsStatus = (v: unknown): v is FinopsDoc<"status"> => isFinops(v) && v.kind === "status";

/**
 * Privacy → History: how long detailed records stay (`retention_days`, machine-wide) and clearing
 * every local Costs record. The record-keeping choice is held for Settings' save bar like any other
 * setting (`days` is what it shows, saved or not); a shorter time is confirmed when it is saved, with
 * ShortenRetention. Clear all… is an action and runs from its own dialog.
 */
export default function LocalData(props: { retention?: ConfigValue; days: number | null; /** The window the local store applies now, from `status`. */ effectiveDays?: number; disabled: boolean; onChange: (days: number) => void }) {
  const { retention, days, effectiveDays, disabled, onChange } = props;
  const { platform } = useApp();
  const locked = retention?.read_only === true;
  // A damaged retention file reads as the default; saving any value, even that default, rewrites it.
  const invalid = retention?.source === "invalid";
  const choices = days === null || RETENTION_CHOICES.includes(days) ? RETENTION_CHOICES : [...RETENTION_CHOICES, days].sort((a, b) => a - b);

  return (
    <SettingsSection title="History">
      <SettingsBlock>
        Detailed records cover {spelled(effectiveDays ?? days ?? 7)}. History on this {platform.strings.device} isn’t encrypted.
      </SettingsBlock>
      {days !== null && (
        <SettingsItem
          title={KEEP}
          description={`Detailed activity, findings and usage on this ${platform.strings.device}. Daily summaries are kept for up to 400 days.`}
          control={<PopUp label={KEEP} value={String(days)} disabled={disabled || locked} onChange={(v) => onChange(Number(v))} items={choices.map((d) => ({ value: String(d), label: daysLabel(d) }))} />}
        >
          <Locked value={retention} />
          {invalid && (
            <div className="mt-1 flex flex-wrap items-center gap-2">
              <p role="status" className="text-xs text-muted-foreground">
                Couldn’t read the saved setting{retention?.reason ? ` (${retention.reason})` : ""}, so the default is shown.
              </p>
              <Button variant="secondary" size="sm" disabled={disabled} onClick={() => onChange(days)}>
                Use default
              </Button>
            </div>
          )}
        </SettingsItem>
      )}
      <ClearFinops />
    </SettingsSection>
  );
}

/** Asked when a shorter record-keeping time is saved: names what is deleted at the next cleanup, and
 *  where a backup can be exported, that a backup keeps a copy. */
export function ShortenRetention({ days, backup = false, onConfirm, onCancel }: { days: number; backup?: boolean; onConfirm: () => void; onCancel: () => void }) {
  return (
    <ConfirmDialog title="Keep records for less time?" confirmLabel="Shorten" destructive onCancel={onCancel} onConfirm={onConfirm}>
      Records older than {daysLabel(days)} will be deleted at the next cleanup and can’t be recovered. Daily summaries, settings and rules are kept.
      {backup && " To keep a copy, export a backup in General first."}
    </ConfirmDialog>
  );
}

/** Costs data: every local measurement, label and receipt, cleared only once CLEAR is typed. */
function ClearFinops() {
  const { runCli, platform } = useApp();
  const confirmId = useId();
  const finops = useDocument(["finops", "status"], isFinopsStatus);
  const status = finops.doc?.data ?? null;
  const [open, setOpen] = useState(false);
  const [typed, setTyped] = useState("");
  const [busy, setBusy] = useState(false);
  const [cleared, setCleared] = useState(false);
  const [error, setError] = useState<string | null>(null);

  function close() {
    setOpen(false);
    setTyped("");
    setError(null);
  }

  async function clear() {
    if (!status) return;
    setBusy(true);
    setError(null);
    try {
      await finopsRequest(runCli, "settings", { operation_id: crypto.randomUUID(), epoch: status.epoch, expected_revision: status.revision, clear: true });
      close();
      setCleared(true);
      finops.reload();
    } catch (e) {
      setError(e instanceof Error ? e.message : "Usage and cost data could not be cleared.");
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <SettingsItem
        title="Usage and cost data"
        description={cleared ? "Cleared." : undefined}
        control={
          <Button variant="danger-secondary" size="sm" disabled={!status || busy} onClick={() => setOpen(true)}>
            Clear all…
          </Button>
        }
      >
        <ErrorNote message={open ? null : finops.error} />
        {status?.capacity_warning && (
          <p role="status" className="mt-0.5 text-xs text-muted-foreground">
            Your disk is nearly full. Catalyst may stop recording until there’s room.
          </p>
        )}
      </SettingsItem>
      {open && (
        <Modal
          label="Clear all usage and cost data?"
          title="Clear all usage and cost data?"
          icon="trash"
          tone="danger"
          actions={
            <>
              <Button variant="secondary" onClick={close} disabled={busy}>
                Cancel
              </Button>
              <Button variant="danger" disabled={busy || typed !== "CLEAR"} onClick={() => void clear()}>
                {busy && <Spinner />}
                Clear all
              </Button>
            </>
          }
        >
          <p className="text-sm text-secondary-foreground">Task names, costs and receipts are removed from this {platform.strings.device}. This can&apos;t be undone.</p>
          <Field label="Type CLEAR to confirm" htmlFor={confirmId}>
            <Input id={confirmId} value={typed} onChange={(e) => setTyped(e.target.value)} autoComplete="off" autoFocus />
          </Field>
          <ErrorNote message={error} />
        </Modal>
      )}
    </>
  );
}
