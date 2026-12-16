import { type ReactNode, useRef, useState } from "react";
import { useApp, useDevice, useDocument } from "../app-context";
import {
  bytesLabel,
  isStorageConfig,
  isStorageEmpty,
  isStorageRestore,
  isStorageStatus,
  type StorageItem,
  type StorageSession,
  type StorageStatusDoc,
  type StorageTracked,
} from "../cli/storage-types";
import { Callout } from "../ui/callout";
import { Button, PopUp } from "../ui/controls";
import { CardBody, metricRow, Note, Page, SettingRow } from "../ui/layout";
import { Badge, Card, ConfirmDialog, EmptyState, ErrorNote, Loading, Metric, PanelError, Spinner, Toggle, toolName, when } from "../ui/parts";
import { Toolbar, Window } from "../ui/window";
import { PlanBadge } from "../ui/plan";
import { RowGroup, ScrollList } from "../ui/disclosure";

export const STATUS_ARGS = ["storage", "status"];

/** The page's views: what is in the trash, what sessions still hold, and the cleanup settings. */
export type StorageTab = "trash" | "disk" | "settings";
const TABS: [StorageTab, string][] = [["trash", "Trash"], ["disk", "On Disk"], ["settings", "Settings"]];
/** How many trash sessions start open; older ones show their summary line until opened. */
const GROUPS_OPEN = 3;

/** How a path came to be the session's, in plain words. */
const VIA: Record<string, string> = {
  scratch: "The session's scratch folder",
  write: "Written by the agent",
  shell: "Made by a shell command",
  mktemp: "Made with mktemp",
};
const viaLabel = (via: string) => VIA[via] ?? via;

const KEEP = "Keep trashed items for";
const RETENTION_CHOICES = [1, 3, 7, 14, 30, 90];
const daysLabel = (days: number) => (days === 7 ? "1 Week" : days === 14 ? "2 Weeks" : days === 30 ? "1 Month" : days === 90 ? "3 Months" : `${days} ${days === 1 ? "Day" : "Days"}`);

/** The last path segment, for a row's title; the full path is the line under it. */
const baseName = (path: string) => path.split("/").filter(Boolean).pop() ?? path;
const day = (ts: string) => new Date(ts).toLocaleDateString([], { month: "short", day: "numeric" });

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

/** The trash, grouped by the session that left it, newest session first. */
function trashBySession(status: StorageStatusDoc): { key: string; provider: string; endedAt: string; items: StorageItem[]; bytes: number }[] {
  const groups = new Map<string, { key: string; provider: string; endedAt: string; items: StorageItem[]; bytes: number }>();
  for (const item of status.trash) {
    const group = groups.get(item.session_key) ?? { key: item.session_key, provider: item.provider, endedAt: item.trashed_at, items: [], bytes: 0 };
    group.items.push(item);
    group.bytes += item.bytes;
    if (item.trashed_at > group.endedAt) group.endedAt = item.trashed_at;
    groups.set(item.session_key, group);
  }
  for (const group of groups.values()) group.items.sort((a, b) => b.bytes - a.bytes);
  return [...groups.values()].sort((a, b) => b.endedAt.localeCompare(a.endedAt));
}

/** What sessions hold on disk now: open sessions' scratch folders and recorded paths still there. */
function stillOnDisk(status: StorageStatusDoc): { session: StorageSession; paths: StorageTracked[] }[] {
  return status.sessions
    .map((session) => ({ session, paths: session.tracked.filter((t) => t.exists && !t.trashed).sort((a, b) => b.bytes - a.bytes) }))
    .filter(({ session, paths }) => paths.length > 0 || (!session.ended_at && session.scratch_bytes > 0));
}

/**
 * Storage: what agents' sessions left on this Mac. A session's scratch folder and what it provably made in a
 * temporary folder move to OpenBox's trash when it ends; here they can be put back or removed for good, and the
 * trash's keeping time and the cleanup itself set. Every change runs `openbox storage` through the allow-list.
 */
