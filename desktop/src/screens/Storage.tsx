import { Budgets, Inventory, ReviewDialog, labels } from "./storage-review";
import { type ReactNode, useRef, useState } from "react";
import { useApp, useDevice, useDocument } from "../app-context";
import {
  bytesLabel,
  isStorageConfig,
  matchesStoragePreview,
  type StorageAction,
  type StoragePreview,
  isStorageStatus,
  type StorageSession,
  type StorageStatusDoc,
  type StorageTracked,
} from "../cli/storage-types";
import { Callout } from "../ui/callout";
import { Button, PopUp } from "../ui/controls";
import { Note, Page } from "../ui/layout";
import { Badge, ConfirmDialog, ErrorNote, Loading, PanelError, Toggle, toolName, when } from "../ui/parts";
import { Toolbar, Window } from "../ui/window";
import { ScrollList } from "../ui/disclosure";
import { SettingsBlock, SettingsItem, SettingsSection } from "./settings-rows";

export const STATUS_ARGS = ["storage", "status"];

/** How a path came to be the session's, in plain words. */
const VIA: Record<string, string> = {
  scratch: "This chat’s temporary folder",
  write: "Written by the agent",
  shell: "Made by a command",
  mktemp: "Temporary file",
};
const viaLabel = (via: string) => VIA[via] ?? via;

const KEEP = "Keep trashed items for";
const RETENTION_CHOICES = [1, 3, 7, 14, 30, 90];
/** "seven days", "a day", "30 days": the Trash heading's keeping time. */
const WORDS = ["", "a day", "two days", "three days", "four days", "five days", "six days", "seven days"];
const keptFor = (days: number) => WORDS[days] ?? `${days} days`;
const daysLabel = (days: number) => (days === 7 ? "1 week" : days === 14 ? "2 weeks" : days === 30 ? "1 month" : days === 90 ? "3 months" : `${days} ${days === 1 ? "day" : "days"}`);

/** The last path segment, for a row's title; the full path is the line under it. */
const baseName = (path: string) => path.split(/[\\/]/).filter(Boolean).pop() ?? path;

/** A row's detail: the full path, then what it is. */
function Detail({ path, children }: { path: string; children: ReactNode }) {
  return (
    <div className="mt-0.5 flex flex-col gap-0.5 text-xs text-muted-foreground">
      <span className="font-mono wrap-anywhere" data-user-content>
        {path}
      </span>
      <span>{children}</span>
    </div>
  );
}

/** What sessions hold on disk now: scratch folders, recorded paths still there, and cleanups in progress. */
function stillOnDisk(status: StorageStatusDoc): { session: StorageSession; paths: StorageTracked[] }[] {
  return status.sessions
    .map((session) => ({ session, paths: session.tracked.filter((t) => t.exists && !t.trashed).sort((a, b) => b.bytes - a.bytes) }))
    .filter(({ session, paths }) => paths.length > 0 || session.scratch_bytes > 0 || !!session.operations?.length || !!session.collection_error);
}

/**
 * Storage: what agents' sessions left on this Mac. Verified temporary files move to Catalyst's trash once
 * released. Every restore or removal is previewed first (`storage preview`), then applied with that preview's
 * token (`storage apply`), so what changes is what was shown. Every change runs through the allow-list.
 */
