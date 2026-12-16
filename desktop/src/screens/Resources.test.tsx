// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import Resources from "./Resources";
import { windowsStrings } from "../platform/windows/strings";
import { doc, fakeCli, fakePlatform, fakeShell, inShell, renderWith, type Reply } from "../testing/harness";

const fixture = (name: string) => readFileSync(join(__dirname, "../cli/__fixtures__", `resources__${name}.json.golden`), "utf8").trim();
const STATUS: Reply = { lines: [fixture("status")] };
const REVIEW: Reply = { lines: [fixture("review")] };
const done: Reply = { lines: [doc({ n: 1 })] };
const openTab = (name: string) => fireEvent.click(screen.getByRole("tab", { name }));
const press = (el: HTMLElement) => fireEvent.pointerDown(el, { button: 0, ctrlKey: false, pointerType: "mouse" });

function setup(extra: Record<string, Reply> = {}, status: Reply = STATUS) {
  const cli = fakeCli({ "resources status": status, "resources review --all": REVIEW, ...extra });
  renderWith(inShell(<Resources />, fakeShell()), cli);
  return cli;
}

describe("Resources", () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-12-07T10:00:00Z"));
  });
  afterEach(() => {
    cleanup();
    vi.useRealTimers();
  });

  it("shows the memory meter, dry run, who holds what and the decisions from the CLI's documents", async () => {
    setup();
    const meter = await screen.findByRole("meter", { name: "Memory in use" });
    expect(meter.getAttribute("aria-valuenow")).toBe("81");
    // A colour the theme defines: bg-warning has no utility and drew an empty bar.
    expect((meter.firstElementChild as HTMLElement).className).toContain("bg-badge-warning-fg");
    expect(screen.getAllByText("Dry Run").length).toBeGreaterThan(0);
    const holders = screen.getByRole("region", { name: "Who Holds What" });
    expect(within(holders).getByText("billing")).toBeTruthy();
    expect(within(holders).getAllByRole("button", { name: "Release" }).length).toBe(2);
    const needs = screen.getByRole("region", { name: "Needs You" });
    expect(within(needs).getByText(/pin compose:billing/)).toBeTruthy();
    // History and Settings each have their own tab, so Now stays short.
    expect(screen.queryByRole("region", { name: "Decisions" })).toBeNull();
    openTab("History");
    expect(await screen.findAllByRole("button", { name: "Wrong" })).not.toHaveLength(0);
    openTab("Settings");
    expect((screen.getByRole("switch", { name: "Auto-stop" }) as HTMLButtonElement).getAttribute("aria-checked")).toBe("false");
  });

  it("keeps a long list of sessions in its own scrolling list, each session closing and showing its first rows", async () => {
    const st = JSON.parse(fixture("status")) as { resources: Record<string, Record<string, unknown>> };
    const [base] = Object.values(st.resources) as [Record<string, unknown>];
    const many: Record<string, unknown> = {};
    for (let i = 0; i < 12; i++) {
      const id = `srv:${9000 + i}`;
      many[id] = { ...base, id, name: `server-${i}`, mem_mb: 100 * (i + 1), lease_id: undefined, started_by: undefined, owner_gone_at: undefined, pinned: false, paused_at: undefined, next_step: undefined };
    }
    setup({}, { lines: [JSON.stringify({ ...st, resources: { ...st.resources, ...many } })] });
    const holders = await screen.findByRole("region", { name: "Who Holds What" });
    const list = within(holders).getByRole("group", { name: "Sessions and what they hold" });
    expect(list.tabIndex).toBe(0);
    const nobody = within(list).getByRole("region", { name: "Held by No Session" });
    // Largest first, five shown, the rest behind Show all.
    expect(within(nobody).getByText("server-11")).toBeTruthy();
    expect(within(nobody).queryByText("server-0")).toBeNull();
    fireEvent.click(within(nobody).getByRole("button", { name: /^Show all \d+$/ }));
    expect(within(nobody).getByText("server-0")).toBeTruthy();
    fireEvent.click(within(nobody).getByRole("button", { name: /Held by No Session/ }));
    await waitFor(() => expect(within(nobody).queryByText("server-11")).toBeNull());
  });

  it("runs each action as an allow-listed resources verb and reads the page again", async () => {
    const cli = setup({
      "resources release a1b2c3d4": done,
      "resources approve 0badc0de": done,
      "resources review mark d8 wrong": REVIEW,
    });
    const holders = await screen.findByRole("region", { name: "Who Holds What" });
    fireEvent.click(within(holders).getAllByRole("button", { name: "Release" })[0]!);
    await waitFor(() => expect(cli.argsOf()).toContain("resources release a1b2c3d4"));
    fireEvent.click(within(screen.getByRole("region", { name: "Needs You" })).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(cli.argsOf()).toContain("resources approve 0badc0de"));
    openTab("History");
    const decisions = await screen.findByRole("region", { name: "Decisions" });
    fireEvent.click(within(decisions).getAllByRole("button", { name: "Wrong" })[0]!);
    await waitFor(() => expect(cli.argsOf()).toContain("resources review mark d8 wrong"));
    await waitFor(() => expect(cli.argsOf().filter((a) => a === "resources status").length).toBeGreaterThanOrEqual(4));
  });

  it("asks before stopping something and before turning auto-stop on", async () => {
    const cli = setup({ "resources stop srv:48211": { lines: [doc({ restart: "openbox resources restore srv:48211" })] }, "resources config --dry-run false": done });
    press(await screen.findByRole("button", { name: "Actions for vite" }));
    fireEvent.click(within(await screen.findByRole("menu")).getByRole("menuitem", { name: /Stop…/ }));
    expect(cli.argsOf()).not.toContain("resources stop srv:48211");
    fireEvent.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Stop" }));
    await waitFor(() => expect(cli.argsOf()).toContain("resources stop srv:48211"));

    openTab("Settings");
    fireEvent.click(screen.getByRole("switch", { name: "Auto-stop" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByText("Turn On Auto-Stop?")).toBeTruthy();
    expect(cli.argsOf()).not.toContain("resources config --dry-run false");
    fireEvent.click(within(dialog).getByRole("button", { name: "Turn On" }));
    await waitFor(() => expect(cli.argsOf()).toContain("resources config --dry-run false"));
  });

  it("says so when the resource lane isn't running", async () => {
    setup({}, { lines: [], code: 1, stderr: "openbox resources: the resource lane is not running" });
    expect(await screen.findByText("Resource management isn't running")).toBeTruthy();
    expect(screen.getByText(/Diagnostics to check this Mac/)).toBeTruthy();
  });

  it("explains the Windows limit instead of suggesting a repair", async () => {
    const cli = fakeCli({ "resources status": { lines: [], code: 1, stderr: "openbox resources: the resource lane is not running" }, "resources review --all": REVIEW });
    renderWith(<Resources />, cli, fakePlatform(cli, { strings: windowsStrings }));
    expect(await screen.findByText("Resource management isn’t available on Windows.")).toBeTruthy();
    expect(screen.queryByText(/check this Mac/)).toBeNull();
  });
});