export default function Storage() {
  const { runCli } = useApp();
  const device = useDevice();
  const status = useDocument(STATUS_ARGS, isStorageStatus);
  const doc = status.doc;
  const locked = useRef(false);
  const [busy, setBusy] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [notice, setNotice] = useState<string | null>(null);
  const [confirmEmpty, setConfirmEmpty] = useState(false);
  const [shorten, setShorten] = useState<number | null>(null);
  const [tab, setTab] = useState<StorageTab>("trash");
  const panel = (key: StorageTab) => ({ role: "tabpanel", id: `storage-panel-${key}`, "aria-labelledby": `storage-tab-${key}`, className: "flex flex-col gap-4" });

  /** Runs one storage change, then reads the status again. */
  async function change(id: string, args: string[], done: (body: unknown) => string | null) {
    if (locked.current) return;
    locked.current = true;
    setBusy(id);
    setError(null);
    setNotice(null);
    try {
      const out = await runCli(args).done;
      if (out.kind === "error") throw new Error(out.message || "OpenBox could not make that change.");
      if (out.kind !== "document") throw new Error("The OpenBox CLI returned an unexpected answer.");
      setNotice(done(out.body));
    } catch (e) {
      setError(e instanceof Error ? e.message : "OpenBox could not make that change.");
    } finally {
      locked.current = false;
      setBusy(null);
      status.reload();
    }
  }

  const restored = (body: unknown) => {
    if (!isStorageRestore(body)) throw new Error("The restore could not be confirmed.");
    const [first] = body.restored;
    if (body.restored.length === 1 && first) return `Restored ${first.original_path}.`;
    return `Restored ${body.restored.length} items.`;
  };
  const restoreItem = (item: StorageItem) => change(`restore:${item.id}`, ["storage", "restore", item.id], restored);
  const restoreSession = (key: string) => change(`restore-session:${key}`, ["storage", "restore", "--session", key], restored);
  const emptyTrash = () =>
    change("empty", ["storage", "empty", "--all"], (body) => {
      if (!isStorageEmpty(body)) throw new Error("Emptying the trash could not be confirmed.");
      setConfirmEmpty(false);
      return `Removed ${body.removed.length} ${body.removed.length === 1 ? "item" : "items"}, ${bytesLabel(body.bytes)}.`;
    });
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

  const groups = doc ? trashBySession(doc) : [];
  const onDisk = doc ? stillOnDisk(doc) : [];
  const retention = doc?.config.retention_days ?? 7;
  const choices = RETENTION_CHOICES.includes(retention) ? RETENTION_CHOICES : [...RETENTION_CHOICES, retention].sort((a, b) => a - b);

  return (
    <Window toolbar={<Toolbar title="Storage" page="storage" views={{ label: "Storage view", tabs: TABS, current: tab, onChange: setTab, idPrefix: "storage", tour: "storage-tabs" }}><PlanBadge plan="free" /></Toolbar>}>
      <Page>
        {status.error && !doc && <PanelError title="Storage is unavailable" message={status.error} onRetry={status.reload} />}
        {!doc && !status.error && <Loading label="Reading storage" />}
        {doc && (
          <>
            {!doc.supported && (
              <Callout tone="neutral" icon="laptop" title="Storage cleanup isn't available here">
                It works on macOS and Linux. Nothing is moved on this {device}.
              </Callout>
            )}
            {doc.supported && !doc.config.cleanup && (
              <Callout
                tone="neutral"
                icon="trash"
                title="Cleanup is off"
                action={
                  <Button size="sm" variant="secondary" disabled={busy !== null} onClick={() => void setCleanup(true)}>
                    Turn On
                  </Button>
                }
              >
                Agents' leftovers stay where they are. The trash below still works.
              </Callout>
            )}
            <div className={metricRow(3)} data-tour="storage-metrics">
              <Metric label="In the Trash" value={bytesLabel(doc.trash_bytes)} caption={`${doc.trash.length} ${doc.trash.length === 1 ? "item" : "items"}`} />
              <Metric label="Held by Sessions" value={bytesLabel(doc.live_bytes)} />
              <Metric label="Kept For" value={daysLabel(retention)} caption="then removed" />
            </div>
            {notice && (
              <p role="status" className="text-sm text-secondary-foreground">
                {notice}
              </p>
            )}
            <ErrorNote message={error ?? (doc ? status.error : null)} />

            {tab === "trash" && <div {...panel("trash")}>
            <Card
              title="Trash"
              label="Trash"
              tour="storage-trash"
              sub="What sessions left when they ended. Restore puts an item back where it was."
              right={
                <Button variant="danger-secondary" size="sm" disabled={removable.length === 0 || busy !== null} onClick={() => setConfirmEmpty(true)}>
                  Empty Trash…
                </Button>
              }
            >
              {groups.length === 0 && <EmptyState title="The trash is empty">When an agent's session ends, what it left in temporary folders shows up here.</EmptyState>}
              {groups.length > 0 && (
                <ScrollList label="Trashed items by session">
                  {groups.map((group, g) => (
                    <RowGroup
                      key={group.key}
                      label={`${toolName(group.provider)} session ended ${when(group.endedAt)}`}
                      defaultOpen={g < GROUPS_OPEN}
                      title={<>
                        <span className="text-sm font-medium text-foreground">{toolName(group.provider)} session</span>
                        <span className="text-xs font-normal text-muted-foreground">ended {when(group.endedAt)}</span>
                      </>}
                      meta={`${group.items.length} ${group.items.length === 1 ? "item" : "items"} · ${bytesLabel(group.bytes)}`}
                      actions={group.items.length > 1 && (
                        <Button variant="link" size="sm" disabled={busy !== null} onClick={() => void restoreSession(group.key)}>
                          {busy === `restore-session:${group.key}` && <Spinner />}
                          Restore All
                        </Button>
                      )}
                      rows={group.items.map((item, i) => (
                        <SettingRow
                          key={item.id}
                          className="items-center"
                          title={<span data-user-content>{baseName(item.original_path)}</span>}
                          control={
                            <Button size="sm" variant="secondary" data-tour={g === 0 && i === 0 ? "storage-restore" : undefined} disabled={busy !== null} onClick={() => void restoreItem(item)} aria-label={`Restore ${item.original_path}`}>
                              {busy === `restore:${item.id}` && <Spinner />}
                              Restore
                            </Button>
                          }
                        >
                          <Detail path={item.original_path}>
                            {viaLabel(item.via)} · {bytesLabel(item.bytes)}
                            {item.restore_only && " · Kept for recovery. Restore this item when its original path is free."}
                            {!item.restore_only && item.purge_at && ` · removed ${day(item.purge_at)}`}
                          </Detail>
                        </SettingRow>
                      ))}
                    />
                  ))}
                </ScrollList>
              )}
            </Card>
            </div>}

            {tab === "disk" && <div {...panel("disk")}>
            <Card title="Still on This Disk" label="Still on this disk" tour="storage-live" sub={`What sessions made that is still in place on this ${device}.`}>
              {onDisk.length === 0 && <EmptyState title="Nothing left behind">No session is holding scratch or files OpenBox recorded.</EmptyState>}
              {onDisk.length > 0 && (
                <ScrollList label="Files sessions still hold">
                  {onDisk.map(({ session, paths }) => (
                    <RowGroup
                      key={session.key}
                      label={`${toolName(session.provider)} session started ${when(session.started_at)}`}
                      title={<>
                        <span className="text-sm font-medium text-foreground">{toolName(session.provider)} session</span>
                        {session.ended_at ? <Badge tone="gray">Ended</Badge> : <Badge tone="ok">Running</Badge>}
                        <span className="text-xs font-normal text-muted-foreground">started {when(session.started_at)}</span>
                      </>}
                      meta={`${paths.length} ${paths.length === 1 ? "path" : "paths"}`}
                      rows={[
                        ...(!session.ended_at && session.scratch_bytes > 0 ? [<Note key="scratch" className="border-b px-6 py-3">Scratch folder: {bytesLabel(session.scratch_bytes)}. It moves to the trash when the session ends.</Note>] : []),
                        ...paths.map((path) => (
                          <SettingRow key={path.path} title={<span data-user-content>{baseName(path.path)}</span>}>
                            <Detail path={path.path}>
                              {viaLabel(path.via)} · {bytesLabel(path.bytes)} ·{" "}
                              {path.movable ? (session.ended_at ? "left in place" : "moves to the trash when the session ends") : "stays where it is: OpenBox only asks the agent about it"}
                            </Detail>
                          </SettingRow>
                        )),
                      ]}
                    />
                  ))}
                </ScrollList>
              )}
            </Card>
            </div>}

            {tab === "settings" && <div {...panel("settings")}>
            <Card title="Cleanup" label="Cleanup" tour="storage-settings">
              <CardBody>
                <SettingRow
                  className="items-center"
                  title="Clean up after agents"
                  description="Gives each session a scratch folder, asks the agent once to remove what it made, and moves what's left to the trash when the session ends."
                  control={<Toggle on={doc.config.cleanup} label="Clean up after agents" disabled={!doc.supported || busy !== null} onChange={(on) => void setCleanup(on)} />}
                />
                <SettingRow
                  className="items-center"
                  title={KEEP}
                  description={doc.last_purge ? `Last cleared ${when(doc.last_purge.at)}${doc.last_purge.removed > 0 ? `, ${doc.last_purge.removed} removed` : ""}.` : "The trash is cleared every hour."}
                  control={<PopUp label={KEEP} value={String(retention)} disabled={busy !== null} onChange={(v) => chooseRetention(Number(v))} items={choices.map((d) => ({ value: String(d), label: daysLabel(d) }))} />}
                />
              </CardBody>
            </Card>
            </div>}
          </>
        )}
      </Page>
      {confirmEmpty && doc && (
        <ConfirmDialog title="Empty the Trash?" icon="trash" confirmLabel="Empty Trash" destructive busy={busy === "empty"} onCancel={() => setConfirmEmpty(false)} onConfirm={() => void emptyTrash()}>
          {removable.length} {removable.length === 1 ? "item" : "items"} ({bytesLabel(removable.reduce((sum, item) => sum + item.bytes, 0))}) will be removed for good. They can&apos;t be restored.
        </ConfirmDialog>
      )}
      {shorten !== null && (
        <ConfirmDialog
          title="Keep Trashed Items for Less Time?"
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
    </Window>
  );
}
