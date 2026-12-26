// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import type { BackupPreview, BackupTransfer, ProtectionLifecycleBridge, ProtectionLifecycleState } from "../platform/types";
import { fakeCli, fakePlatform, renderWith } from "../testing/harness";
import { BackupButton } from "./BackupData";

const preview = {
  handle: "native-only-handle",
  populated: true,
  createdAt: "2026-11-01T00:00:00Z",
  sourceVersion: "1.2.3",
  retentionDays: 60,
  destinationRetentionDays: 90,
  entries: 5,
  sessions: 2,
};

function start(action: "import" | "export", overrides: Partial<BackupTransfer> = {}, lifecycle?: ProtectionLifecycleBridge, canPauseProtection = !!lifecycle) {
  const cli = fakeCli({});
  const transfer = {
    status: vi.fn(),
    recover: vi.fn(),
    choose: vi.fn().mockResolvedValue("selected"),
    export: vi.fn().mockResolvedValue("saved"),
    preview: vi.fn().mockResolvedValue(preview),
    apply: vi.fn().mockResolvedValue({ status: "restored" }),
    cancel: vi.fn().mockResolvedValue(undefined),
    ...overrides,
  };
  const onRestored = vi.fn();
  renderWith(<BackupButton action={action} onRestored={onRestored} canPauseProtection={canPauseProtection} />, cli, fakePlatform(cli, { backupTransfer: transfer, protectionLifecycle: lifecycle }));
  fireEvent.click(screen.getByRole("button", { name: action === "import" ? "Restore backup" : "Export backup" }));
  return { transfer, onRestored, dialog: screen.getByRole("dialog") };
}

it("clears the backup passphrase before requesting the encrypted ZIP", async () => {
  const { transfer, dialog } = start("export");
  const passphrase = within(dialog).getByLabelText<HTMLInputElement>("Recovery passphrase");
  const confirmation = within(dialog).getByLabelText<HTMLInputElement>("Confirm passphrase");
  fireEvent.change(passphrase, { target: { value: "backup fixture" } });
  fireEvent.change(confirmation, { target: { value: "backup fixture" } });
  fireEvent.click(within(dialog).getByRole("button", { name: "Save backup…" }));
  expect(passphrase.value).toBe("");
  expect(confirmation.value).toBe("");
  expect(transfer.export).toHaveBeenCalledExactlyOnceWith("backup fixture", "system");
  expect(await within(dialog).findByRole("button", { name: "Done" })).toBeTruthy();
});

it("explains snapshot coverage with no repository picker or coding pause", async () => {
  const { dialog } = start("export", { export: vi.fn().mockRejectedValue("busy") });
  expect(within(dialog).getByText(/Save your chat history, costs, personal rules and settings in one encrypted file/)).toBeTruthy();
  expect(within(dialog).getByText(/You can keep working while it saves/i)).toBeTruthy();
  expect(within(dialog).queryByRole("checkbox")).toBeNull();
  fireEvent.change(within(dialog).getByLabelText("Recovery passphrase"), { target: { value: "backup fixture" } });
  fireEvent.change(within(dialog).getByLabelText("Confirm passphrase"), { target: { value: "backup fixture" } });
  fireEvent.click(within(dialog).getByRole("button", { name: "Save backup…" }));
  expect(await within(dialog).findByText(/Catalyst is busy. Wait a moment/)).toBeTruthy();
  expect(within(dialog).queryByText(/Pause any active coding sessions/)).toBeNull();
});

async function reviewBackup(dialog: HTMLElement, nextAction = "Restore data") {
  fireEvent.click(within(dialog).getByRole("button", { name: "Choose backup…" }));
  const passphrase = await within(dialog).findByLabelText<HTMLInputElement>("Backup passphrase");
  fireEvent.change(passphrase, { target: { value: "import fixture" } });
  fireEvent.click(within(dialog).getByRole("button", { name: "Review backup" }));
  expect(passphrase.value).toBe("");
  return within(dialog).findByRole<HTMLButtonElement>("button", { name: nextAction });
}

it("requires explicit replacement confirmation and restores with only the preview and retention choice", async () => {
  const { transfer, onRestored, dialog } = start("import");
  const apply = await reviewBackup(dialog);
  expect(transfer.preview).toHaveBeenCalledExactlyOnceWith("import fixture");
  expect(apply.disabled).toBe(true);
  expect(within(dialog).queryByLabelText(/passphrase/i)).toBeNull();
  expect(within(dialog).queryByText(/rollback/i)).toBeNull();
  fireEvent.click(apply);
  expect(transfer.apply).not.toHaveBeenCalled();
  fireEvent.click(within(dialog).getByRole("checkbox", { name: /restoring replaces/ }));
  fireEvent.click(apply);
  expect(transfer.apply).toHaveBeenCalledExactlyOnceWith({ handle: preview.handle, keepRetention: true });
  await waitFor(() => expect(onRestored).toHaveBeenCalledOnce());
  expect(screen.queryByRole("dialog")).toBeNull();
});

