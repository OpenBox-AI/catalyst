// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import Resources from "./Resources";
import { windowsStrings } from "../platform/windows/strings";
import { doc, fakeCli, fakePlatform, fakeShell, inShell, renderWith, type Reply } from "../testing/harness";

const fixture = (name: string) => readFileSync(join(__dirname, "../cli/__fixtures__", `resources__${name}.json.golden`), "utf8").trim();
const STATUS: Reply = { lines: [fixture("status")] };
const REVIEW: Reply = { lines: [fixture("review")] };
const done: Reply = { lines: [doc({ n: 1 })] };

function setup(extra: Record<string, Reply> = {}, status: Reply = STATUS) {
  const cli = fakeCli({ "resources status": status, "resources review --all": REVIEW, ...extra });
  renderWith(inShell(<Resources embedded />, fakeShell()), cli);
  return cli;
}

type Doc = { config: Record<string, unknown>; incidents?: Record<string, unknown>[] };
/** The status sample with its configuration or incidents changed. */
const statusWith = (change: (st: Doc) => void): Reply => {
  const st = JSON.parse(fixture("status")) as Doc;
  change(st);
  return { lines: [JSON.stringify(st)] };
};
/** One incident per state, oldest first, as the CLI lists them. */
const inEveryState = () => statusWith((st) => {
  const [, waiting, needsYou] = st.incidents!;
  st.incidents = [
    { ...waiting, id: "ra01", command: "npm run seed", state: "waiting", unresolved: undefined, created: "2026-12-07T09:58:00Z" },
    { ...waiting, id: "ra02", command: "make gen", state: "trial", unresolved: undefined, created: "2026-12-07T09:50:00Z" },
    { ...waiting, id: "ra03", command: "make fixtures", created: "2026-12-07T09:45:00Z" },
    needsYou!,
    { ...waiting, id: "ra05", command: "node load.js", state: "allowed", unresolved: undefined, created: "2026-12-07T09:30:00Z" },
    { ...waiting, id: "ra06", command: "bash fork.sh", state: "blocked", unresolved: undefined, created: "2026-12-07T09:20:00Z" },
    { ...waiting, id: "ra07b", command: "npm run images", state: "resolved", unresolved: undefined, created: "2026-12-05T10:00:00Z" },
  ];
});

