// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { doc, fail, fakeCli, renderWith } from "../testing/harness";
import { action, listDoc, turn } from "../testing/timeline-documents";
import { RestoreDialog } from "./RestoreDialog";
import SessionActivityList from "./SessionActivityList";
import { agentOf } from "./timeline-actions";

const ID = "3fa9c1d2b4e6";
const SNAPSHOT = { id: ID, repo: "/repo", created: "2026-11-30T09:00:00Z", files: 3, trigger: ["dangerous_commands/git-checkout-discard"] };
/** What the dry run reported for the changed files: the CLI's own digest of them, which an overwrite passes back. */
const DIGEST = "7c1f4e9a2b8d3056a1c7e4f09b2d8a35e6f1c0b47d9a2e3f58b6c1d04a7e9f23";
const NEWER_DIGEST = "e2b94a60d1f37c58a09e6b3d42c7f18a5d0e9b6c3a71f2480d5e6c9b1a3f7d04";
const planned = (plan: { path: string; action: string }[], result?: Record<string, unknown>, digest = DIGEST) => ({
  lines: [doc({
    snapshot: SNAPSHOT, dry_run: result === undefined, plan,
    ...(plan.some((c) => c.action === "conflict") ? { conflicts_digest: digest } : {}),
    ...(result ? { result } : {}),
  })],
});
const OVERWRITE = `restore ${ID} --overwrite-changed --conflicts-digest ${DIGEST}`;
const outcome = (o: Partial<Record<"restored" | "deleted" | "refused" | "failed", string[]>> & { safety_snapshot?: string; head_was?: string }) =>
  ({ restored: [], deleted: [], refused: [], failed: [], ...o });

function open(routes: Parameters<typeof fakeCli>[0]) {
  const cli = fakeCli(routes);
  const onClose = vi.fn();
  renderWith(<RestoreDialog snapshot={{ id: ID, files: 3 }} onClose={onClose} />, cli);
  return { cli, onClose };
}
const dialog = () => screen.getByRole("dialog", { name: "Restore saved files" });