const active: ProtectionLifecycleState = { phase: "active", eligible: true, busy: false, message: "", reason: "" };
const paused: ProtectionLifecycleState = { ...active, phase: "paused" };

function protectionLifecycle(state = active) {
  let listener: (state: ProtectionLifecycleState) => void = () => undefined;
  const bridge = {
    status: vi.fn().mockResolvedValue(state),
    change: vi.fn().mockResolvedValue(paused),
    subscribe: vi.fn(async (observe: typeof listener) => { listener = observe; return () => undefined; }),
  } satisfies ProtectionLifecycleBridge;
  return { bridge, emit: (next: ProtectionLifecycleState) => act(() => listener(next)) };
}

it("pauses in the review and then requires separate confirmation before replacing data", async () => {
  const { bridge } = protectionLifecycle();
  let finishPause!: (state: ProtectionLifecycleState) => void;
  bridge.change.mockImplementationOnce(() => new Promise((resolve) => { finishPause = resolve; }));
  const { transfer, onRestored, dialog } = start("import", {}, bridge);
  const pause = await reviewBackup(dialog, "Pause Catalyst");
  expect(within(dialog).queryByRole("button", { name: /Restore Data|Replace Data/ })).toBeNull();
  expect(within(dialog).queryByRole("checkbox")).toBeNull();
  fireEvent.click(pause);
  expect(bridge.change).toHaveBeenCalledExactlyOnceWith("pause");
  expect(transfer.apply).not.toHaveBeenCalled();
  expect(await within(dialog).findByText("Pausing Catalyst…")).toBeTruthy();
  expect(pause.disabled).toBe(true);
  await act(async () => finishPause(paused));

  const replace = await within(dialog).findByRole<HTMLButtonElement>("button", { name: "Replace data" });
  expect(replace.disabled).toBe(true);
  expect(transfer.apply).not.toHaveBeenCalled();
  fireEvent.click(within(dialog).getByRole("checkbox", { name: /restoring replaces/ }));
  fireEvent.click(replace);
  await waitFor(() => expect(onRestored).toHaveBeenCalledOnce());
  expect(transfer.preview).toHaveBeenCalledOnce();
  expect(transfer.apply).toHaveBeenCalledExactlyOnceWith({ handle: preview.handle, keepRetention: true });
});

it("returns to Pause Catalyst when the native confirmation is cancelled", async () => {
  const { bridge } = protectionLifecycle();
  bridge.change.mockResolvedValueOnce({ ...active, message: "Pause Catalyst was cancelled." });
  const { transfer, dialog } = start("import", {}, bridge);
  const pause = await reviewBackup(dialog, "Pause Catalyst");
  fireEvent.click(pause);
  await waitFor(() => expect(pause.disabled).toBe(false));
  expect(within(dialog).queryByText("Pause Catalyst was cancelled.")).toBeNull();
  expect(within(dialog).queryByRole("button", { name: "Replace data" })).toBeNull();
  expect(transfer.apply).not.toHaveBeenCalled();
  expect(transfer.preview).toHaveBeenCalledOnce();
});

it("follows changes from the tray without applying or disturbing the preview", async () => {
  const { bridge, emit } = protectionLifecycle(paused);
  const { transfer, dialog } = start("import", {}, bridge);
  expect((await reviewBackup(dialog, "Replace data")).disabled).toBe(true);
  emit({ ...paused, phase: "resuming", busy: true, message: "Resuming Catalyst…" });
  expect(within(dialog).queryByRole("button", { name: "Replace data" })).toBeNull();
  expect(within(dialog).getByText("Resuming Catalyst…")).toBeTruthy();
  emit(active);
  expect(within(dialog).getByRole("button", { name: "Pause Catalyst" })).toBeTruthy();
  expect(transfer.preview).toHaveBeenCalledOnce();
  expect(transfer.apply).not.toHaveBeenCalled();
  expect(bridge.change).not.toHaveBeenCalled();
});

