import { useId, useState } from "react";
import { Input } from "@/components/ui/input";
import { useApp, useDocument } from "../app-context";
import { finopsRequest } from "../cli/finops-client";
import { isFinops, type FinopsDoc } from "../cli/finops-types";
import type { ConfigValue } from "../cli/types";
import { Button, Field, PopUp } from "../ui/controls";
import { SettingRow } from "../ui/layout";
import { Card, ConfirmDialog, ErrorNote, Modal, Spinner } from "../ui/parts";

const KEEP = "Keep detailed records for";
const RETENTION_CHOICES = [7, 30, 90, 365];
const NAMED: Record<number, string> = { 7: "1 Week", 30: "1 Month", 90: "3 Months", 365: "1 Year" };
const daysLabel = (days: number) => NAMED[days] ?? `${days} ${days === 1 ? "Day" : "Days"}`;

const isFinopsStatus = (v: unknown): v is FinopsDoc<"status"> => isFinops(v) && v.kind === "status";

/**
 * Privacy → Records: how long detailed records stay (`retention_days`, machine-wide) and clearing
 * every local FinOps record. The record-keeping choice is held for Settings' save bar like any other
 * setting (`days` is what it shows, saved or not); a shorter time is confirmed when it is saved, with
 * ShortenRetention. Clear All… is an action and runs from its own dialog.
 */
export default function LocalData(props: { retention?: ConfigValue; days: number | null; disabled: boolean; onChange: (days: number) => void }) {
  const { retention, days, disabled, onChange } = props;
  const locked = retention?.read_only === true;
  // A damaged retention file reads as the default; saving any value, even that default, rewrites it.
  const invalid = retention?.source === "invalid";
  const choices = days === null || RETENTION_CHOICES.includes(days) ? RETENTION_CHOICES : [...RETENTION_CHOICES, days].sort((a, b) => a - b);

  return (
    <Card title="Records" label="Records">
      {days !== null && (
        <SettingRow
          className="items-center"
          title={KEEP}
          control={<PopUp label={KEEP} value={String(days)} disabled={disabled || locked} onChange={(v) => onChange(Number(v))} items={choices.map((d) => ({ value: String(d), label: daysLabel(d) }))} />}
        >
          {locked && (
            <p className="mt-0.5 text-xs text-muted-foreground">
              Set by <span data-user-content>{retention?.reason ?? retention?.source}</span>
            </p>
          )}
          {invalid && (
            <div className="mt-1 flex flex-wrap items-center gap-2">
              <p role="status" className="text-xs text-muted-foreground">
                Couldn&apos;t read the saved setting{retention?.reason ? ` (${retention.reason})` : ""}, so the default is shown.
              </p>
              <Button variant="secondary" size="sm" disabled={disabled} onClick={() => onChange(days)}>
                Use Default
              </Button>
            </div>
          )}
        </SettingRow>
      )}
      <ClearFinops />
    </Card>
  );
}

/** Asked when a shorter record-keeping time is saved: older detail is deleted at the next cleanup. */
export function ShortenRetention({ days, onConfirm, onCancel }: { days: number; onConfirm: () => void; onCancel: () => void }) {
  return (
    <ConfirmDialog title="Shorten Record Keeping?" confirmLabel="Shorten" destructive onCancel={onCancel} onConfirm={onConfirm}>
      Records older than {daysLabel(days)} are deleted at the next cleanup and can&apos;t be recovered. Daily totals and rule counts are kept.
    </ConfirmDialog>
  );
}

/** FinOps data: every local measurement, label and receipt, cleared only once CLEAR is typed. */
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
      setError(e instanceof Error ? e.message : "FinOps data could not be cleared.");
    } finally {
      setBusy(false);
    }
  }

  return (
    <>
      <SettingRow
        className="items-center"
        title="FinOps data"
        description={cleared ? "Cleared." : undefined}
        control={
          <Button variant="danger-secondary" size="sm" disabled={!status || busy} onClick={() => setOpen(true)}>
            Clear All…
          </Button>
        }
      >
        <ErrorNote message={open ? null : finops.error} />
        {status?.capacity_warning && (
          <p role="status" className="mt-0.5 text-xs text-muted-foreground">
            Local storage is nearly full. Some collection may pause until there is room.
          </p>
        )}
      </SettingRow>
      {open && (
        <Modal
          label="Clear all FinOps data?"
          title="Clear all FinOps data?"
          icon="trash"
          tone="danger"
          actions={
            <>
              <Button variant="secondary" onClick={close} disabled={busy}>
                Cancel
              </Button>
              <Button variant="danger" disabled={busy || typed !== "CLEAR"} onClick={() => void clear()}>
                {busy && <Spinner />}
                Clear All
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
