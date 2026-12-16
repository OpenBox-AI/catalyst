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
  it("is one card: how long records are kept, and FinOps data, with no storage line", async () => {
    setup(saved(7));
    const card = screen.getByRole("region", { name: "Records" });
    expect(within(card).getByRole("combobox", { name: KEEP }).textContent).toBe("1 Week");
    expect(optionsOf(KEEP)).toEqual(["1 Week", "1 Month", "3 Months", "1 Year"]);
    expect(within(card).getByRole("button", { name: "Clear All…" })).toBeTruthy();
    await waitFor(() => expect((within(card).getByRole("button", { name: "Clear All…" }) as HTMLButtonElement).disabled).toBe(false));
    expect(card.textContent).not.toMatch(/MiB|pending suggestions|Usage recording/);
  });

  it("offers an unlisted current retention as its own choice", () => {
    setup(saved(45));
    expect(screen.getByRole("combobox", { name: KEEP }).textContent).toBe("45 Days");
    expect(optionsOf(KEEP)).toEqual(["1 Week", "1 Month", "45 Days", "3 Months", "1 Year"]);
  });

  it("reports a picked time, longer or shorter, without asking: the save confirms a shorter one", () => {
    const { onChange } = setup(saved(30));
    pick(KEEP, "1 Year");
    expect(onChange).toHaveBeenLastCalledWith(365);
    pick(KEEP, "1 Week");
    expect(onChange).toHaveBeenLastCalledWith(7);
    expect(screen.queryByRole("alertdialog")).toBeNull();
  });

  it("locks a time set outside the app, and names who set it as their own data", () => {
    setup(saved(30, { read_only: true, source: "managed", reason: "/Library/OpenBox/managed.json" }));
    expect((screen.getByRole("combobox", { name: KEEP }) as HTMLButtonElement).disabled).toBe(true);
    const path = screen.getByText("/Library/OpenBox/managed.json");
    expect(path.closest("[data-user-content]")).not.toBeNull();
    expect(path.parentElement?.textContent).toBe("Set by /Library/OpenBox/managed.json");
  });

  it("hides the row when the CLI lists no retention", () => {
    const { update } = setup(saved(30));
    update(undefined);
    expect(screen.queryByRole("combobox", { name: KEEP })).toBeNull();
  });

  it("says an unreadable setting shows the default, and holds the default to repair it", () => {
    const { onChange } = setup(saved(7, { source: "invalid", reason: "retention.json is not valid JSON" }));
    expect(screen.getByRole("status").textContent).toBe("Couldn't read the saved setting (retention.json is not valid JSON), so the default is shown.");
    fireEvent.click(screen.getByRole("button", { name: "Use Default" }));
    expect(onChange).toHaveBeenCalledWith(7);
  });

  it("asks before a shorter time is saved, saying what is deleted", () => {
    const onConfirm = vi.fn();
    const onCancel = vi.fn();
    render(<ShortenRetention days={7} onConfirm={onConfirm} onCancel={onCancel} />);
    const dialog = screen.getByRole("alertdialog", { name: "Shorten Record Keeping?" });
    expect(dialog.textContent).toContain("Records older than 1 Week are deleted at the next cleanup and can't be recovered.");
    expect(within(dialog).getAllByRole("button").map((b) => b.textContent)).toEqual(["Cancel", "Shorten"]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Shorten" }));
    expect(onConfirm).toHaveBeenCalledOnce();
    expect(onCancel).not.toHaveBeenCalled();
  });

  it("clears local FinOps data only after CLEAR is typed, from a dialog whose Cancel comes first", async () => {
    const status = JSON.parse(finopsStatus.lines[0] ?? "{}");
    const { cli } = setup(saved(7), { "finops settings --request-stdin": { lines: [JSON.stringify({ ...status, kind: "settings" })] } });
    const clearAll = await screen.findByRole("button", { name: "Clear All…" });
    await waitFor(() => expect((clearAll as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(clearAll);
    const dialog = screen.getByRole("dialog", { name: "Clear all FinOps data?" });
    expect(dialog.textContent).toContain("Task names, costs and receipts are removed from this Mac. This can't be undone.");
    expect(within(dialog).getAllByRole("button").map((b) => b.textContent)).toEqual(["Cancel", "Clear All"]);
    const remove = within(dialog).getByRole<HTMLButtonElement>("button", { name: "Clear All" });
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