it("keeps the reviewed archive when native protection is transitioning", async () => {
  const { bridge } = protectionLifecycle(paused);
  bridge.status.mockResolvedValueOnce(paused).mockResolvedValueOnce({ ...active, phase: "pausing", message: "Administrator approval did not complete." });
  const apply = vi.fn().mockRejectedValueOnce("protection_transition").mockResolvedValue({ status: "restored" });
  const { transfer, dialog, onRestored } = start("import", { apply }, bridge);
  const replace = await reviewBackup(dialog, "Replace data");
  fireEvent.click(within(dialog).getByRole("checkbox", { name: /restoring replaces/ }));
  fireEvent.click(replace);
  expect(await within(dialog).findByText("Finish pausing or resuming Catalyst, then try again.")).toBeTruthy();
  fireEvent.click(await within(dialog).findByRole("button", { name: "Retry pause" }));
  fireEvent.click(await within(dialog).findByRole("button", { name: "Replace data" }));
  await waitFor(() => expect(onRestored).toHaveBeenCalledOnce());
  expect(transfer.preview).toHaveBeenCalledOnce();
  expect(apply.mock.calls).toEqual(Array(2).fill([{ handle: preview.handle, keepRetention: true }]));
});

it("restores directly when the installed protection cannot be paused", async () => {
  const { bridge } = protectionLifecycle({ ...active, eligible: false });
  const { transfer, dialog } = start("import", {}, bridge);
  const restore = await reviewBackup(dialog);
  fireEvent.click(within(dialog).getByRole("checkbox", { name: /restoring replaces/ }));
  fireEvent.click(restore);
  expect(transfer.apply).toHaveBeenCalledOnce();
  expect(bridge.change).not.toHaveBeenCalled();
});

it("does not require a protection check when the desktop has no configured setup", async () => {
  const { bridge } = protectionLifecycle({ ...active, phase: "checking" });
  const { transfer, dialog } = start("import", { preview: vi.fn().mockResolvedValue({ ...preview, populated: false }) }, bridge, false);
  fireEvent.click(await reviewBackup(dialog));
  expect(transfer.apply).toHaveBeenCalledOnce();
  expect(bridge.status).not.toHaveBeenCalled();
  expect(bridge.change).not.toHaveBeenCalled();
});

it("uses the backup retention window on a clean destination", async () => {
  const { transfer, onRestored, dialog } = start("import", { preview: vi.fn().mockResolvedValue({ ...preview, populated: false }) });
  fireEvent.click(await reviewBackup(dialog));
  await waitFor(() => expect(onRestored).toHaveBeenCalledOnce());
  expect(transfer.apply).toHaveBeenCalledExactlyOnceWith({ handle: preview.handle, keepRetention: false });
});

it("retries a busy restore with the same approved preview", async () => {
  const apply = vi.fn().mockRejectedValueOnce("busy").mockResolvedValue({ status: "restored" });
  const { dialog, transfer, onRestored } = start("import", { apply });
  const restore = await reviewBackup(dialog);
  fireEvent.click(within(dialog).getByRole("checkbox", { name: /restoring replaces/ }));
  fireEvent.click(restore);
  expect(await within(dialog).findByText("Catalyst is busy. Wait a moment and try again.")).toBeTruthy();
  fireEvent.click(restore);
  await waitFor(() => expect(onRestored).toHaveBeenCalledOnce());
  expect(transfer.choose).toHaveBeenCalledOnce();
  expect(apply.mock.calls).toEqual([
    [{ handle: preview.handle, keepRetention: true }],
    [{ handle: preview.handle, keepRetention: true }],
  ]);
});

it.each([
  ["preview_changed", /The backup preview expired/],
  ["transfer_failed", /Catalyst couldn’t complete the transfer/],
  ["invalid_backup", /Catalyst couldn’t unlock or verify this backup/],
])("requests a fresh review after %s", async (error, message) => {
  const { dialog } = start("import", { apply: vi.fn().mockRejectedValue(error) });
  const restore = await reviewBackup(dialog);
  fireEvent.click(within(dialog).getByRole("checkbox", { name: /restoring replaces/ }));
  fireEvent.click(restore);
  expect(await within(dialog).findByText(message)).toBeTruthy();
  expect((await reviewBackup(dialog)).disabled).toBe(true);
});

/** The CLI's preview golden (`desktop-transfer/preview-rules.json.golden`), as the native layer hands it on. */
const rulesPreview = {
  ...(JSON.parse(readFileSync(join(__dirname, "../cli/__fixtures__/desktop-transfer__preview-rules.json.golden"), "utf8")) as Omit<BackupPreview, "handle">),
  handle: preview.handle,
};

it("lists the personal rules the restore removes, changes and adds", async () => {
  const { dialog } = start("import", { preview: vi.fn().mockResolvedValue(rulesPreview) });
  await reviewBackup(dialog);
  const list = within(dialog).getByRole("list", { name: "Personal rule changes" });
  expect(within(list).getAllByRole("listitem").map((item) => item.textContent)).toEqual([
    "RemovedNever commit files that hold secrets",
    "ChangedNever force-push a shared branch",
    "AddedRun the tests before pushing",
  ]);
  expect(within(dialog).getByText(/go back into testing/).textContent).toContain("activate them again on the Rules page");
});

