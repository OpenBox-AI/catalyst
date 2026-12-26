// @vitest-environment jsdom
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import type { ReactNode } from "react";
import { describe, expect, it, vi } from "vitest";
import { AppProvider } from "../app-context";
import { createBridge } from "../cli/bridge";
import type { ConfigValue } from "../cli/types";
import { fakeCli, fakePlatform } from "../testing/harness";
import LocalData, { ShortenRetention } from "./LocalData";

const finopsStatus = { lines: [readFileSync(join(__dirname, "../cli/testdata", "finops-status.json"), "utf8").trim()] };
const saved = (value: number, extra: Partial<ConfigValue> = {}): ConfigValue => ({ key: "retention_days", value, source: "user", read_only: false, ...extra });
const KEEP = "Keep detailed records for";

function setup(retention: ConfigValue, routes: Parameters<typeof fakeCli>[0] = {}) {
  const cli = fakeCli({ "finops status": finopsStatus, ...routes });
  const bridge = createBridge(cli.transport);
  const platform = fakePlatform(cli);
  const wrapper = ({ children }: { children: ReactNode }) => <AppProvider runCli={bridge.runCli} platform={platform}>{children}</AppProvider>;
  const onChange = vi.fn();
  const daysOf = (r?: ConfigValue) => (typeof r?.value === "number" ? r.value : null);
  const view = render(<LocalData retention={retention} days={daysOf(retention)} disabled={false} onChange={onChange} />, { wrapper });
  const update = (next?: ConfigValue) => view.rerender(<LocalData retention={next} days={daysOf(next)} disabled={false} onChange={onChange} />);
  return { cli, onChange, update };
}

/** Picks `option` in the pop-up labelled `label`. */
function pick(label: string, option: string) {
  fireEvent.pointerDown(screen.getByRole("combobox", { name: label }), { button: 0, ctrlKey: false, pointerType: "mouse" });
  fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: option }));
}

function optionsOf(label: string) {
  fireEvent.pointerDown(screen.getByRole("combobox", { name: label }), { button: 0, ctrlKey: false, pointerType: "mouse" });
  const names = within(screen.getByRole("listbox")).getAllByRole("option").map((o) => o.textContent);
  fireEvent.keyDown(screen.getByRole("listbox"), { key: "Escape" });
  return names;
}

