import { useEffect, useRef, useState } from "react";
import { Checkbox } from "@/components/ui/checkbox";
import { Label } from "@/components/ui/label";
import { useCli } from "../app-context";
import { isRestore, type RestoreChange, type RestoreDoc, type RestoreResult } from "../cli/types";
import { Button } from "../ui/controls";
import { ErrorNote, Loading, Modal, Spinner } from "../ui/parts";

const plural = (n: number, one: string, many = `${one}s`) => `${n} ${n === 1 ? one : many}`;
const TITLE = "Restore Saved Files";

/** A path list that scrolls when it is long; the paths are the developer's own, so they wrap, never cut. */
function Paths({ label, paths }: { label: string; paths: string[] }) {
  return <ul aria-label={label} className="max-h-40 overflow-y-auto rounded-lg border bg-muted/40 px-3 py-2 font-mono text-xs">
    {paths.map((p) => <li key={p} data-user-content="" className="py-0.5 wrap-anywhere">{p}</li>)}
  </ul>;
}

const pathsOf = (plan: RestoreChange[], action: RestoreChange["action"]) => plan.filter((c) => c.action === action).map((c) => c.path);
/** A conflict whose command result was not recorded is "unverified"; one without a reason (an older OpenBox) reads as before. */
const isUnverified = (c: RestoreChange) => c.reason === "unverified";

/** What is true of files left alone, by what the CLI recorded for each. */
function leftAlonePhrase(paths: string[], plan: RestoreChange[]) {
  const unverified = plan.filter((c) => isUnverified(c) && paths.includes(c.path)).length;
  const n = paths.length;
  if (unverified === 0) return `${plural(n, "file")} changed since the command and ${n === 1 ? "was" : "were"} left alone.`;
  if (unverified === n) return `${plural(n, "file")} differ${n === 1 ? "s" : ""} from what the command left (newer work, or the command's own output) and ${n === 1 ? "was" : "were"} left alone.`;
  return `${plural(n, "file")} ${n === 1 ? "was" : "were"} left alone: ${n - unverified} changed since the command, ${unverified} differ from what it left (newer work, or its own output).`;
}

/** The removal git still has staged is not undone by a restore; say so and how to unstage it. */
function StagedRemovals({ paths }: { paths: string[] }) {
  if (paths.length === 0) return null;
  return <section aria-label="Removals still staged" data-slot="restore-staged" className="flex flex-col gap-1.5">
    <p>Git staged the removal of {plural(paths.length, "of these file")}. Restoring puts {paths.length === 1 ? "it" : "them"} back in the work tree and leaves the removal staged, so git lists {paths.length === 1 ? "it" : "them"} as deleted and untracked. To unstage: <code className="rounded bg-muted px-1 font-mono text-xs">git restore --staged -- &lt;path&gt;</code></p>
    <Paths label="Staged removals" paths={paths} />
  </section>;
}

/**
 * Puts back the files OpenBox saved before a local destructive git command. It first asks the CLI what
 * would come back (`openbox restore <id> --dry-run`) and shows that, then restores only on confirm.
 * A file that changed after the command is a conflict: it is left alone, and replaced only when the
 * developer ticks the box that says so (`--overwrite-changed`, which saves its current content first).
 * That run carries the digest of the changed files the dry run showed (`--conflicts-digest`): if the files
 * are no longer those, the CLI writes nothing and answers with the changed list, which replaces the preview.
 * The screen that opens it owns closing it.
 */
