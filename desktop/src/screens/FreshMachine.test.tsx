// @vitest-environment jsdom
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import type { InstallView } from "../platform/types";
import { AS_OF, STATUS, doc, fakeCli, fakePlatform, pageInfo, renderWith, sessionList } from "../testing/harness";
import InstallBanner from "../ui/InstallBanner";
import Health from "./Health";
import ReviewToday from "./ReviewToday";
import ReviewWeek from "./ReviewWeek";
import Rules from "./Rules";
import Sessions, { DEFAULT_SESSIONS_LIST_STATE } from "./Sessions";
import Tools from "./Tools";

// What a developer sees right after installing the app: nothing set up yet.
const golden = (name: string) => ({ lines: [readFileSync(join(__dirname, "../cli/__fixtures__", name), "utf8").trim()] });
const fresh = { ...STATUS, mode: "cloud", tools: [
  { provider: "claude-code", installed: true, selected: false, governed: false },
  { provider: "codex", installed: false, selected: false, governed: false },
] };
const status = { lines: [doc(fresh)] };
const noSessions = sessionList([]);

function EmptySessions() {
  const [state, setState] = useState(DEFAULT_SESSIONS_LIST_STATE);
  return <Sessions state={state} onStateChange={setState} onOpen={() => undefined} />;
}

describe("a fresh machine", () => {
  it("shows Today without rule state as an empty day, not an error", async () => {
    const iso = vi.spyOn(Date.prototype, "toISOString").mockReturnValue(AS_OF);
    renderWith(<ReviewToday onOpen={() => undefined} />, fakeCli({ [`today --as-of ${AS_OF}`]: golden("today__cloud-empty.json.golden") }));
    iso.mockRestore();
    expect(await screen.findByText("No findings")).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("lists every tool, offering to govern only the ones on this Mac", async () => {
    renderWith(<Tools standalone={false} />, fakeCli({ status }));
    expect(await screen.findByRole("button", { name: "Protect Claude Code" })).toBeTruthy();
    const codex = screen.getByRole("region", { name: "Codex" });
    expect(within(codex).getByText("Not installed")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Protect Codex" })).toBeNull();
  });

  it("explains an empty session list", async () => {
    renderWith(<EmptySessions />, fakeCli({ status, "session list": noSessions }));
    expect(await screen.findByText("No chats yet. Your first chat appears here.")).toBeTruthy();
  });

  it("starts from examples before any project is chosen", async () => {
    const standalone = { lines: [doc({ ...fresh, mode: "standalone" })] };
    renderWith(<Rules />, fakeCli({ status: standalone, "session list --all": noSessions }));
    expect(await screen.findByRole("region", { name: "What should your agents never do?" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Never commit .env files" })).toBeTruthy();
  });

  it("asks for a repository before showing organization rules", async () => {
    const cli = fakeCli({ status, "session list --all": noSessions });
    renderWith(<Rules />, cli);
    expect(await screen.findByRole("region", { name: "What should your agents never do?" })).toBeTruthy();
    expect(cli.argsOf().some((a) => a.startsWith("rules show"))).toBe(false);
  });

  it("explains an empty review", async () => {
    const iso = vi.spyOn(Date.prototype, "toISOString").mockReturnValue(AS_OF);
    renderWith(<ReviewWeek since="7d" />, fakeCli({ [`review --since 7d --as-of ${AS_OF}`]: { lines: [doc({ window: "7 days", rules: [], page: pageInfo(0) })] } }));
    iso.mockRestore();
    expect(await screen.findByText("No rule activity")).toBeTruthy();
  });

  it("keeps unactionable failures informational without hiding their diagnostic", async () => {
    const findings = [
      { id: "report.login", area: "report", severity: "ok", summary: "login: not logged in" },
      { id: "report.scanner", area: "report", severity: "error", summary: "scanner: NOT RUNNING" },
    ];
    renderWith(<Health />, fakeCli({ doctor: { lines: [doc({ findings })] } }));
    // Nothing here has a fix, so nothing is counted as one to fix; the failure stays visible.
    const card = await screen.findByRole("region", { name: "Worth a look" });
    expect(card.textContent).toContain("scanner");
    expect(card.textContent).toContain("NOT RUNNING");
    expect(card.textContent).not.toContain("login");
    expect(screen.queryByText(/to Fix/)).toBeNull();
    fireEvent.click(within(card).getByRole("button", { name: "Show 1 passed check" }));
    expect(within(card).getByText("not logged in")).toBeTruthy();
  });

  it("draws no install banner when there is nothing to say", async () => {
    const quiet: InstallView = { report: { decision: { action: "current" }, bundled_version: "1.0.0", installed_version: "1.0.0",
      cli_path: "/Users/dev/.local/bin/openbox", replaced: false, confirm_installed: false }, error: null, reinit_errors: [] };
    const cli = fakeCli({ status });
    const platform = fakePlatform(cli, { installStatus: vi.fn(async () => quiet) });
    const { container } = renderWith(<InstallBanner />, cli, platform);
    await waitFor(() => expect(platform.installStatus).toHaveBeenCalled());
    await new Promise((r) => setTimeout(r, 0));
    expect(container.innerHTML).toBe("");
  });
});