describe("Records", () => {
  it("is one section, History: how long records are kept, and Costs data, with no storage line", async () => {
    setup(saved(7));
    const card = screen.getByRole("region", { name: "History" });
    expect(card.textContent).toContain("Detailed records cover seven days. History on this Mac isn’t encrypted.");
    expect(within(card).getByRole("combobox", { name: KEEP }).textContent).toBe("1 week");
    expect(optionsOf(KEEP)).toEqual(["1 week", "1 month", "3 months", "1 year"]);
    expect(within(card).getByRole("button", { name: "Clear all…" })).toBeTruthy();
    await waitFor(() => expect((within(card).getByRole("button", { name: "Clear all…" }) as HTMLButtonElement).disabled).toBe(false));
    expect(card.textContent).not.toMatch(/MiB|pending suggestions|Usage recording/);
  });

  it("offers an unlisted current retention as its own choice", () => {
    setup(saved(45));
    expect(screen.getByRole("combobox", { name: KEEP }).textContent).toBe("45 days");
    expect(optionsOf(KEEP)).toEqual(["1 week", "1 month", "45 days", "3 months", "1 year"]);
  });

  it("reports a picked time, longer or shorter, without asking: the save confirms a shorter one", () => {
    const { onChange } = setup(saved(30));
    pick(KEEP, "1 year");
    expect(onChange).toHaveBeenLastCalledWith(365);
    pick(KEEP, "1 week");
    expect(onChange).toHaveBeenLastCalledWith(7);
    expect(screen.queryByRole("alertdialog")).toBeNull();
  });

  it("locks a time set outside the app, and says the organization set it", () => {
    setup(saved(30, { read_only: true, source: "managed", reason: "/Library/Catalyst/managed.json" }));
    expect((screen.getByRole("combobox", { name: KEEP }) as HTMLButtonElement).disabled).toBe(true);
    expect(screen.getByText("Locked by your organization")).toBeTruthy();
    expect(screen.queryByText("/Library/Catalyst/managed.json")).toBeNull();
  });

  it("says what the window covers and what can outlast it, once", () => {
    const cli = fakeCli({ "finops status": finopsStatus });
    const bridge = createBridge(cli.transport);
    render(<AppProvider runCli={bridge.runCli} platform={fakePlatform(cli)}><LocalData retention={saved(30)} days={30} effectiveDays={7} disabled={false} onChange={vi.fn()} /></AppProvider>);
    const row = screen.getByRole("combobox", { name: KEEP }).closest('[data-slot="settings-item"]') as HTMLElement;
    expect(row.textContent).toContain("Detailed activity, findings and usage on this Mac. Daily summaries are kept for up to 400 days.");
    expect(row.textContent).not.toContain("In effect now");
  });

  it("offers a backup before shortening where backups can be exported", () => {
    render(<ShortenRetention days={7} backup onConfirm={vi.fn()} onCancel={vi.fn()} />);
    expect(screen.getByRole("alertdialog", { name: "Keep records for less time?" }).textContent).toContain("To keep a copy, export a backup in General first.");
  });

  it("hides the row when the CLI lists no retention", () => {
    const { update } = setup(saved(30));
    update(undefined);
    expect(screen.queryByRole("combobox", { name: KEEP })).toBeNull();
  });

  it("says an unreadable setting shows the default, and holds the default to repair it", () => {
    const { onChange } = setup(saved(7, { source: "invalid", reason: "retention.json is not valid JSON" }));
    expect(screen.getByRole("status").textContent).toBe("Couldn’t read the saved setting (retention.json is not valid JSON), so the default is shown.");
    fireEvent.click(screen.getByRole("button", { name: "Use default" }));
    expect(onChange).toHaveBeenCalledWith(7);
  });

  it("asks before a shorter time is saved, saying what is deleted", () => {
    const onConfirm = vi.fn();
    const onCancel = vi.fn();
    render(<ShortenRetention days={7} onConfirm={onConfirm} onCancel={onCancel} />);
    const dialog = screen.getByRole("alertdialog", { name: "Keep records for less time?" });
    expect(dialog.textContent).toContain("Records older than 1 week will be deleted at the next cleanup and can’t be recovered. Daily summaries, settings and rules are kept.");
    expect(dialog.textContent).not.toContain("export a backup");
    expect(within(dialog).getAllByRole("button").map((b) => b.textContent)).toEqual(["Cancel", "Shorten"]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Shorten" }));
    expect(onConfirm).toHaveBeenCalledOnce();
    expect(onCancel).not.toHaveBeenCalled();
  });

  it("clears local Costs data only after CLEAR is typed, from a dialog whose Cancel comes first", async () => {
    const status = JSON.parse(finopsStatus.lines[0] ?? "{}");
    const { cli } = setup(saved(7), { "finops settings --request-stdin": { lines: [JSON.stringify({ ...status, kind: "settings" })] } });
    const clearAll = await screen.findByRole("button", { name: "Clear all…" });
    await waitFor(() => expect((clearAll as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(clearAll);
    const dialog = screen.getByRole("dialog", { name: "Clear all usage and cost data?" });
    expect(dialog.textContent).toContain("Task names, costs and receipts are removed from this Mac. This can't be undone.");
    expect(within(dialog).getAllByRole("button").map((b) => b.textContent)).toEqual(["Cancel", "Clear all"]);
    const remove = within(dialog).getByRole<HTMLButtonElement>("button", { name: "Clear all" });
    expect(remove.disabled).toBe(true);
    fireEvent.change(within(dialog).getByLabelText("Type CLEAR to confirm"), { target: { value: "clear" } });
    expect(remove.disabled).toBe(true);
    fireEvent.change(within(dialog).getByLabelText("Type CLEAR to confirm"), { target: { value: "CLEAR" } });
    fireEvent.click(remove);
    await waitFor(() => expect(cli.argsOf()).toContain("finops settings --request-stdin"));
    const request = JSON.parse(cli.calls.find((c) => c.args.join(" ") === "finops settings --request-stdin")?.stdin ?? "{}");
    expect(request).toMatchObject({ clear: true, epoch: status.data.epoch, expected_revision: status.data.revision });
    expect(typeof request.operation_id).toBe("string");
    expect(Object.keys(request).sort()).toEqual(["clear", "epoch", "expected_revision", "operation_id"]);
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(screen.getByText("Cleared.")).toBeTruthy();
  });
});