export function RestoreDialog({ snapshot, part, onClose }: { snapshot: { id: string; files: number }; part?: string; onClose: () => void }) {
  const cli = useCli();
  // A call that saved several work trees restores each on its own: the title says which this is.
  const title = part ? `${TITLE} (${part})` : TITLE;
  const [preview, setPreview] = useState<RestoreDoc | null>(null);
  const [done, setDone] = useState<RestoreDoc | null>(null);
  const [overwrite, setOverwrite] = useState(false);
  const [stale, setStale] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);
  const asked = useRef(false);

  // What would come back, asked once when the dialog opens.
  useEffect(() => {
    if (asked.current) return;
    asked.current = true;
    void cli.run(["restore", snapshot.id, "--dry-run"]).then((out) => {
      if (out?.kind !== "document") return;
      if (isRestore(out.body)) setPreview(out.body);
      else setProblem("OpenBox answered in a form this app does not understand. Update OpenBox and try again.");
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps -- one dry run per open
  }, []);

  async function restore() {
    setProblem(null);
    setStale(false);
    const digest = preview?.conflicts_digest;
    const out = await cli.run(["restore", snapshot.id, ...(overwrite && digest ? ["--overwrite-changed", "--conflicts-digest", digest] : [])]);
    if (out?.kind !== "document") return;
    if (!isRestore(out.body)) {
      setProblem("OpenBox answered in a form this app does not understand. Update OpenBox and try again.");
    } else if (out.body.result?.stale_preview) {
      // The changed files are not the ones that were shown: nothing was written. Show the new list.
      setPreview(out.body);
      setOverwrite(false);
      setStale(true);
    } else setDone(out.body);
  }

  const error = problem ?? cli.error;
  const busy = cli.busy;
  const close = <Button key="close" variant="secondary" onClick={onClose} disabled={busy}>{done ? "Done" : "Cancel"}</Button>;

  // Whatever the CLI answered with the restore is the end of it; a restore with nothing left to do says so.
  if (done) return <Modal label={title} title={title} icon="check" actions={close}>
    <Result result={done.result ?? { restored: [], deleted: [], refused: [], failed: [] }} plan={done.plan} stagedRemovals={done.staged_removals ?? []} />
  </Modal>;

  if (!preview) return <Modal label={title} title={title} icon="camera" actions={close}>
    {error ? <ErrorNote title="Could not check this snapshot" message={error} /> : <Loading label="Checking what would come back" lines={3} />}
  </Modal>;

  const back = pathsOf(preview.plan, "restore");
  const removed = pathsOf(preview.plan, "delete");
  const changedAfter = preview.plan.filter((c) => c.action === "conflict" && !isUnverified(c)).map((c) => c.path);
  const unverified = preview.plan.filter((c) => c.action === "conflict" && isUnverified(c)).map((c) => c.path);
  const changed = [...changedAfter, ...unverified];
  const count = back.length + removed.length + (overwrite ? changed.length : 0);

  if (preview.plan.length === 0) return <Modal label={title} title={title} icon="check" actions={close}>
    <p className="text-sm text-secondary-foreground">Nothing to restore. Every file already matches what OpenBox saved.</p>
  </Modal>;

  return <Modal label={title} title={title} icon="camera" wide actions={<>
    {close}
    <Button key="restore" variant="primary" onClick={() => void restore()} disabled={busy || count === 0}>
      {busy ? <><Spinner />Restoring…</> : `Restore ${plural(count, "File")}`}
    </Button>
  </>}>
    <div className="flex flex-col gap-4 text-sm text-secondary-foreground">
      <p>OpenBox saved {plural(preview.snapshot.files, "file")} before the command ran. Restoring puts files back as they were then; it does not move the branch or what is staged.</p>
      {stale && <p role="alert" data-slot="restore-stale" className="rounded-lg bg-tint-warning px-3 py-2 text-tint-warning-foreground">
        The changed files are not the ones you were shown, so nothing was written. Check this list and choose again.
      </p>}
      {back.length > 0 && <section aria-label="Files that would be put back" className="flex flex-col gap-1.5">
        <h3 className="font-semibold text-foreground">Would be put back ({back.length})</h3>
        <Paths label="Put back" paths={back} />
      </section>}
      {removed.length > 0 && <section aria-label="Files that would be removed" className="flex flex-col gap-1.5">
        <h3 className="font-semibold text-foreground">Would be removed ({removed.length})</h3>
        <p className="text-xs text-muted-foreground">These were not in your work tree when OpenBox saved it, so restoring takes them out again.</p>
        <Paths label="Removed" paths={removed} />
      </section>}
      {changed.length > 0 && <section aria-label="Files changed since the command" className="flex flex-col gap-1.5">
        {changedAfter.length > 0 && <>
          <h3 className="font-semibold text-foreground">Changed since the command ({changedAfter.length})</h3>
          <p className="text-xs text-muted-foreground">These were edited after it ran. They are left alone unless you choose to replace them.</p>
          <Paths label="Changed since" paths={changedAfter} />
        </>}
        {unverified.length > 0 && <>
          <h3 className="font-semibold text-foreground">Differ from what the command left ({unverified.length})</h3>
          <p className="text-xs text-muted-foreground">OpenBox could not tell whether these are newer work or the command's own output. They are left alone unless you choose to replace them.</p>
          <Paths label="Differ from what the command left" paths={unverified} />
        </>}
        <Label className="mt-1 cursor-pointer items-start font-normal">
          <Checkbox aria-label="Also replace the files changed since" checked={overwrite} disabled={busy || !preview.conflicts_digest} onCheckedChange={(v) => setOverwrite(v === true)} />
          <span className="leading-snug">Also replace these files. Their current content is saved first, so this can be undone too.</span>
        </Label>
      </section>}
      <StagedRemovals paths={preview.staged_removals ?? []} />
      {error && <ErrorNote title="Could not restore" message={error} />}
    </div>
  </Modal>;
}

function Result({ result: r, plan, stagedRemovals }: { result: RestoreResult; plan: RestoreChange[]; stagedRemovals: string[] }) {
  const put = r.restored.length + r.deleted.length;
  return <div className="flex flex-col gap-3 text-sm text-secondary-foreground" role="status">
    <p data-slot="restore-summary" className="font-semibold text-foreground">
      {put === 0 ? "No files were changed." : `Put back ${plural(r.restored.length, "file")}${r.deleted.length ? `, removed ${plural(r.deleted.length, "file")}` : ""}.`}
    </p>
    {r.refused.length > 0 && <section aria-label="Files left alone" className="flex flex-col gap-1.5">
      <p>{leftAlonePhrase(r.refused, plan)}</p>
      <Paths label="Left alone" paths={r.refused} />
    </section>}
    {r.failed.length > 0 && <section aria-label="Files that could not be written" className="flex flex-col gap-1.5">
      <ErrorNote title={`${plural(r.failed.length, "file")} could not be written`} message="Check that the files are not open in another program and that you can write to them, then restore again." />
      <Paths label="Not written" paths={r.failed} />
    </section>}
    <StagedRemovals paths={stagedRemovals.filter((p) => r.restored.includes(p))} />
    {r.head_was && <p data-slot="restore-head">The branch was at <code className="rounded bg-muted px-1 font-mono text-xs">{r.head_was.slice(0, 12)}</code> when the files were saved. Restoring puts the files back, not the branch.</p>}
    {r.safety_snapshot && <p data-slot="restore-safety">The replaced files, as they were, are saved as snapshot <code className="rounded bg-muted px-1 font-mono text-xs">{r.safety_snapshot}</code>. To undo this restore, restore that snapshot.</p>}
  </div>;
}