it("warns that the system will ask to confirm when the restore loosens rules", async () => {
  const loosening = start("import", { preview: vi.fn().mockResolvedValue(rulesPreview) });
  await reviewBackup(loosening.dialog);
  const warning = within(loosening.dialog).getByText(/Restoring removes or weakens rules that protect your work/);
  expect(warning.textContent).toContain("“Never commit files that hold secrets” and “Never force-push a shared branch”");
  expect(warning.textContent).toContain("Nothing changes until you confirm. macOS asks for Touch ID or your password.");
});

it("says nothing about confirming when the restore only adds rules", async () => {
  const adding = start("import", { preview: vi.fn().mockResolvedValue({
    ...rulesPreview,
    rules: { added: rulesPreview.rules!.added, removed: [], changed: [], loosening: false },
  }) });
  await reviewBackup(adding.dialog);
  expect(within(adding.dialog).getByRole("list", { name: "Personal rule changes" })).toBeTruthy();
  expect(within(adding.dialog).queryByText(/removes or weakens/)).toBeNull();
  expect(within(adding.dialog).queryByText(/until you confirm/)).toBeNull();
});

it("keeps the review after an unconfirmed loosening so the developer can be asked again", async () => {
  const apply = vi.fn().mockRejectedValueOnce("rules_loosening_unconfirmed").mockResolvedValue({ status: "restored" });
  const { dialog, transfer, onRestored } = start("import", { apply, preview: vi.fn().mockResolvedValue(rulesPreview) });
  const restore = await reviewBackup(dialog);
  fireEvent.click(within(dialog).getByRole("checkbox", { name: /restoring replaces/ }));
  fireEvent.click(restore);
  expect(await within(dialog).findByText("The restore wasn’t confirmed, so nothing was changed. Choose Restore data to be asked again.")).toBeTruthy();
  fireEvent.click(restore);
  await waitFor(() => expect(onRestored).toHaveBeenCalledOnce());
  expect(transfer.choose).toHaveBeenCalledOnce();
  expect(apply).toHaveBeenCalledTimes(2);
});

it("lists what the restore replaces and what the backup leaves out, and says Cancel keeps current history", async () => {
  const { transfer, dialog } = start("import");
  await reviewBackup(dialog, "Restore data");
  const items = (label: string) => [...within(dialog).getByRole("list", { name: label }).querySelectorAll("li")].map((li) => li.textContent);
  expect(items("Replaced on this Mac")).toEqual(["Chat history, usage and costs", "Saved records", "Personal rules", "Settings you can move"]);
  expect(items("Not in this backup")).toContain("Login credentials");
  expect(items("Not in this backup")).toContain("Security keys for this Mac");
  expect(within(dialog).queryByText(/go back into testing/)).toBeNull();
  expect(within(dialog).getByText(/Cancel keeps this Mac’s current history/)).toBeTruthy();
  fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
  expect(transfer.cancel).toHaveBeenCalledOnce();
  expect(transfer.apply).not.toHaveBeenCalled();
});

it("names nothing as replaced on a device with no Catalyst data", async () => {
  const { dialog } = start("import", { preview: vi.fn().mockResolvedValue({ ...preview, populated: false }) });
  await reviewBackup(dialog, "Restore data");
  expect(within(dialog).queryByRole("list", { name: "Replaced on this Mac" })).toBeNull();
  expect(within(dialog).getByRole("list", { name: "Not in this backup" })).toBeTruthy();
});

it("cancels a preview without applying the backup", async () => {
  const { transfer, dialog } = start("import");
  fireEvent.click(within(dialog).getByRole("button", { name: "Choose backup…" }));
  const passphrase = await within(dialog).findByLabelText<HTMLInputElement>("Backup passphrase");
  fireEvent.change(passphrase, { target: { value: "unsent fixture" } });
  fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
  expect(passphrase.value).toBe("");
  expect(transfer.cancel).toHaveBeenCalledOnce();
  expect(transfer.preview).not.toHaveBeenCalled();
  expect(transfer.apply).not.toHaveBeenCalled();
});

it("does not echo details from an unexpected native error", async () => {
  const { dialog } = start("import", { choose: vi.fn().mockRejectedValue("arbitrary native fixture") });
  fireEvent.click(within(dialog).getByRole("button", { name: "Choose backup…" }));
  expect(await within(dialog).findByText("Catalyst couldn’t complete the transfer. Try again.")).toBeTruthy();
  expect(within(dialog).queryByText("arbitrary native fixture")).toBeNull();
});