export default function Storage({ embedded = false }: { /** Shown as Settings › Storage: the body only, without a window of its own. */ embedded?: boolean }) {
  const { runCli } = useApp();
  const device = useDevice();
  const status = useDocument(STATUS_ARGS, isStorageStatus);
  const doc = status.doc;
  const locked = useRef(false);
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [preview, setPreview] = useState<StoragePreview | null>(null);
  // Changes need a CLI that speaks this inventory, on a supported system, with the status read.
  const compatible = doc?.inventory_version === 1 && !!doc.scanned_at && typeof doc.incomplete === "boolean";
  const writable = compatible && doc.supported && !status.error;
  const canReview = writable && !doc.incomplete;
  const [shorten, setShorten] = useState<number | null>(null);

  /** Runs one storage change, then reads the status again. */
  async function change(id: string, args: string[], done: (body: unknown) => string | null) {
    if (locked.current) return;
    locked.current = true;
    setBusy(id);
    setError(null);
    setNotice(null);
    try {
      const out = await runCli(args).done;
      if (out.kind === "error") throw new Error(out.message || "Catalyst could not make that change.");
      if (out.kind !== "document") throw new Error("Something went wrong. Update Catalyst and try again.");
      setNotice(done(out.body));
    } catch (e) {
      setError(e instanceof Error ? e.message : "Catalyst could not make that change.");
    } finally {
      locked.current = false;
      setBusy(null);
      if (id !== "preview") status.reload();
    }
  }

  const review = (action: StorageAction, key: string) =>
    change("preview", ["storage", "preview", action, key], body => {
      if (!matchesStoragePreview(body, action, key)) throw new Error("Could not verify this preview. Refresh Storage and try again.");
      setPreview(body);
      return null;
    });
  async function apply(selection: StoragePreview) {
    const { action, key, token } = selection;
    await change("apply", ["storage", "apply", action, key, token], body => {
      if (!matchesStoragePreview(body, action, key) || body.token !== token) throw new Error("Could not confirm the change. Check Storage before trying again.");
      return labels[action] + " completed.";
    });
    setPreview(null);
  }
  const configured = (body: unknown) => {
    if (!isStorageConfig(body)) throw new Error("The setting could not be confirmed.");
    return null;
  };
  const setRetention = (days: number) => change("retention", ["storage", "config", "--retention-days", String(days)], configured);
  const setCleanup = (on: boolean) => change("cleanup", ["storage", "config", "--cleanup", on ? "on" : "off"], configured);
  const removable = doc?.trash.filter((item) => !item.restore_only) ?? [];
  const chooseRetention = (days: number) => {
    if (!doc || days === doc.config.retention_days) return;
    if (days < doc.config.retention_days && removable.length > 0) setShorten(days);
    else void setRetention(days);
  };

  const trash = doc ? [...doc.trash].sort((a, b) => b.trashed_at.localeCompare(a.trashed_at) || b.bytes - a.bytes) : [];
  const onDisk = doc ? stillOnDisk(doc) : [];
  const retention = doc?.config.retention_days ?? 7;
  const choices = RETENTION_CHOICES.includes(retention) ? RETENTION_CHOICES : [...RETENTION_CHOICES, retention].sort((a, b) => a - b);

  const body = (
    <div className="flex flex-col gap-7">
      {status.error && !doc && <PanelError title="Storage is unavailable" message="Catalyst couldn’t read this right now. Try again." onRetry={status.reload} />}
      {!doc && !status.error && <Loading label="Reading storage" />}
      {doc && (
        <>
          {!doc.supported && (
            <Callout tone="neutral" icon="laptop" title="Storage cleanup isn’t available here">
              Nothing is moved on this {device}.
            </Callout>
          )}
          {!compatible && <Callout title="Read-only storage">Use a compatible Catalyst command-line tool to review or recover files.</Callout>}
          {compatible && <Inventory doc={doc} reload={status.reload} disabled={busy !== null} />}
          {writable && !doc.config.cleanup && (
            <Callout
              tone="neutral"
              icon="trash"
              title="Cleanup is off"
              action={
                <Button size="sm" variant="secondary" disabled={busy !== null} onClick={() => void setCleanup(true)}>
                  Turn on
                </Button>
              }
            >
              Files your agents leave behind stay where they are. Trash below still works.
            </Callout>
          )}
          {notice && (
            <p role="status" className="text-sm text-secondary-foreground">
              {notice}
            </p>
          )}
          <ErrorNote message={error ?? (doc ? status.error : null)} />

          <SettingsSection title="Trash" data-tour="storage-trash" right={`Kept for ${keptFor(retention)}`}>
            {trash.length === 0 && <SettingsBlock>Trash is empty. Temporary files Catalyst tidies up appear here.</SettingsBlock>}
            {trash.length > 0 && (
              <ScrollList label="Trashed items">
                {trash.map((item, i) => (
                  <SettingsItem
                    key={item.id}
                    title={<span data-user-content>{baseName(item.original_path)}</span>}
                    control={writable && <div className="flex flex-wrap gap-2">
                      <Button size="sm" variant="secondary" data-tour={i === 0 ? "storage-restore" : undefined} disabled={busy !== null} onClick={() => void review("restore", item.id)} aria-label={`Restore ${item.original_path}`}>Restore…</Button>
                      {canReview && !item.restore_only && <Button size="sm" variant="danger-secondary" disabled={busy !== null} onClick={() => void review("empty", item.id)} aria-label={`Remove permanently ${item.original_path}`}>Remove permanently…</Button>}
                    </div>}
                  >
                    <Detail path={item.original_path}>
                      {toolName(item.provider)} · trashed {when(item.trashed_at)} · {viaLabel(item.via)} · {bytesLabel(item.bytes)}
                      {item.restore_only && " · Kept so you can restore it once nothing else is in its old place."}
                      {!item.restore_only && item.purge_at && ` · restore before ${new Date(item.purge_at).toLocaleDateString()}`}
                    </Detail>
                  </SettingsItem>
                ))}
              </ScrollList>
            )}
          </SettingsSection>

          <SettingsSection title="Still on this disk" data-tour="storage-live" right={bytesLabel(doc.live_bytes)}>
            {onDisk.length === 0 && <SettingsBlock>No chats have temporary files left on this disk.</SettingsBlock>}
            {onDisk.map(({ session, paths }) => (
              <SettingsItem
                key={session.key}
                title={<span className="flex flex-wrap items-center gap-2">{toolName(session.provider)} session<Badge tone="gray">{session.activity === "recent" ? "Recent activity" : session.activity === "quiet" ? "No recent activity" : session.ended_at ? "Finished" : "Unknown"}</Badge></span>}
                description={`Last active ${when(session.last_seen)} · ${bytesLabel(session.scratch_bytes + (session.operations ?? []).reduce((sum, op) => sum + op.bytes, 0) + paths.reduce((sum, path) => sum + path.bytes, 0))}`}
              >
                <Note>Scratch folder · {bytesLabel(session.scratch_bytes)}{session.keep && " · Kept"}{session.finished && " · Marked finished"}</Note>
                {session.scratch_dir && <span data-user-content className="wrap-anywhere text-xs">{session.scratch_dir}</span>}
                {session.collection_error && <Note>{session.collection_error}</Note>}
                {session.operations?.map(op => <Note key={op.id}>
                  {op.state} · {bytesLabel(op.bytes)} · {when(op.updated_at)}{op.reason && " · " + op.reason}
                  {op.next_retry && " · Next retry " + new Date(op.next_retry).toLocaleString()}
                </Note>)}
                {canReview && session.reviewable && <div className="flex flex-wrap gap-2">
                  {(["keep", "finish", "release", "retry"] as const).filter(action =>
                    action === "keep" ? !session.keep : action === "finish" ? !session.finished && !session.ended_at :
                    !session.keep && doc.config.cleanup && session.operations?.some(op => op.state === (action === "release" ? "closed" : "retry"))
                  ).map(action => <Button key={action} size="sm" variant="secondary" disabled={busy !== null}
                    onClick={() => void review(action, session.key)}>{labels[action]}…</Button>)}
                </div>}
                {paths.map((path) => (
                  <Detail key={path.path} path={path.path}>
                    {viaLabel(path.via)} · {bytesLabel(path.bytes)} · {path.left || "kept in place"}
                  </Detail>
                ))}
              </SettingsItem>
            ))}
          </SettingsSection>

          <SettingsSection title="Cleanup" data-tour="storage-settings">
            <SettingsItem
              title="Clean up after agents"
              description="Moves temporary files your agents have finished with to the trash. Anything still in use, or that Catalyst isn’t sure about, stays put."
              control={<Toggle on={doc.config.cleanup} label="Clean up after agents" disabled={!writable || busy !== null} onChange={(on) => void setCleanup(on)} />}
            />
            <SettingsItem
              title={KEEP}
              description={doc.last_purge ? `Last cleared ${when(doc.last_purge.at)}${doc.last_purge.removed > 0 ? `, ${doc.last_purge.removed} removed` : ""}.` : "The trash is cleared every hour."}
              control={<PopUp label={KEEP} value={String(retention)} disabled={!writable || busy !== null} onChange={(v) => chooseRetention(Number(v))} items={choices.map((d) => ({ value: String(d), label: daysLabel(d) }))} />}
            />
          </SettingsSection>

          {compatible && <SettingsSection title="Storage warnings" right="Warnings only. Nothing is stopped or deleted.">
            <SettingsBlock><Budgets doc={doc} disabled={!writable || busy !== null} save={(flag, value) => void change("budget", ["storage", "config", flag, value], configured)} /></SettingsBlock>
          </SettingsSection>}
        </>
      )}
    </div>
  );

  const dialogs = (
    <>
      {preview && <ReviewDialog preview={preview} busy={busy !== null} cancel={() => setPreview(null)} apply={() => void apply(preview)} />}
      {shorten !== null && (
        <ConfirmDialog
          title="Keep trashed items for less time?"
          confirmLabel="Change"
          destructive
          onCancel={() => setShorten(null)}
          onConfirm={() => {
            const days = shorten;
            setShorten(null);
            void setRetention(days);
          }}
        >
          Items trashed more than {daysLabel(shorten).toLowerCase()} ago are removed at the next hourly cleanup and can&apos;t be restored.
        </ConfirmDialog>
      )}
    </>
  );

  if (embedded) return <>{body}{dialogs}</>;
  return (
    <Window toolbar={<Toolbar title="Storage" page="storage" />}>
      <Page>{body}</Page>
      {dialogs}
    </Window>
  );
}