describe("RestoreDialog", () => {
  it("asks what would come back first, changes nothing, and restores only on confirm", async () => {
    const { cli, onClose } = open({
      [`restore ${ID} --dry-run`]: planned([{ path: "a.txt", action: "restore" }, { path: "new.txt", action: "delete" }]),
      [`restore ${ID}`]: planned([{ path: "a.txt", action: "restore" }, { path: "new.txt", action: "delete" }], outcome({ restored: ["a.txt"], deleted: ["new.txt"] })),
    });
    // Until the dry run answers there is nothing to confirm.
    expect(within(dialog()).queryByRole("button", { name: /^Restore \d/ })).toBeNull();
    await within(dialog()).findByRole("list", { name: "Put back" });
    expect(cli.calls.map((c) => c.args)).toEqual([["restore", ID, "--dry-run"]]);
    expect(within(within(dialog()).getByRole("list", { name: "Put back" })).getByText("a.txt")).toBeTruthy();
    expect(within(within(dialog()).getByRole("list", { name: "Removed" })).getByText("new.txt")).toBeTruthy();

    fireEvent.click(within(dialog()).getByRole("button", { name: "Restore 2 files" }));
    await waitFor(() => expect(within(dialog()).getByText("Put back 1 file, removed 1 file.")).toBeTruthy());
    expect(cli.calls.map((c) => c.args)).toEqual([["restore", ID, "--dry-run"], ["restore", ID]]);
    fireEvent.click(within(dialog()).getByRole("button", { name: "Done" }));
    expect(onClose).toHaveBeenCalled();
  });

  it("shows a conflict with newer work and a staged removal, and Cancel writes nothing", async () => {
    const plan = [{ path: "a.txt", action: "restore" }, { path: "b.txt", action: "conflict", reason: "changed_after_command" }];
    const routes = { [`restore ${ID} --dry-run`]: { lines: [doc({ snapshot: SNAPSHOT, dry_run: true, plan, conflicts_digest: DIGEST, staged_removals: ["a.txt"] })] } };
    const { cli, onClose } = open(routes);
    expect(within(await within(dialog()).findByRole("list", { name: "Changed since" })).getByText("b.txt")).toBeTruthy();
    expect(within(within(dialog()).getByRole("list", { name: "Staged removals" })).getByText("a.txt")).toBeTruthy();
    expect(within(dialog()).getByText(/It doesn’t change anything in Git/)).toBeTruthy();
    fireEvent.click(within(dialog()).getByRole("button", { name: "Cancel" }));
    expect(onClose).toHaveBeenCalledOnce();
    expect(cli.calls.map((c) => c.args)).toEqual([["restore", ID, "--dry-run"]]);
  });

  it("never overwrites a changed file unless the developer ticks the box, and then saves it first", async () => {
    const plan = [{ path: "a.txt", action: "restore" }, { path: "b.txt", action: "conflict" }];
    const { cli } = open({
      [`restore ${ID} --dry-run`]: planned(plan),
      [`restore ${ID}`]: planned(plan, outcome({ restored: ["a.txt"], refused: ["b.txt"] })),
      [OVERWRITE]: planned(plan, outcome({ restored: ["a.txt", "b.txt"], safety_snapshot: "9d8c7b6a5f40" })),
    });
    await within(dialog()).findByRole("list", { name: "Changed since" });
    const box = within(dialog()).getByRole("checkbox", { name: "Also replace the files changed since" });
    expect(box.getAttribute("aria-checked")).toBe("false");
    // As it opens, only the file nothing else touched is counted.
    expect(within(dialog()).getByRole("button", { name: "Restore 1 file" })).toBeTruthy();

    // Left unticked: the conflict is refused, and the answer says so.
    fireEvent.click(within(dialog()).getByRole("button", { name: "Restore 1 file" }));
    await within(dialog()).findByText("1 file changed since the command and was left alone.");
    expect(cli.calls.at(-1)!.args).toEqual(["restore", ID]);
  });

  it("replaces a changed file only when it is chosen, and says it can be undone from the timeline", async () => {
    const plan = [{ path: "a.txt", action: "restore" }, { path: "b.txt", action: "conflict" }];
    const { cli } = open({
      [`restore ${ID} --dry-run`]: planned(plan),
      [OVERWRITE]: planned(plan, outcome({ restored: ["a.txt", "b.txt"], safety_snapshot: "9d8c7b6a5f40" })),
    });
    await within(dialog()).findByRole("list", { name: "Changed since" });
    fireEvent.click(within(dialog()).getByRole("checkbox", { name: "Also replace the files changed since" }));
    fireEvent.click(within(dialog()).getByRole("button", { name: "Restore 2 files" }));
    await within(dialog()).findByText("Put back 2 files.");
    // It replaces only the changed files it showed: the digest the dry run reported goes with it.
    expect(cli.calls.at(-1)!.args).toEqual(["restore", ID, "--overwrite-changed", "--conflicts-digest", DIGEST]);
    expect(dialog().querySelector('[data-slot="restore-safety"]')!.textContent).toBe("Catalyst saved the files you replaced, so you can undo this from the timeline.");
  });

  it("offers nothing to confirm when only changed files are left and they are not chosen", async () => {
    open({ [`restore ${ID} --dry-run`]: planned([{ path: "b.txt", action: "conflict" }]) });
    await within(dialog()).findByRole("list", { name: "Changed since" });
    expect((within(dialog()).getByRole("button", { name: "Restore 0 files" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("writes nothing and shows the new list when the changed files are not the ones it showed", async () => {
    const plan = [{ path: "a.txt", action: "restore" }, { path: "b.txt", action: "conflict" }];
    const newer = [...plan, { path: "c.txt", action: "conflict" }];
    const { cli } = open({
      [`restore ${ID} --dry-run`]: planned(plan),
      // c.txt turned into a conflict after the preview: the CLI wrote nothing and says what is there now.
      [OVERWRITE]: planned(newer, { ...outcome({}), stale_preview: true }, NEWER_DIGEST),
      [`restore ${ID} --overwrite-changed --conflicts-digest ${NEWER_DIGEST}`]: planned(newer, outcome({ restored: ["a.txt", "b.txt", "c.txt"], safety_snapshot: "9d8c7b6a5f40" }), NEWER_DIGEST),
    });
    await within(dialog()).findByRole("list", { name: "Changed since" });
    fireEvent.click(within(dialog()).getByRole("checkbox", { name: "Also replace the files changed since" }));
    fireEvent.click(within(dialog()).getByRole("button", { name: "Restore 2 files" }));

    // Still open, not finished: the stale answer is a warning and a new list, with the box unticked again.
    await within(dialog()).findByRole("alert");
    expect(within(dialog()).getByText(/not the ones you were shown, so nothing was written/)).toBeTruthy();
    expect(within(within(dialog()).getByRole("list", { name: "Changed since" })).getByText("c.txt")).toBeTruthy();
    expect(within(dialog()).getByRole("checkbox", { name: "Also replace the files changed since" }).getAttribute("aria-checked")).toBe("false");
    expect(within(dialog()).queryByText(/Put back/)).toBeNull();

    // Choosing again sends the digest of the list it shows now.
    fireEvent.click(within(dialog()).getByRole("checkbox", { name: "Also replace the files changed since" }));
    fireEvent.click(within(dialog()).getByRole("button", { name: "Restore 3 files" }));
    await within(dialog()).findByText("Put back 3 files.");
    expect(cli.calls.at(-1)!.args).toEqual(["restore", ID, "--overwrite-changed", "--conflicts-digest", NEWER_DIGEST]);
  });

  it("finishes with 'No files were changed' when nothing was left to restore by the time it ran", async () => {
    const plan = [{ path: "a.txt", action: "restore" }];
    const { onClose } = open({
      [`restore ${ID} --dry-run`]: planned(plan),
      // Someone else put the file back in between: the plan at apply time is empty.
      [`restore ${ID}`]: planned([], outcome({})),
    });
    await within(dialog()).findByRole("list", { name: "Put back" });
    fireEvent.click(within(dialog()).getByRole("button", { name: "Restore 1 file" }));
    await within(dialog()).findByText("No files were changed.");
    expect(within(dialog()).queryByRole("button", { name: /^Restore/ })).toBeNull();
    fireEvent.keyDown(dialog(), { key: "Escape" });
    expect(onClose).toHaveBeenCalledOnce();
    fireEvent.click(within(dialog()).getByRole("button", { name: "Done" }));
    expect(onClose).toHaveBeenCalled();
  });

  it("says where the branch was when the files were saved, only when HEAD moved", async () => {
    const plan = [{ path: "a.txt", action: "restore" }];
    const HEAD = "0123456789abcdef0123456789abcdef01234567";
    open({
      [`restore ${ID} --dry-run`]: planned(plan),
      [`restore ${ID}`]: planned([], outcome({ restored: ["a.txt"], head_was: HEAD })),
    });
    await within(dialog()).findByRole("list", { name: "Put back" });
    fireEvent.click(within(dialog()).getByRole("button", { name: "Restore 1 file" }));
    const note = await within(dialog()).findByText(/The branch was at/);
    expect(note.textContent).toContain("0123456789ab");
    expect(note.textContent).not.toContain(HEAD);
    expect(note.textContent).toContain("not the branch");
  });

  it("shows no branch note when HEAD did not move", async () => {
    const plan = [{ path: "a.txt", action: "restore" }];
    open({
      [`restore ${ID} --dry-run`]: planned(plan),
      [`restore ${ID}`]: planned([], outcome({ restored: ["a.txt"] })),
    });
    await within(dialog()).findByRole("list", { name: "Put back" });
    fireEvent.click(within(dialog()).getByRole("button", { name: "Restore 1 file" }));
    await within(dialog()).findByText("Put back 1 file.");
    expect(within(dialog()).queryByText(/The branch was at/)).toBeNull();
  });

  it("keeps a file the command's own result was not recorded for apart from one edited since, and says what is true of each", async () => {
    const plan = [
      { path: "a.txt", action: "restore", reason: "left_by_command" },
      { path: "edited.txt", action: "conflict", reason: "changed_after_command" },
      { path: "unknown.txt", action: "conflict", reason: "unverified" },
    ];
    open({
      [`restore ${ID} --dry-run`]: planned(plan),
      [`restore ${ID}`]: planned(plan, outcome({ restored: ["a.txt"], refused: ["edited.txt", "unknown.txt"] })),
    });
    await within(dialog()).findByRole("list", { name: "Put back" });
    expect(within(dialog()).getByRole("heading", { name: "Changed since the command (1)" })).toBeTruthy();
    expect(within(dialog()).getByRole("heading", { name: "Differ from what the command left (1)" })).toBeTruthy();
    expect(within(dialog()).getByRole("list", { name: "Changed since" }).textContent).toBe("edited.txt");
    expect(within(dialog()).getByRole("list", { name: "Differ from what the command left" }).textContent).toBe("unknown.txt");
    fireEvent.click(within(dialog()).getByRole("button", { name: "Restore 1 file" }));
    await within(dialog()).findByText(/2 files were left alone: 1 changed since the command, 1 differ from what it left/);
  });

  it("names a removal git still has staged, and how to unstage it, before and after the restore", async () => {
    const plan = [{ path: "gone.txt", action: "restore", reason: "left_by_command" }];
    const staged = { staged_removals: ["gone.txt"] };
    const withStaged = (result?: Record<string, unknown>) => ({ lines: [doc({
      snapshot: SNAPSHOT, dry_run: result === undefined, plan, ...staged, ...(result ? { result } : {}),
    })] });
    open({
      [`restore ${ID} --dry-run`]: withStaged(),
      [`restore ${ID}`]: withStaged(outcome({ restored: ["gone.txt"] })),
    });
    await within(dialog()).findByRole("list", { name: "Put back" });
    expect(within(dialog()).getByRole("list", { name: "Staged removals" }).textContent).toBe("gone.txt");
    expect(within(dialog()).getByText(/marked for deletion/).textContent).toContain("git restore --staged");
    fireEvent.click(within(dialog()).getByRole("button", { name: "Restore 1 file" }));
    await within(dialog()).findByText("Put back 1 file.");
    expect(within(dialog()).getByRole("list", { name: "Staged removals" }).textContent).toBe("gone.txt");
  });

  it("finishes even when the CLI answers an empty plan without a result", async () => {
    const plan = [{ path: "a.txt", action: "restore" }];
    open({
      [`restore ${ID} --dry-run`]: planned(plan),
      [`restore ${ID}`]: { lines: [doc({ snapshot: SNAPSHOT, dry_run: false, plan: [] })] },
    });
    await within(dialog()).findByRole("list", { name: "Put back" });
    fireEvent.click(within(dialog()).getByRole("button", { name: "Restore 1 file" }));
    await within(dialog()).findByText("No files were changed.");
    expect(within(dialog()).getByRole("button", { name: "Done" })).toBeTruthy();
  });

  it("says only what is true about a removed file: it was not in the work tree when it was saved", async () => {
    open({ [`restore ${ID} --dry-run`]: planned([{ path: "new.txt", action: "delete" }]) });
    await within(dialog()).findByRole("list", { name: "Removed" });
    expect(within(dialog()).getByText(/didn’t exist when Catalyst saved a copy/)).toBeTruthy();
    expect(within(dialog()).queryByText(/did not exist/)).toBeNull();
  });

  it("says so when every file already matches, with nothing to confirm", async () => {
    const { onClose } = open({ [`restore ${ID} --dry-run`]: planned([]) });
    await within(dialog()).findByText(/Nothing to restore/);
    fireEvent.keyDown(dialog(), { key: "Escape" });
    expect(onClose).toHaveBeenCalledOnce();
    expect(within(dialog()).queryByRole("button", { name: /^Restore/ })).toBeNull();
  });

  it("lists files that could not be written", async () => {
    const plan = [{ path: "a.txt", action: "restore" }];
    open({
      [`restore ${ID} --dry-run`]: planned(plan),
      [`restore ${ID}`]: planned(plan, outcome({ failed: ["a.txt"] })),
    });
    await within(dialog()).findByRole("list", { name: "Put back" });
    fireEvent.click(within(dialog()).getByRole("button", { name: "Restore 1 file" }));
    await within(dialog()).findByText("1 file could not be written");
    expect(within(within(dialog()).getByRole("list", { name: "Not written" })).getByText("a.txt")).toBeTruthy();
  });

  it("shows the CLI's refusal, and can still be closed", async () => {
    const { onClose } = open({ [`restore ${ID} --dry-run`]: fail("cli_failed", "no snapshot starts with 3fa9") });
    await within(dialog()).findByText(/no snapshot starts with 3fa9/);
    fireEvent.click(within(dialog()).getByRole("button", { name: "Cancel" }));
    expect(onClose).toHaveBeenCalled();
  });

  it("restores every work tree a call saved: each Restore Files button opens the dialog for its own snapshot", async () => {
    const OTHER = "9d8c7b6a5e4f";
    const call = action(1, "2026-11-18T16:01:00Z", "Bash", '{"command":"git -C a reset --hard && git -C b reset --hard"}', "snapshotted",
      { snapshot: { id: ID, files: 3 }, more_snapshots: [{ id: OTHER, files: 5 }] });
    const cli = fakeCli({
      [`restore ${ID} --dry-run`]: planned([{ path: "a.txt", action: "restore" }]),
      [`restore ${OTHER} --dry-run`]: planned([{ path: "b.txt", action: "restore" }]),
    });
    renderWith(<SessionActivityList document={listDoc([turn([call], {})], [call])} agent={agentOf("claude-code")} projectRoot="/repo" filter={null} selected={null} onSelect={vi.fn()} />, cli);
    fireEvent.click(screen.getAllByRole("button", { name: /Snapshot/ })[0]!);
    fireEvent.click(screen.getByRole("button", { name: "Restore files… (2 of 2)" }));
    const second = await screen.findByRole("dialog", { name: "Restore saved files (2 of 2)" });
    await within(second).findByText("b.txt");
    fireEvent.click(within(second).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    fireEvent.click(screen.getByRole("button", { name: "Restore files… (1 of 2)" }));
    const first = await screen.findByRole("dialog", { name: "Restore saved files (1 of 2)" });
    await within(first).findByText("a.txt");
    expect(cli.calls.map((c) => c.args)).toEqual([["restore", OTHER, "--dry-run"], ["restore", ID, "--dry-run"]]);
  });

  it("opens from a snapshotted row in the log and runs nothing until it is opened", async () => {
    const call = action(1, "2026-11-18T16:01:00Z", "Bash", '{"command":"git checkout -- ."}', "snapshotted", { snapshot: { id: ID, files: 3 } });
    const cli = fakeCli({ [`restore ${ID} --dry-run`]: planned([{ path: "a.txt", action: "restore" }]) });
    renderWith(<SessionActivityList document={listDoc([turn([call], {})], [call])} agent={agentOf("claude-code")} projectRoot="/repo" filter={null} selected={null} onSelect={vi.fn()} />, cli);
    fireEvent.click(screen.getAllByRole("button", { name: /Snapshot/ })[0]!);
    expect(cli.calls).toEqual([]);
    fireEvent.click(screen.getByRole("button", { name: "Restore files…" }));
    await within(dialog()).findByRole("list", { name: "Put back" });
    expect(cli.calls.map((c) => c.args)).toEqual([["restore", ID, "--dry-run"]]);
    fireEvent.click(within(dialog()).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });
});
