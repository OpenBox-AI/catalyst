import { bytesLabel, type StorageAction, type StoragePreview, type StorageStatusDoc } from "../cli/storage-types";
import { Callout } from "../ui/callout";
import { Button, PopUp } from "../ui/controls";
import { SettingRow } from "../ui/layout";
import { ConfirmDialog } from "../ui/parts";

export const labels: Record<StorageAction, string> = {
  keep: "Keep files", release: "Move temporary files to trash", finish: "Mark chat finished",
  retry: "Retry", restore: "Restore", empty: "Delete permanently",
};

const effects: Record<StorageAction, string> = {
  keep: "Leave this session’s files in place.",
  finish: "Mark this chat as finished. Your agent keeps running.",
  release: "Move verified temporary files to the trash. They still use disk space until removed.",
  retry: "Try moving these files to the trash again. They still use disk space until removed.",
  restore: "Put this item back at its original location. Existing files stay in place.",
  empty: "This item will be deleted permanently. You can’t restore it afterward.",
};

export function ReviewDialog({ preview, busy, cancel, apply }: {
  preview: StoragePreview; busy: boolean; cancel: () => void; apply: () => void;
}) {
  const label = labels[preview.action];
  return (
    <ConfirmDialog title={label + "?"} confirmLabel={label} destructive={preview.action === "empty"} busy={busy} onCancel={cancel} onConfirm={apply}>
      <p>{effects[preview.action]}</p>
      <div className="wrap-anywhere" data-user-content>
        <strong>{preview.key} · {bytesLabel(preview.bytes)} estimated ({preview.bytes.toLocaleString()} bytes)</strong>
        {preview.paths.map((path, i) => <p key={i}>{path}</p>)}
      </div>
      <div className="wrap-anywhere" data-user-content>
        <strong>Excluded</strong>
        {preview.excluded.length ? preview.excluded.map((path, i) => <p key={i}>{path}</p>) : <p>None within this selection.</p>}
      </div>
    </ConfirmDialog>
  );
}

const budgets = [
  ["session_gib", "Per chat", [1, 2, 5, 10, 25]],
  ["total_gib", "Total usage", [5, 10, 15, 25, 50]],
  ["critical_gib", "Critical usage", [10, 25, 50, 100]],
  ["free_percent", "Disk space below", [5, 10, 15, 20]],
] as const;

export function Budgets({ doc, disabled, save }: { doc: StorageStatusDoc; disabled: boolean; save: (flag: string, value: string) => void }) {
  return budgets.map(([field, label, options]) => {
    const value = doc.config[field];
    if (value === undefined) return null;
    const unit = field === "free_percent" ? "%" : " GB";
    const items = [...new Set([...options, value])].sort((a, b) => a - b).map(n => ({ value: String(n), label: n + unit }));
    return <SettingRow key={field} title={label} control={<PopUp label={label} value={String(value)} items={items} disabled={disabled}
      onChange={v => save("--" + field.replace("_", "-"), v)} />} />;
  });
}

export function Inventory({ doc, reload, disabled }: { doc: StorageStatusDoc; reload: () => void; disabled: boolean }) {
  const warnings = new Set(doc.warnings);
  return <>
    {!!warnings.size && <Callout tone={warnings.has("critical") || warnings.has("disk") ? "err" : "warn"} title="Review storage">
      {warnings.has("session") && "A chat is using a lot of disk space. "}
      {warnings.has("critical") ? "Total usage reached the critical limit. " : warnings.has("total") && "Total usage reached its warning limit. "}
      {warnings.has("disk") && "Disk space is low. "}
      Warnings never stop builds or delete anything.
    </Callout>}
    <Callout tone={doc.incomplete ? "warn" : "neutral"} title={doc.incomplete ? "Partial storage estimate" : "Storage estimates"}
      action={<Button variant="secondary" size="sm" disabled={disabled} onClick={reload}>Refresh</Button>}>
      {doc.scanned_at && <p>Scanned {new Date(doc.scanned_at).toLocaleString()}{doc.disk_free_percent !== undefined && " · " + doc.disk_free_percent.toFixed(1) + "% free"}</p>}
      <p>Pending release {bytesLabel(doc.pending_bytes ?? 0)} · Protected {bytesLabel(doc.protected_bytes ?? 0)} · Failed {bytesLabel(doc.failed_bytes ?? 0)}</p>
      {!!doc.unknown_count && <p>Owner unknown · {doc.unknown_count} items · {bytesLabel(doc.unknown_bytes ?? 0)} · View only</p>}
      <p>Only files Catalyst knows are temporary can go to the trash. If a chat goes quiet for 24 hours, Catalyst asks you rather than tidying up. Trash still uses space until emptied.</p>
    </Callout>
  </>;
}