describe("Resources", () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-12-07T10:00:00Z"));
  });
  afterEach(() => {
    cleanup();
    vi.useRealTimers();
  });

  it("shows who holds what with the memory free, what needs you, the decisions and dry run, in one column", async () => {
    setup();
    const holders = await screen.findByRole("region", { name: "What’s using memory" });
    expect(holders.textContent).toMatch(/\d+\.\d GB free/);
    expect(holders.textContent).toContain("Warning");
    expect(within(holders).getAllByText(/billing/).length).toBeGreaterThan(0);
    expect(within(holders).getAllByRole("button", { name: "Free up" }).length).toBe(2);
    const needs = screen.getByRole("region", { name: "Needs you" });
    expect(within(needs).getByText(/pin compose:billing/)).toBeTruthy();
    expect(within(screen.getByRole("region", { name: "Decisions" })).getAllByRole("button", { name: "Wrong" })).not.toHaveLength(0);
    expect(screen.getAllByText("Practice mode").length).toBeGreaterThan(0);
    expect((screen.getByRole("switch", { name: "Auto-stop" }) as HTMLButtonElement).getAttribute("aria-checked")).toBe("false");
    expect(screen.queryByRole("tablist")).toBeNull();
  });

  it("keeps a long list in its own scrolling list, largest first", async () => {
    const st = JSON.parse(fixture("status")) as { resources: Record<string, Record<string, unknown>> };
    const [base] = Object.values(st.resources) as [Record<string, unknown>];
    const many: Record<string, unknown> = {};
    for (let i = 0; i < 12; i++) {
      const id = `srv:${9000 + i}`;
      many[id] = { ...base, id, name: `server-${i}`, mem_mb: 100 * (i + 1), lease_id: undefined, started_by: undefined, owner_gone_at: undefined, pinned: false, paused_at: undefined, next_step: undefined };
    }
    setup({}, { lines: [JSON.stringify({ ...st, resources: { ...st.resources, ...many } })] });
    const holders = await screen.findByRole("region", { name: "What’s using memory" });
    const list = within(holders).getByRole("group", { name: "Chats and what they’re using" });
    expect(list.tabIndex).toBe(0);
    const names = within(list).getAllByText(/^server-\d+$/).map((n) => n.textContent);
    expect(names.slice(0, 2)).toEqual(["server-11", "server-10"]);
    expect(names).toHaveLength(12);
  });

  it("runs each action as an allow-listed resources verb and reads the page again", async () => {
    const cli = setup({
      "resources release a1b2c3d4": done,
      "resources approve 0badc0de": done,
      "resources review mark d8 wrong": REVIEW,
    });
    const holders = await screen.findByRole("region", { name: "What’s using memory" });
    fireEvent.click(within(holders).getAllByRole("button", { name: "Free up" })[0]!);
    await waitFor(() => expect(cli.argsOf()).toContain("resources release a1b2c3d4"));
    fireEvent.click(within(screen.getByRole("region", { name: "Needs you" })).getByRole("button", { name: "Approve" }));
    await waitFor(() => expect(cli.argsOf()).toContain("resources approve 0badc0de"));
    const decisions = await screen.findByRole("region", { name: "Decisions" });
    fireEvent.click(within(decisions).getAllByRole("button", { name: "Wrong" })[0]!);
    await waitFor(() => expect(cli.argsOf()).toContain("resources review mark d8 wrong"));
    await waitFor(() => expect(cli.argsOf().filter((a) => a === "resources status").length).toBeGreaterThanOrEqual(4));
  });

  it("asks before stopping something and before turning auto-stop on", async () => {
    const cli = setup({ "resources stop srv:48211": { lines: [doc({ restart: "openbox resources restore srv:48211" })] }, "resources config --dry-run false": done });
    const vite = (await screen.findByText("vite")).closest('[data-slot="settings-item"]') as HTMLElement;
    fireEvent.click(within(vite).getByRole("button", { name: "Stop" }));
    expect(cli.argsOf()).not.toContain("resources stop srv:48211");
    fireEvent.click(within(await screen.findByRole("alertdialog")).getByRole("button", { name: "Stop" }));
    await waitFor(() => expect(cli.argsOf()).toContain("resources stop srv:48211"));

    fireEvent.click(screen.getByRole("switch", { name: "Auto-stop" }));
    const dialog = await screen.findByRole("alertdialog");
    expect(within(dialog).getByText("Turn on auto-stop?")).toBeTruthy();
    expect(cli.argsOf()).not.toContain("resources config --dry-run false");
    fireEvent.click(within(dialog).getByRole("button", { name: "Turn on" }));
    await waitFor(() => expect(cli.argsOf()).toContain("resources config --dry-run false"));
  });

  describe("runaway protection", () => {
    const region = () => screen.findByRole("region", { name: "Runaway protection" });
    const row = (within_: HTMLElement, text: string) => within(within_).getByText(text).closest('[data-slot="settings-item"]') as HTMLElement;

    it("shows what was stopped: the agent, the project, the peak in plain words, when, and one state", async () => {
      setup();
      const section = await region();
      expect(within(section).getByRole("switch", { name: "Runaway protection" }).getAttribute("aria-checked")).toBe("true");
      const needsYou = row(section, "bash shard.sh");
      expect(needsYou.textContent).toContain("Needs you");
      expect(needsYou.textContent).toContain("Claude Code · billing · stopped twice, last 9 min ago");
      expect(needsYou.textContent).toContain("Reached 163 processes, 151 of them cmd_openbox.bin.");
      act(() => within(needsYou).getByText("billing").focus());
      expect((await screen.findByRole("tooltip")).textContent).toBe("/Users/you/src/billing");
      const waiting = row(section, "make fixtures");
      expect(waiting.textContent).toContain("Waiting for fix");
      expect(waiting.textContent).toContain("Codex · mobile · stopped 50 min ago");
      expect(waiting.textContent).toContain("Wrote 42.0 GB, with 0.9 GB of disk space left.");
      expect(waiting.textContent).toContain("The agent ended its turn without fixing it.");
      const resolved = row(section, "npm run images");
      expect(resolved.textContent).toContain("Resolved");
      expect(resolved.textContent).toContain("Reached 13.9 GB of memory.");
    });

    it("labels every state, with what needs you first and the rest newest first", async () => {
      setup({}, inEveryState());
      const section = await region();
      const list = within(section).getByRole("group", { name: "Stopped commands" });
      expect(list.tabIndex).toBe(0);
      const rows = [...list.querySelectorAll('[data-slot="settings-item"]')].map((r) => r.textContent ?? "");
      const want: [string, string][] = [
        ["bash shard.sh", "Needs you"], ["npm run seed", "Waiting for fix"], ["make gen", "Trial allowed"], ["make fixtures", "Waiting for fix"],
        ["node load.js", "One run allowed"], ["bash fork.sh", "Kept blocked"], ["npm run images", "Resolved"],
      ];
      expect(rows).toHaveLength(want.length);
      want.forEach(([command, label], i) => {
        expect(rows[i]).toContain(command);
        expect(rows[i]).toContain(label);
      });
      expect(rows[1]).not.toContain("without fixing it");
      expect(rows[6]).toContain("stopped 2 days ago");
    });

    it("answers with one run allowed or kept blocked, says how far an allowed run may go, and can still allow a blocked one", async () => {
      const cli = setup({ "resources incident ra07 allow": done, "resources incident ra07 block": done, "resources incident ra06 allow": done }, inEveryState());
      const section = await region();
      const needsYou = row(section, "bash shard.sh");
      expect(needsYou.textContent).toContain("may start up to 400 processes, twice the usual number");
      expect(needsYou.textContent).toContain("memory or disk");
      fireEvent.click(within(needsYou).getByRole("button", { name: "Keep blocked: bash shard.sh" }));
      await waitFor(() => expect(cli.argsOf()).toContain("resources incident ra07 block"));
      const allow = () => within(needsYou).getByRole<HTMLButtonElement>("button", { name: "Allow one run: bash shard.sh" });
      await waitFor(() => expect(allow().disabled).toBe(false));
      fireEvent.click(allow());
      await waitFor(() => expect(cli.argsOf()).toContain("resources incident ra07 allow"));

      const blocked = row(section, "bash fork.sh");
      expect(blocked.textContent).toContain("may start up to 400 processes, twice the usual number");
      expect(within(blocked).queryByRole("button", { name: /Keep blocked/ })).toBeNull();
      const again = () => within(blocked).getByRole<HTMLButtonElement>("button", { name: "Allow one run: bash fork.sh" });
      await waitFor(() => expect(again().disabled).toBe(false));
      fireEvent.click(again());
      await waitFor(() => expect(cli.argsOf()).toContain("resources incident ra06 allow"));
      // The fix may lie outside the project's code, which the agent's trial depends on.
      const first = row(section, "npm run seed");
      expect(first.textContent).toContain("you can allow one run of up to 400 processes");
      expect(within(first).getByRole("button", { name: "Allow one run: npm run seed" })).toBeTruthy();
      expect(within(first).queryByRole("button", { name: /Keep blocked/ })).toBeNull();
      for (const other of ["make gen", "node load.js", "npm run images"]) expect(within(row(section, other)).queryByRole("button")).toBeNull();
      expect(section.textContent).not.toMatch(/ra0\d/);
    });

    it("asks before turning it off, saying what is lost, and turns it on without asking", async () => {
      const off = statusWith((st) => { st.config.runaway_stop = false; });
      const cli = fakeCli({ "resources status": [STATUS, off, off, off, off], "resources review --all": REVIEW, "resources config --runaway-stop=false": done, "resources config --runaway-stop=true": done });
      renderWith(inShell(<Resources embedded />, fakeShell()), cli);
      const toggle = () => screen.getByRole<HTMLButtonElement>("switch", { name: "Runaway protection" });
      await region();
      fireEvent.click(toggle());
      const dialog = await screen.findByRole("alertdialog");
      expect(dialog.textContent).toContain("Turn off runaway protection?");
      expect(dialog.textContent).toContain("keeps starting copies of itself");
      expect(dialog.textContent).toContain("fills up memory or disk");
      expect(cli.argsOf()).not.toContain("resources config --runaway-stop=false");
      fireEvent.click(within(dialog).getByRole("button", { name: "Turn off" }));
      await waitFor(() => expect(cli.argsOf()).toContain("resources config --runaway-stop=false"));
      await waitFor(() => expect(toggle().getAttribute("aria-checked")).toBe("false"));
      const section = await region();
      expect(section.textContent).toContain("The commands below can run again until you turn it on.");
      // Nothing is held back now, so there is nothing to answer.
      expect(within(section).queryByRole("button", { name: /Allow one run|Keep blocked/ })).toBeNull();
      expect(section.textContent).not.toMatch(/allow one run/i);
      expect(section.textContent).toContain("The agent ended its turn without fixing it.");
      await waitFor(() => expect(toggle().disabled).toBe(false));
      fireEvent.click(toggle());
      await waitFor(() => expect(cli.argsOf()).toContain("resources config --runaway-stop=true"));
      expect(screen.queryByRole("alertdialog")).toBeNull();
    });

    it("says when some of what it stopped is still running", async () => {
      setup({}, statusWith((st) => { st.incidents = [{ ...st.incidents![2], left: true }]; }));
      expect((await region()).textContent).toContain("Some of its processes are still running.");
    });

    it("says nothing was stopped when the list is empty or left out", async () => {
      setup({}, statusWith((st) => { delete st.incidents; }));
      const section = await region();
      expect(section.textContent).toContain("Nothing has been stopped.");
      expect(within(section).queryByRole("group")).toBeNull();
    });

    it("is hidden with an older CLI", async () => {
      setup({}, statusWith((st) => { delete st.incidents; for (const key of ["runaway_stop", "run_processes", "trial_processes"]) delete st.config[key]; }));
      await screen.findByRole("region", { name: "What’s using memory" });
      expect(screen.queryByRole("region", { name: "Runaway protection" })).toBeNull();
    });

    it("is all that Windows shows, with its cases and their answers", async () => {
      const cli = fakeCli({ "resources status": STATUS, "resources incident ra07 allow": done });
      renderWith(<Resources />, cli, fakePlatform(cli, { strings: windowsStrings }));
      const section = await screen.findByRole("region", { name: "Runaway protection" });
      expect(within(section).getByText("bash shard.sh")).toBeTruthy();
      fireEvent.click(within(section).getByRole("button", { name: "Allow one run: bash shard.sh" }));
      await waitFor(() => expect(cli.calls.some(({ args }) => args.join(" ") === "resources incident ra07 allow")).toBe(true));
      expect(screen.getByText(/stops runaway commands but doesn’t manage memory/)).toBeTruthy();
      for (const name of ["What’s using memory", "Recently stopped", "Decisions", "Auto-stop"]) expect(screen.queryByRole("region", { name })).toBeNull();
      expect(cli.calls.some(({ args }) => args[1] === "review")).toBe(false);
    });
  });

  it("says which variables a stopped program is restored without", async () => {
    const resource = { id: "srv:7", kind: "server", name: "node :3000", detail: "node server.js", mem_mb: 200, restart_without: ["DB_PASS", "STRIPE_KEY"] };
    const st = JSON.parse(fixture("status")) as Record<string, unknown>;
    setup({}, { lines: [JSON.stringify({ ...st, stopped: [resource, { ...resource, id: "srv:8", restart_blocked: "no command" }].map((r) => ({ resource: r, stopped_at: "2026-12-07T09:00:00Z", freed_mb: 200, why: "unused", by: "openbox" })) })] });
    const section = await screen.findByRole("region", { name: "Recently stopped" });
    expect(section.textContent).toContain("Restore starts it without DB_PASS, STRIPE_KEY. If it needs those, start it yourself.");
    expect(within(section).getAllByRole("button", { name: "Restore" })).toHaveLength(1);
    expect(section.textContent).toContain("Catalyst has no command to start it with, so start it yourself.");
  });

  it("says before a stop or a restart what won’t come back", async () => {
    const server = { id: "srv:7", kind: "server", name: "node :3000", detail: "node server.js", mem_mb: 200, restart_without: ["DB_PASS"] };
    const leak = { id: "leak-1", pid: 7, name: "node", since: "2026-12-07T09:00:00Z", start_mb: 100, now_mb: 900, rate_mb_per_hour: 800, action: "restart", resource: "srv:7" };
    const st = JSON.parse(fixture("status")) as Record<string, unknown>;
    setup({}, { lines: [JSON.stringify({ ...st, sessions: {}, leases: {}, leaks: [leak], resources: { "srv:7": server, "srv:8": { ...server, id: "srv:8", name: "node :4000", restart_blocked: "no command" } } })] });
    expect((await screen.findByRole("region", { name: "Needs you" })).textContent).toContain("Restart starts it without DB_PASS. If it needs that, start it yourself.");
    const dialogFor = (name: string) => {
      const row = screen.getByText(name).closest('[data-slot="settings-item"]') as HTMLElement;
      fireEvent.click(within(row).getByRole("button", { name: "Stop" }));
      return screen.getByRole("alertdialog");
    };
    const first = dialogFor("node :3000");
    expect(first.textContent).toContain("Restore starts it without DB_PASS.");
    fireEvent.click(within(first).getByRole("button", { name: "Cancel" }));
    expect(dialogFor("node :4000").textContent).toContain("Catalyst has no command to start it with");
  });

  it("says so when the resource lane isn't running", async () => {
    setup({}, { lines: [], code: 1, stderr: "openbox resources: the resource lane is not running" });
    expect(await screen.findByText("Resource management isn’t running")).toBeTruthy();
    expect(screen.getByText(/Diagnostics to fix it/)).toBeTruthy();
  });

  it("says plainly that the read failed, without the command's own text, and offers Try again", async () => {
    setup({}, { lines: [], code: 1, stderr: "visual fixture has no route for resources status" });
    expect(await screen.findByText("Catalyst couldn’t read this right now. Try again.")).toBeTruthy();
    expect(screen.queryByText(/no route/)).toBeNull();
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
  });

  it("says on Windows that runaway protection isn’t running, and how to fix it", async () => {
    const cli = fakeCli({ "resources status": { lines: [], code: 1, stderr: "openbox resources: the resource lane is not running" }, "resources review --all": REVIEW });
    renderWith(<Resources />, cli, fakePlatform(cli, { strings: windowsStrings }));
    expect(await screen.findByText("Runaway protection isn’t running")).toBeTruthy();
    expect(screen.getByText(/Diagnostics to fix it/)).toBeTruthy();
  });
});
