import { useRef, useState } from "react";
import { useApp, useDocument } from "../app-context";
import { archiveScope, isArchiveBundle, isArchiveList, type ArchiveBundle } from "../cli/archive-types";
import { Button } from "../ui/controls";
import { CardBody, Heading, Note, SettingRow, Stack } from "../ui/layout";
import { Badge, Card, ConfirmDialog, ErrorNote, PanelError, when } from "../ui/parts";

const size = (bytes: number) => `${(bytes / 1024 / 1024).toFixed(1)} MiB`;
function StorageNote({ used, budget }: { used: number; budget: number }) {
  return <Note>{size(used)} of {size(budget)} used. Kept until you delete it. When full, new saves are refused; saved evidence is not evicted.</Note>;
}
export function PreserveEvidence({ sessionRef, snapshot, activityId }: { sessionRef: string; snapshot: string; activityId: string }) {
  const { runCli } = useApp();
  const storage = useDocument(["evidence", "list"], isArchiveList, { session_ref: sessionRef });
  const locked = useRef(false);
  const [busy, setBusy] = useState(false);
  const [saved, setSaved] = useState<ArchiveBundle | null>(null);
  const [error, setError] = useState<string | null>(null);
  async function save() {
    if (locked.current || !storage.doc || storage.doc.session_ref !== sessionRef) return;
    locked.current = true; setBusy(true); setError(null);
    try {
      const out = await runCli(["evidence", "preserve"], { session_ref: sessionRef, snapshot, activity_id: activityId }).done;
      if (out.kind === "error") throw new Error(out.message);
      if (out.kind !== "document" || !isArchiveBundle(out.body) || out.body.mode !== "preserve" || out.body.session_ref !== sessionRef || out.body.bundle.source_id !== activityId || out.body.bundle.source_kind !== "activity") throw new Error("The CLI did not return a valid saved receipt.");
      setSaved(out.body.bundle);
      storage.reload();
    } catch (error) { setError(error instanceof Error ? error.message : "Evidence could not be saved."); locked.current = false; }
    finally { setBusy(false); }
  }
  return (
    <section aria-label="Preserve evidence" className="flex flex-col items-start gap-2">
      <Heading level={4}>Keep this evidence</Heading>
      {storage.doc && <StorageNote used={storage.doc.used_bytes} budget={storage.doc.budget_bytes} />}
      <ErrorNote message={storage.error ?? error} />
      {!saved && <Button variant="secondary" size="sm" disabled={busy || !storage.doc} onClick={() => void save()}>Preserve evidence</Button>}
      {saved && <><p className="text-sm text-foreground" role="status">{saved.completeness === "complete" ? "Saved locally." : "Saved with missing parts."} Find it in Settings → Privacy.</p>{saved.missing_parts.map((part) => <Note key={part}>{part}</Note>)}</>}
    </section>
  );
}
export function ArchiveBrowser() {
  const { runCli } = useApp();
  const storage = useDocument(["evidence", "list"], isArchiveList, {});
  const locked = useRef(false);
  const [busy, setBusy] = useState(false);
  const [selected, setSelected] = useState<ArchiveBundle | null>(null);
  const [confirming, setConfirming] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [removed, setRemoved] = useState<Set<string>>(new Set());
  async function run(verb: "show" | "delete", id: string) {
    const scope = archiveScope(id);
    if (locked.current || !scope) return;
    locked.current = true; setBusy(true); setError(null);
    if (verb === "show") setSelected(null);
    try {
      const out = await runCli(["evidence", verb], { session_ref: scope, id }).done;
      if (out.kind === "error") throw new Error(out.message);
      if (out.kind !== "document") throw new Error("The CLI returned an unavailable response.");
      if (verb === "show") {
        if (!isArchiveBundle(out.body) || out.body.mode !== "show" || out.body.session_ref !== scope || out.body.bundle.id !== id) throw new Error("The saved evidence could not be verified.");
        setSelected(out.body.bundle);
      } else {
        const body = out.body as Record<string, unknown>;
        if (body.schema_version !== 1 || body.mode !== "delete" || body.session_ref !== scope || body.id !== id || body.deleted !== true) throw new Error("Deletion was not confirmed.");
        setRemoved((items) => new Set([...items, id])); setConfirming(null);
        if (selected?.id === id) setSelected(null);
        storage.reload();
      }
    } catch (error) { setError(error instanceof Error ? error.message : "Saved evidence is unavailable."); }
    finally { locked.current = false; setBusy(false); }
  }
  // Privacy shows this card only once something is saved (or the list can't be read): an empty archive is nothing to manage.
  const anySaved = storage.doc ? [...storage.doc.items, ...storage.doc.unavailable].some((item) => !removed.has(item.id)) : false;
  if (!anySaved && !storage.error && !selected) return null;
  return <Card title="Saved Evidence" label="Saved Evidence">
    <CardBody className="border-b">
      <Stack gap="sm" className="items-start">
        {storage.doc && <StorageNote used={storage.doc.used_bytes} budget={storage.doc.budget_bytes} />}
        {storage.error ? <div className="self-stretch"><PanelError message={storage.error} onRetry={storage.reload} retryLabel="Try Again" /></div> : <ErrorNote message={error} />}
      </Stack>
    </CardBody>
    {storage.doc?.items.filter((item) => !removed.has(item.id)).map((item) => <SettingRow
      key={item.id}
      title={`${item.source_kind.replaceAll("_", " ")} · ${when(item.saved_at)}`}
      description={<>{size(item.bytes)} · <code className="font-mono">{item.source_id}</code></>}
      control={<>
        <Badge>{item.completeness === "complete" ? "Complete record" : "Missing parts"}</Badge>
        <Button variant="secondary" size="sm" disabled={busy} onClick={() => void run("show", item.id)}>Read saved evidence</Button>
        <Button variant="tertiary" size="sm" disabled={busy} onClick={() => setConfirming(item.id)}>Delete saved evidence</Button>
      </>}
    />)}
    {storage.doc?.unavailable.filter((item) => !removed.has(item.id)).map((item) => <SettingRow
      key={item.id}
      title={`${item.reason} · ${size(item.bytes)}`}
      control={<Button variant="tertiary" size="sm" disabled={busy} onClick={() => setConfirming(item.id)}>Delete unreadable bundle</Button>}
    />)}
    {confirming && <ConfirmDialog title="Delete Saved Evidence?" icon="trash" confirmLabel="Delete" destructive busy={busy} onCancel={() => setConfirming(null)} onConfirm={() => void run("delete", confirming)}>
      This saved copy is deleted for good, and its original trace may already be gone.
      <ErrorNote message={error} />
    </ConfirmDialog>}
    {selected && <CardBody>
      <Stack gap="sm">
        <Heading level={4}>Saved contents</Heading>
        {selected.missing_parts.map((part) => <Note key={part}>{part}</Note>)}
        <pre className="max-h-85 overflow-auto rounded-md bg-snippet p-3 font-mono text-xs whitespace-pre-wrap wrap-anywhere text-snippet-foreground">{JSON.stringify(selected.data, null, 2)}</pre>
      </Stack>
    </CardBody>}
  </Card>;
}
