// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { InstallView } from "../platform/types";
import { STATUS, doc, ev, fail, fakeCli, fakePlatform, ok, renderWith } from "../testing/harness";
import InstallBanner from "./InstallBanner";

const view = (over: Partial<InstallView>): InstallView => ({
  report: {
    decision: { action: "current" },
    bundled_version: "1.2.0",
    installed_version: "1.2.0",
    cli_path: "/Users/dev/.local/bin/openbox",
    replaced: false,
    confirm_installed: false,
  },
  error: null,
  reinit_errors: [],
  ...over,
});

const mismatch = { ...STATUS, hook_cli_path: "/opt/old/openbox", hook_cli_current: false };
const current = { ...STATUS, hook_cli_current: true };
const moveButton = { name: "Move hooks to this app's copy" };

describe("InstallBanner", () => {
  it("asks for a helper upgrade without forcing a newer installation to be replaced", async () => {
    const cli = fakeCli({ status: { lines: [doc(current)] } });
    const updateProviderCli = vi.fn(async () => view({}));
    const platform = fakePlatform(cli, {
      installStatus: vi.fn(async () => view({ report: null, provider_runtime_update: "required" })),
      updateProviderCli,
    });
    renderWith(<InstallBanner />, cli, platform);
    const update = await screen.findByRole("button", { name: "Update Helper" });
    expect(updateProviderCli).not.toHaveBeenCalled();
    fireEvent.click(update);
    await waitFor(() => expect(screen.queryByRole("button", { name: "Update Helper" })).toBeNull());
    expect(updateProviderCli).toHaveBeenCalledTimes(1);
    expect(platform.useBundledCli).not.toHaveBeenCalled();
  });

  it("offers this app's version when a newer CLI is installed, after confirming", async () => {
    const cli = fakeCli({ status: { lines: [doc(mismatch)] } });
    const newer = view({ report: { ...view({}).report!, decision: { action: "installed_newer" }, installed_version: "1.3.0" } });
    const platform = fakePlatform(cli, { installStatus: vi.fn(async () => newer) });
    renderWith(<InstallBanner />, cli, platform);
    expect(await screen.findByText(/A newer OpenBox helper is installed \(1.3.0\)/)).toBeTruthy();
    await waitFor(() => expect(cli.argsOf()).toContain("status --summary"));
    expect(screen.queryByRole("button", moveButton)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Use this app's version" }));
    expect(platform.useBundledCli).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Replace with 1.2.0" }));
    await waitFor(() => expect(platform.useBundledCli).toHaveBeenCalled());
  });

  it("moves governed tools in their own modes, then verifies the hook path again", async () => {
    const list = { ...mismatch, tools: [
      { provider: "claude-code", installed: true, selected: true, governed: true, mode: "standalone" },
      { provider: "codex", installed: true, selected: true, governed: true, mode: "cloud" },
    ] };
    let moved = false;
    const cli = fakeCli({
      status: () => ({ lines: [doc(moved ? current : list)] }),
      "init --provider claude-code --standalone": ok(),
      "init --provider codex": () => { moved = true; return ok(); },
    });
    const platform = fakePlatform(cli, { installStatus: vi.fn(async () => view({})) });
    renderWith(<InstallBanner />, cli, platform);
    fireEvent.click(await screen.findByRole("button", moveButton));
    await waitFor(() => expect(screen.queryByRole("button", moveButton)).toBeNull());
    expect(cli.argsOf()).toEqual(["status --summary", "status --summary", "init --provider claude-code --standalone", "init --provider codex", "status --summary"]);
  });

  it("moves the next tool's hooks only after an administrator approves the administrator-owned ones", async () => {
    const plan = "/Users/dev/.openbox/admin/plan-hooks.json";
    const list = { ...mismatch, tools: [
      { provider: "claude-code", installed: true, selected: true, governed: true, mode: "standalone" },
      { provider: "codex", installed: true, selected: true, governed: true, mode: "cloud" },
    ] };
    let moved = false;
    const cli = fakeCli({
      status: () => ({ lines: [doc(moved ? current : list)] }),
      "init --provider claude-code --standalone": { lines: [ev("step", { name: "managed_hooks", status: "needs_admin", plan, tools: ["claude-code"] }), ev("result", { ok: true, pending_admin: true })] },
      "init --provider codex": () => { moved = true; return ok(); },
      [`admin-apply --plan ${plan}`]: ok(),
      [`admin-finalize --plan ${plan}`]: ok({ confirmed: true }),
    });
    const platform = fakePlatform(cli, { installStatus: vi.fn(async () => view({})) });
    renderWith(<InstallBanner />, cli, platform);
    fireEvent.click(await screen.findByRole("button", moveButton));
    const dialog = await screen.findByRole("dialog", { name: platform.strings.adminTitle });
    expect(cli.argsOf()).not.toContain("init --provider codex");
    fireEvent.click(within(dialog).getByRole("button", { name: "Continue" }));
    await waitFor(() => expect(screen.queryByRole("button", moveButton)).toBeNull());
    const args = cli.argsOf();
    expect(args.indexOf(`admin-finalize --plan ${plan}`)).toBeLessThan(args.indexOf("init --provider codex"));
  });

  it("rechecks before moving hooks when another process has already fixed them", async () => {
    const cli = fakeCli({ status: [{ lines: [doc(mismatch)] }, { lines: [doc(current)] }] });
    renderWith(<InstallBanner />, cli, fakePlatform(cli, { installStatus: vi.fn(async () => view({})) }));
    fireEvent.click(await screen.findByRole("button", moveButton));
    await waitFor(() => expect(screen.queryByRole("button", moveButton)).toBeNull());
    expect(cli.argsOf()).toEqual(["status --summary", "status --summary", "status --summary"]);
  });

  it("keeps the move available when init succeeded but the hooks still use another CLI", async () => {
    const cli = fakeCli({ status: { lines: [doc(mismatch)] }, "init --provider codex --standalone": ok() });
    renderWith(<InstallBanner />, cli, fakePlatform(cli, { installStatus: vi.fn(async () => view({})) }));
    fireEvent.click(await screen.findByRole("button", moveButton));
    await waitFor(() => {
      expect(cli.argsOf().at(-2)).toBe("init --provider codex --standalone");
      expect(screen.getByRole<HTMLButtonElement>("button", moveButton).disabled).toBe(false);
    });
  });

  it.each([
    { ...mismatch, hook_cli_path: "" },
    { ...current, hook_cli_path: "/home/dev/.claude/plugins/openbox-observe/bin/openbox" },
    { ...mismatch, tools: [] },
  ])("requires an audited mismatch and a governed tool", async (status) => {
    const cli = fakeCli({ status: { lines: [doc(status)] } });
    renderWith(<InstallBanner />, cli, fakePlatform(cli, { installStatus: vi.fn(async () => view({})) }));
    await waitFor(() => expect(cli.argsOf()).toContain("status --summary"));
    expect(screen.queryByRole("button", moveButton)).toBeNull();
  });

  it("refreshes a pre-install status when the native installer finishes", async () => {
    const cli = fakeCli({ status: [{ lines: [doc(mismatch)] }, { lines: [doc(current)] }] });
    let publish!: (v: InstallView) => void;
    const platform = fakePlatform(cli, {
      installStatus: vi.fn(async () => view({})),
      onInstallStatus: async (listener) => { publish = listener; return () => undefined; },
    });
    renderWith(<InstallBanner />, cli, platform);
    await screen.findByRole("button", moveButton);
    await act(async () => publish(view({})));
    await waitFor(() => expect(screen.queryByRole("button", moveButton)).toBeNull());
    expect(cli.argsOf()).toEqual(["status --summary", "status --summary"]);
  });

  it("shows install and migrate failures", async () => {
    const cli = fakeCli({ status: { lines: [doc(mismatch)] }, "init --provider codex --standalone": fail("failed", "codex settings are managed") });
    const platform = fakePlatform(cli, {
      installStatus: vi.fn(async () => view({ error: "cannot write ~/.local/bin" })),
    });
    renderWith(<InstallBanner />, cli, platform);
    expect((await screen.findByRole("alert")).textContent).toContain("cannot write ~/.local/bin");
    fireEvent.click(await screen.findByRole("button", moveButton));
    await waitFor(() => expect(screen.getAllByRole("alert").some((a) => a.textContent?.includes("managed"))).toBe(true));
  });
});
