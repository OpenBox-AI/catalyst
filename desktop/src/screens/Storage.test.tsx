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

const openTab = (name: string) => fireEvent.click(screen.getByRole("tab", { name }));

function pick(label: string, option: string) {
  fireEvent.pointerDown(screen.getByRole("combobox", { name: label }), { button: 0, ctrlKey: false, pointerType: "mouse" });
  fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: option }));
}

describe("Storage", () => {
  it("shows the trash grouped by the session that left it, with what each item is", async () => {
    renderWith(<Storage />, fakeCli({ "storage status": { lines: [fixture("status")] } }));
    const trash = await screen.findByRole("region", { name: "Trash" });
    const session = within(trash).getByRole("region", { name: /^Codex session ended/ });
    expect(within(session).getByText(agentOut.original_path)).toBeTruthy();
    expect(within(session).getByText(scratch.original_path)).toBeTruthy();
    expect(session.textContent).toContain("Made by a shell command");
    expect(session.textContent).toContain("The session's scratch folder");
    expect(within(session).getByRole("button", { name: "Restore All" })).toBeTruthy();
    expect(screen.getByText("In the Trash").parentElement!.textContent).toContain("7 bytes");
    expect(screen.getByText("In the Trash").parentElement!.textContent).toContain("2 items");
  });

  it("keeps unverified files available for recovery", async () => {
    renderWith(<Storage />, fakeCli({ "storage status": reply({ ...status, trash: [{ ...agentOut, restore_only: true }] }) }));
    expect(await screen.findByText(/Kept for recovery/)).toBeTruthy();
    expect((screen.getByRole("button", { name: "Empty Trash…" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByRole("button", { name: `Restore ${agentOut.original_path}` })).toBeTruthy();
  });

  it("restores one item by its id, then reads the status again", async () => {
    const cli = fakeCli({
      "storage status": [{ lines: [fixture("status")] }, reply({ ...status, trash: [scratch], trash_bytes: scratch.bytes })],
      [`storage restore ${agentOut.id}`]: reply({ schema_version: 1, restored: [agentOut], failed: [] }),
    });
    renderWith(<Storage />, cli);
    fireEvent.click(await screen.findByRole("button", { name: `Restore ${agentOut.original_path}` }));
    expect(await screen.findByText(`Restored ${agentOut.original_path}.`)).toBeTruthy();
    await waitFor(() => expect(screen.queryByText(agentOut.original_path)).toBeNull());
    expect(cli.calls.map((c) => c.args.join(" "))).toContain(`storage restore ${agentOut.id}`);
  });

  it("restores a whole session with its key", async () => {
    const cli = fakeCli({
      "storage status": [{ lines: [fixture("status")] }, reply(emptyStatus)],
      [`storage restore --session ${agentOut.session_key}`]: reply({ schema_version: 1, restored: [agentOut, scratch], failed: [] }),
    });
    renderWith(<Storage />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Restore All" }));
    expect(await screen.findByText("Restored 2 items.")).toBeTruthy();
  });

  it("says why a restore failed, from what the CLI wrote", async () => {
    const cli = fakeCli({
      "storage status": { lines: [fixture("status")] },
      [`storage restore ${agentOut.id}`]: { lines: [JSON.stringify({ schema_version: 1, restored: [], failed: [{ id: agentOut.id, error: "something is already there" }] })], code: 1, stderr: `not restored ${agentOut.id}: something is already there` },
    });
    renderWith(<Storage />, cli);
    fireEvent.click(await screen.findByRole("button", { name: `Restore ${agentOut.original_path}` }));
    expect(await screen.findByText(/something is already there/)).toBeTruthy();
  });

  it("empties the trash only after it is confirmed, and never on Cancel", async () => {
    const cli = fakeCli({
      "storage status": [{ lines: [fixture("status")] }, reply(emptyStatus)],
      "storage empty --all": { lines: [fixture("empty")] },
    });
    renderWith(<Storage />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Empty Trash…" }));
    const dialog = await screen.findByRole("alertdialog", { name: "Empty the Trash?" });
    expect(dialog.textContent).toContain("can't be restored");
    fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
    expect(cli.calls.some((c) => c.args[1] === "empty")).toBe(false);
    fireEvent.click(screen.getByRole("button", { name: "Empty Trash…" }));
    fireEvent.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Empty Trash" }));
    expect(await screen.findByText("Removed 1 item, 7 bytes.")).toBeTruthy();
    expect(await screen.findByText("The trash is empty")).toBeTruthy();
    expect((screen.getByRole("button", { name: "Empty Trash…" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("asks before keeping the trash for less time, and saves a longer time at once", async () => {
    const cli = fakeCli({
      "storage status": { lines: [fixture("status")] },
      "storage config --retention-days 14": { lines: [fixture("config")] },
      "storage config --retention-days 3": reply({ schema_version: 1, cleanup: true, retention_days: 3, session_tmpdir: true }),
    });
    renderWith(<Storage />, cli);
    await screen.findByRole("region", { name: "Trash" });
    openTab("Settings");
    await screen.findByRole("region", { name: "Cleanup" });
    expect(screen.getByRole("combobox", { name: KEEP }).textContent).toBe("1 Week");
    pick(KEEP, "2 Weeks");
    await waitFor(() => expect(cli.calls.map((c) => c.args.join(" "))).toContain("storage config --retention-days 14"));
    pick(KEEP, "3 Days");
    const dialog = await screen.findByRole("alertdialog", { name: "Keep Trashed Items for Less Time?" });
    expect(cli.calls.map((c) => c.args.join(" "))).not.toContain("storage config --retention-days 3");
    fireEvent.click(within(dialog).getByRole("button", { name: "Change" }));
    await waitFor(() => expect(cli.calls.map((c) => c.args.join(" "))).toContain("storage config --retention-days 3"));
  });

  it("turns cleanup off and on, and says what off means", async () => {
    const off = { ...status, config: { ...status.config, cleanup: false } };
    const cli = fakeCli({
      "storage status": [{ lines: [fixture("status")] }, reply(off), reply(status)],
      "storage config --cleanup off": reply({ schema_version: 1, ...off.config }),
      "storage config --cleanup on": reply({ schema_version: 1, ...status.config }),
    });
    renderWith(<Storage />, cli);
    await screen.findByRole("region", { name: "Trash" });
    openTab("Settings");
    fireEvent.click(await screen.findByRole("switch", { name: "Clean up after agents" }));
    expect(await screen.findByText("Cleanup is off")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Turn On" }));
    await waitFor(() => expect(screen.queryByText("Cleanup is off")).toBeNull());
    expect(cli.calls.map((c) => c.args.join(" "))).toEqual(expect.arrayContaining(["storage config --cleanup off", "storage config --cleanup on"]));
  });

  it("lists what running sessions still hold, and which of it will move", async () => {
    renderWith(<Storage />, fakeCli({ "storage status": { lines: [fixture("status-open")] } }));
    expect(await screen.findByText("The trash is empty")).toBeTruthy();
    openTab("On Disk");
    const live = await screen.findByRole("region", { name: "Still on this disk" });
    expect(live.textContent).toContain("Running");
    expect(live.textContent).toContain("Scratch folder: 7 bytes");
    expect(live.textContent).toContain("moves to the trash when the session ends");
  });

  it("keeps a long trash in its own scrolling list: newest sessions open, the rest closed, largest items first", async () => {
    const sessions = Array.from({ length: 5 }, (_, s) => Array.from({ length: 8 }, (_, i) => ({
      ...agentOut,
      id: `20261207T100010Z-000000${s}${i}`,
      session_key: `4acd0c4d77${s}0`,
      original_path: `/tmp/s${s}/file-${i}`,
      bytes: 10 * (i + 1),
      trashed_at: `2026-12-0${s + 1}T10:00:00Z`,
    }))).flat();
    renderWith(<Storage />, fakeCli({ "storage status": reply({ ...status, trash: sessions, trash_bytes: 1 }) }));
    const trash = await screen.findByRole("region", { name: "Trash" });
    const list = within(trash).getByRole("group", { name: "Trashed items by session" });
    const groups = within(list).getAllByRole("region");
    expect(groups).toHaveLength(5);
    // The newest session is first and open, its largest item on top and five of its eight shown.
    expect(within(groups[0]!).getByText("/tmp/s4/file-7")).toBeTruthy();
    expect(within(groups[0]!).queryByText("/tmp/s4/file-0")).toBeNull();
    expect(within(groups[0]!).getByText("8 items · 360 bytes")).toBeTruthy();
    fireEvent.click(within(groups[0]!).getByRole("button", { name: "Show all 8" }));
    expect(within(groups[0]!).getByText("/tmp/s4/file-0")).toBeTruthy();
    // Older sessions start closed, Restore All still reachable on their summary line.
    expect(within(groups[4]!).queryByText("/tmp/s0/file-7")).toBeNull();
    expect(within(groups[4]!).getByRole("button", { name: "Restore All" })).toBeTruthy();
    fireEvent.click(within(groups[4]!).getByRole("button", { name: /Codex session/ }));
    expect(await within(groups[4]!).findByText("/tmp/s0/file-7")).toBeTruthy();
  });

  it("says when cleanup can't run on this system", async () => {
    renderWith(<Storage />, fakeCli({ "storage status": reply({ ...emptyStatus, supported: false }) }));
    expect(await screen.findByText("Storage cleanup isn't available here")).toBeTruthy();
    openTab("Settings");
    expect((screen.getByRole("switch", { name: "Clean up after agents" }) as HTMLButtonElement).disabled).toBe(true);
  });

  it("shows a retry when the status can't be read", async () => {
    renderWith(<Storage />, fakeCli({ "storage status": { lines: [], code: 1, stderr: "storage: permission denied" } }));
    expect(await screen.findByText("Storage is unavailable")).toBeTruthy();
  });
});
