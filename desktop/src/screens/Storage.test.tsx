// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import type { StorageStatusDoc } from "../cli/storage-types";
import { fakeCli, renderWith } from "../testing/harness";
import Storage from "./Storage";

const fixture = (name: string) => readFileSync(join(__dirname, "../cli/__fixtures__", `storage__${name}.json.golden`), "utf8").trim();
const status = JSON.parse(fixture("status")) as StorageStatusDoc;
const reply = (body: unknown) => ({ lines: [JSON.stringify(body)] });
const [agentOut, scratch] = status.trash as [StorageStatusDoc["trash"][number], StorageStatusDoc["trash"][number]];
const emptyStatus = { ...status, trash: [], trash_bytes: 0 };
const KEEP = "Keep trashed items for";

function pick(label: string, option: string) {
  fireEvent.pointerDown(screen.getByRole("combobox", { name: label }), { button: 0, ctrlKey: false, pointerType: "mouse" });
  fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: option }));
}

describe("Storage", () => {
  it("shows the trash as rows, each with what it is and Restore, kept for the configured time", async () => {
    renderWith(<Storage embedded />, fakeCli({ "storage status": { lines: [fixture("status")] } }));
    const trash = await screen.findByRole("region", { name: "Trash" });
    expect(trash.textContent).toContain("Kept for seven days");
    expect(within(trash).getByText(agentOut.original_path)).toBeTruthy();
    expect(within(trash).getByText(scratch.original_path)).toBeTruthy();
    expect(trash.textContent).toContain("Made by a command");
    expect(trash.textContent).toContain("This chat’s temporary folder");
    expect(within(trash).getAllByRole("button", { name: /^Restore / })).toHaveLength(2);
    // Shown as a Settings tab: no window or tabs of its own.
    expect(screen.queryByRole("tablist")).toBeNull();
  });

  it("keeps unverified files available for recovery", async () => {
    renderWith(<Storage embedded />, fakeCli({ "storage status": reply({ ...status, trash: [{ ...agentOut, restore_only: true }] }) }));
    expect(await screen.findByText(/Kept so you can restore it/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Remove permanently/ })).toBeNull();
    expect(screen.getByRole("button", { name: `Restore ${agentOut.original_path}` })).toBeTruthy();
  });

  const selection = { schema_version: 1, action: "restore", key: agentOut.id, token: "1".repeat(64), paths: [agentOut.original_path], excluded: [scratch.original_path], bytes: agentOut.bytes };
  it.each(["restore", "empty"])("previews %s for one item only, supports cancellation and applies once", async action => {
    const preview = { ...selection, action };
    const key = `storage preview ${action} ${agentOut.id}`;
    const apply = `storage apply ${action} ${agentOut.id} ${preview.token}`;
    const cli = fakeCli({
      "storage status": [reply(status), reply({ ...status, trash: [scratch], trash_bytes: scratch.bytes })],
      [key]: reply(preview), [apply]: reply(preview),
    });
    const release = cli.hold(key);
    renderWith(<Storage embedded />, cli);
    const button = await screen.findByRole("button", { name: (action === "restore" ? "Restore " : "Remove permanently ") + agentOut.original_path });
    fireEvent.click(button);
    expect(button.hasAttribute("disabled")).toBe(true);
    release();
    const dialog = await screen.findByRole("alertdialog");
    expect(dialog.textContent).toContain(scratch.original_path);
    expect(dialog.textContent).toContain(agentOut.original_path);
    if (action === "empty") expect(dialog.textContent).toContain("can’t restore");
    const cancel = within(dialog).getByRole("button", { name: "Cancel" });
    await waitFor(() => expect(document.activeElement).toBe(cancel));
    fireEvent.click(cancel);
    expect(cli.calls.some(c => c.args[1] === "apply")).toBe(false);
    fireEvent.click(button);
    fireEvent.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: action === "restore" ? "Restore" : "Delete permanently" }));
    await waitFor(() => expect(screen.queryByText(agentOut.original_path)).toBeNull());
    expect(cli.calls.filter(c => c.args.join(" ") === apply)).toHaveLength(1);
  });

  it("reports a stale preview and requires a new review", async () => {
    const cli = fakeCli({
      "storage status": reply(status),
      [`storage preview restore ${agentOut.id}`]: reply(selection),
      [`storage apply restore ${agentOut.id} ${selection.token}`]: { lines: [], code: 1, stderr: "Preview expired" },
    });
    renderWith(<Storage embedded />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Restore " + agentOut.original_path }));
    fireEvent.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Restore" }));
    expect(await screen.findByText(/Preview expired/)).toBeTruthy();
    expect(screen.queryByRole("alertdialog")).toBeNull();
  });

  it("shows old engines read-only", async () => {
    renderWith(<Storage embedded />, fakeCli({ "storage status": reply({ ...status, inventory_version: undefined }) }));
    expect(await screen.findByText("Read-only storage")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /^Restore / })).toBeNull();
  });

  it("marks partial results and unknown ownership, leaving recovery available", async () => {
    renderWith(<Storage embedded />, fakeCli({ "storage status": reply({ ...status, incomplete: true, unknown_count: 1, unknown_bytes: 42, protected_bytes: 20, failed_bytes: 3 }) }));
    expect(await screen.findByText("Partial storage estimate")).toBeTruthy();
    expect(screen.getByText(/Owner unknown/).textContent).toContain("42 bytes");
    expect(screen.getByText(/Protected 20 bytes/).textContent).toContain("Failed 3 bytes");
    expect(screen.queryByRole("button", { name: /Remove permanently/ })).toBeNull();
    expect(screen.getByRole("button", { name: "Restore " + agentOut.original_path })).toBeTruthy();
  });

  it("asks before keeping the trash for less time, and saves a longer time at once", async () => {
    const cli = fakeCli({
      "storage status": { lines: [fixture("status")] },
      "storage config --retention-days 14": { lines: [fixture("config")] },
      "storage config --retention-days 3": reply({ schema_version: 1, cleanup: true, retention_days: 3, session_tmpdir: true }),
    });
    renderWith(<Storage embedded />, cli);
    await screen.findByRole("region", { name: "Trash" });
    await screen.findByRole("region", { name: "Cleanup" });
    expect(screen.getByRole("combobox", { name: KEEP }).textContent).toBe("1 week");
    pick(KEEP, "2 weeks");
    await waitFor(() => expect(cli.calls.map((c) => c.args.join(" "))).toContain("storage config --retention-days 14"));
    pick(KEEP, "3 days");
    const dialog = await screen.findByRole("alertdialog", { name: "Keep trashed items for less time?" });
    expect(cli.calls.map((c) => c.args.join(" "))).not.toContain("storage config --retention-days 3");
    fireEvent.click(within(dialog).getByRole("button", { name: "Change" }));
    await waitFor(() => expect(cli.calls.map((c) => c.args.join(" "))).toContain("storage config --retention-days 3"));
  });

  it("coalesces budget warnings, and changes only the chosen warning", async () => {
    const cli = fakeCli({
      "storage status": reply({ ...status, warnings: ["critical", "critical", "disk"] }),
      "storage config --session-gib 10": reply({ schema_version: 1, ...status.config, session_gib: 10 }),
    });
    renderWith(<Storage embedded />, cli);
    expect(await screen.findAllByText("Review storage")).toHaveLength(1);
    pick("Per chat", "10 GB");
    await waitFor(() => expect(cli.calls.filter(c => c.args[1] === "config").map(c => c.args.join(" "))).toEqual(["storage config --session-gib 10"]));
  });

  it("offers retry only for owned operations and reports collection failure", async () => {
    const current = JSON.parse(fixture("status-open")) as StorageStatusDoc;
    const session = current.sessions[0]!;
    const operation = { id: agentOut.id, state: "retry", reason: "Move failed", bytes: 4, updated_at: session.last_seen };
    const cli = fakeCli({ "storage status": reply({ ...current, sessions: [
      { ...session, activity: "quiet", operations: [operation] },
      { ...session, key: "b".repeat(12), reviewable: false, operations: [{ ...operation, state: "closed" }] },
    ] }) });
    renderWith(<Storage embedded />, cli);
    await screen.findByText("Trash is empty. Temporary files Catalyst tidies up appear here.");
    expect(screen.getByText("No recent activity")).toBeTruthy();
    expect(screen.getAllByText(/Move failed/)).toHaveLength(2);
    expect(screen.getByRole("button", { name: "Retry…" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Move temporary files to trash…" })).toBeNull();
    expect(screen.getAllByRole("button", { name: "Mark chat finished…" })).toHaveLength(1);
    expect(cli.calls).toHaveLength(1);
  });

  it("turns cleanup off and on, and says what off means", async () => {
    const off = { ...status, config: { ...status.config, cleanup: false } };
    const cli = fakeCli({
      "storage status": [{ lines: [fixture("status")] }, reply(off), reply(status)],
      "storage config --cleanup off": reply({ schema_version: 1, ...off.config }),
      "storage config --cleanup on": reply({ schema_version: 1, ...status.config }),
    });
    renderWith(<Storage embedded />, cli);
    await screen.findByRole("region", { name: "Trash" });
    fireEvent.click(await screen.findByRole("switch", { name: "Clean up after agents" }));
    expect(await screen.findByText("Cleanup is off")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Turn on" }));
    await waitFor(() => expect(screen.queryByText("Cleanup is off")).toBeNull());
    expect(cli.calls.map((c) => c.args.join(" "))).toEqual(expect.arrayContaining(["storage config --cleanup off", "storage config --cleanup on"]));
  });

  it("distinguishes activity from ownership and protects unverified files", async () => {
    renderWith(<Storage embedded />, fakeCli({ "storage status": { lines: [fixture("status-open")] } }));
    expect(await screen.findByText("Trash is empty. Temporary files Catalyst tidies up appear here.")).toBeTruthy();
    const live = await screen.findByRole("region", { name: "Still on this disk" });
    expect(live.textContent).toContain("Scratch folder · 7 bytes");
    expect(live.textContent).toContain("kept in place");
  });

  it("keeps a long trash in its own scrolling list, newest first", async () => {
    const items = Array.from({ length: 12 }, (_, i) => ({ ...agentOut, id: `20261207T100010Z-000000${String(i).padStart(2, "0")}`, original_path: `/tmp/s/file-${i}`, trashed_at: `2026-12-${String(i + 1).padStart(2, "0")}T10:00:00Z` }));
    renderWith(<Storage embedded />, fakeCli({ "storage status": reply({ ...status, trash: items, trash_bytes: 1 }) }));
    const trash = await screen.findByRole("region", { name: "Trash" });
    const list = within(trash).getByRole("group", { name: "Trashed items" });
    const restores = within(list).getAllByRole("button", { name: /^Restore / });
    expect(restores).toHaveLength(12);
    expect(restores[0]!.getAttribute("aria-label")).toBe("Restore /tmp/s/file-11");
  });

  it("says when cleanup can't run on this system", async () => {
    renderWith(<Storage embedded />, fakeCli({ "storage status": reply({ ...emptyStatus, supported: false }) }));
    expect(await screen.findByText("Storage cleanup isn’t available here")).toBeTruthy();
    expect((screen.getByRole("switch", { name: "Clean up after agents" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("shows a retry when the status can't be read", async () => {
    renderWith(<Storage embedded />, fakeCli({ "storage status": { lines: [], code: 1, stderr: "storage: permission denied" } }));
    expect(await screen.findByText("Storage is unavailable")).toBeTruthy();
    expect(screen.getByText("Catalyst couldn’t read this right now. Try again.")).toBeTruthy();
    expect(screen.queryByText(/permission denied/)).toBeNull();
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
  });
});
