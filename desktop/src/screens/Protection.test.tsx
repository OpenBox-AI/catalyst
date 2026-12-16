// @vitest-environment jsdom
import { cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { STATUS_SUMMARY_ARGS, useDocument } from "../app-context";
import { isStatus, type StatusDoc } from "../cli/types";
import { macosStrings } from "../platform/macos/strings";
import { STATUS, doc, ev, fail, fakeAgentDownloads, fakeCli, fakePlatform, fakeShell, inShell, ok, renderWith } from "../testing/harness";
import Protection, { protectionIndicatorOf, type ProtectionTab } from "./Protection";

afterEach(cleanup);
beforeEach(() => localStorage.clear());

function Host({ status = STATUS, start = "agents", onOpenSettings = vi.fn() }: { status?: StatusDoc; start?: ProtectionTab; onOpenSettings?: (pane?: string) => void }) {
  const [tab, setTab] = useState<ProtectionTab>(start);
  return inShell(<Protection status={status} tab={tab} onTabChange={setTab} standalone />, fakeShell({ openSettings: onOpenSettings }));
}
const card = (title: string) => screen.getByRole("region", { name: title });
const row = (region: HTMLElement, name: string) => within(region).getByText(name).closest('[data-slot="setting-row"]') as HTMLElement;

describe("Protection", () => {
  it.each([["damaged", "Repair"], ["update_required", "Update"]] as const)("offers the same install to fix an agent marked %s", async (state, action) => {
    const downloads = fakeAgentDownloads();
    const status: StatusDoc = { ...STATUS, tools: [{ provider: "codex", installed: false, selected: true, governed: true, runtime_source: "bundled" }] };
    const cli = fakeCli({
      status: { lines: [doc({ ...status })] },
      "setup runtime": { lines: [doc({ installed: false, version: "1.0", size: 180_000_000, state })] },
    });
    renderWith(<Host status={status} />, cli, fakePlatform(cli, { agentDownloads: downloads.bridge }));
    expect(screen.queryByRole("button", { name: "Sign in to Codex" })).toBeNull();
    fireEvent.click(await screen.findByRole("button", { name: `${action} Codex` }));
    expect(downloads.bridge.start).toHaveBeenCalledExactlyOnceWith("codex");
    expect(await screen.findByRole("progressbar")).toBeTruthy();
  });

  it("derives its indicator only from structured attention and danger reasons", () => {
    const attention: StatusDoc = { ...STATUS, health: "warn", health_reasons: [{ code: "relay.pending", severity: "attention", subject: "relay", summary: "Finish relay setup", action: { type: "navigate", destination: "protection" } }] };
    const danger: StatusDoc = { ...STATUS, health: "error", health_reasons: [{ code: "provider.codex.hooks_missing", severity: "danger", subject: "codex", summary: "Codex is not protected", action: { type: "navigate", destination: "protection" } }] };
    const unselectedMuse: StatusDoc = { ...STATUS, tools: [...STATUS.tools, { provider: "muse", installed: true, selected: false, governed: false }], health_reasons: [] };
    expect(protectionIndicatorOf(attention)).toEqual({ tone: "warn", label: "Protection needs attention: Finish relay setup" });
    expect(protectionIndicatorOf(danger)).toEqual({ tone: "error", label: "Protection failure: Codex is not protected" });
    expect(protectionIndicatorOf(unselectedMuse)).toBeNull();
  });

  it("warns while OpenBox is paused, and while protection is changing", () => {
    expect(protectionIndicatorOf({ ...STATUS, protection_lifecycle: "paused", health: "paused" })).toEqual({ tone: "warn", label: "OpenBox is paused. Resume it in Settings." });
    expect(protectionIndicatorOf({ ...STATUS, protection_lifecycle: "pausing" })).toEqual({ tone: "warn", label: "OpenBox protection needs review in Settings" });
  });

  it("has its title in the toolbar and three tabs tied to one panel, with no subtitle", async () => {
    renderWith(<Host />, fakeCli({ status: { lines: [doc(STATUS)] }, doctor: { lines: [doc({ findings: [] })] } }));
    const toolbar = screen.getByRole("banner");
    expect(within(toolbar).getByRole("heading", { name: "Protection" })).toBeTruthy();
    expect(toolbar.querySelector('[data-slot="toolbar-subtitle"]')).toBeNull();
    expect(screen.getAllByRole("tab").map((tab) => tab.textContent)).toEqual(["Agents", "Scan", "Diagnostics"]);
    expect(screen.getByRole("tabpanel").getAttribute("aria-labelledby")).toBe(screen.getByRole("tab", { name: "Agents" }).id);
    fireEvent.click(screen.getByRole("tab", { name: "Diagnostics" }));
    expect(screen.getByRole("tab", { name: "Diagnostics" }).getAttribute("aria-selected")).toBe("true");
    expect(screen.getByRole("tabpanel").getAttribute("aria-labelledby")).toBe(screen.getByRole("tab", { name: "Diagnostics" }).id);
    expect(await screen.findByRole("heading", { name: "All Checks Passed" })).toBeTruthy();
  });

  it("moves and activates tabs with arrow keys", async () => {
    renderWith(<Host />, fakeCli({ status: { lines: [doc(STATUS)] }, doctor: { lines: [doc({ findings: [] })] } }));
    const agents = screen.getByRole("tab", { name: "Agents" });
    agents.focus();
    fireEvent.keyDown(agents, { key: "ArrowRight" });
    const scan = screen.getByRole("tab", { name: "Scan" });
    // Radix moves focus a task after the key press; the tab it lands on is selected.
    await waitFor(() => expect(document.activeElement).toBe(scan));
    expect(scan.getAttribute("aria-selected")).toBe("true");
  });

  it("lists protected agents, with a badge only when one differs, and the agents not protected yet", () => {
    const cli = fakeCli({});
    const settings = vi.fn();
    renderWith(<Host onOpenSettings={settings} />, cli);
    const codex = row(card("Protected"), "Codex");
    expect(within(codex).queryByText("Protected")).toBeNull();
    fireEvent.click(within(codex).getByRole("button", { name: "Settings" }));
    expect(settings).toHaveBeenCalledWith("codex");
    expect(within(row(card("Not Protected"), "Claude Code")).getByRole("button", { name: "Protect" })).toBeTruthy();
    // Showing the agents changes nothing.
    expect(cli.calls).toEqual([]);
  });

  it("protects an agent through init", async () => {
    const cli = fakeCli({ "init --provider claude-code --standalone": ok(), status: { lines: [doc({ ...STATUS, tools: STATUS.tools.map(t => ({ ...t, governed: true })) })] } });
    const { platform } = renderWith(<Host />, cli);
    fireEvent.click(within(row(card("Not Protected"), "Claude Code")).getByRole("button", { name: "Protect" }));
    await waitFor(() => expect(platform.track).toHaveBeenCalledExactlyOnceWith("agent_protected", { provider: "claude-code" }));
  });

  it("requires a correlated session ID before showing bundled protection proof", async () => {
    const status: StatusDoc = { ...STATUS, tools: [{ provider: "codex", installed: true, selected: true, governed: true,
      runtime_source: "bundled", sign_in: "signed_in", hooks_state: "managed" }] };
    const cli = fakeCli({ status: { lines: [doc(status as unknown as Record<string, unknown>)] } });
    const bundledSessions = {
      launch: vi.fn(async () => ({ attempt: "test-attempt", workspace: "/test-workspace" })),
      status: vi.fn().mockResolvedValue({ verified: true }),
      restart: vi.fn(async () => undefined),
      cancel: vi.fn(async () => undefined),
    };
    renderWith(<Host status={status} />, cli, fakePlatform(cli, { bundledSessions }));
    const trigger = screen.getByRole("button", { name: "Verify Protection" });
    fireEvent.click(trigger);
    const dialog = screen.getByRole("dialog", { name: "Verify Codex protection" });
    expect(within(dialog).getByText(/fresh hook event from a new session/)).toBeTruthy();
    // Codex runs OpenBox's administrator-owned hooks without a trust step, so the test asks for none.
    expect(dialog.textContent).not.toMatch(/\/hooks|Trust/);
    fireEvent.click(within(dialog).getByRole("button", { name: "Start Bundled Session" }));
    expect(await within(dialog).findByText(/Waiting for the bundled session/)).toBeTruthy();
    expect(bundledSessions.launch).toHaveBeenCalledWith("codex", null, false);
    await waitFor(() => expect(bundledSessions.status).toHaveBeenCalledWith("test-attempt"));
    expect(within(dialog).queryByText("Protection verified")).toBeNull();
    bundledSessions.status.mockResolvedValue({ verified: true, session_id: "fresh-session" });
    fireEvent.focus(window);
    expect(await within(dialog).findByText("Protection verified")).toBeTruthy();
    expect(within(dialog).getByText("OpenBox received a hook event from the bundled session.")).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    expect(screen.queryByText("Protection verified")).toBeNull();
    expect(bundledSessions.cancel).not.toHaveBeenCalled();
    await waitFor(() => expect(document.activeElement).toBe(trigger));
  });

  it("says what each protected agent last did, dropping what is unknown", () => {
    const status: StatusDoc = { ...STATUS, tools: [{ provider: "codex", installed: true, selected: true, governed: true, hooks_state: "managed", coverage: {
      schema_version: 1, provider_version: null, capabilities: [{ key: "tool_gate", supported: true }],
      hooks: { state: "observed", source: "local_trace", observed_at: "2026-11-15T17:00:00Z" },
      goal: { state: "observed", mode: "notify", source: "user", observed_at: "2026-11-15T17:00:00Z", session_id: "test-session" },
      outcomes: { state: "unreported", source: "provider_capability_profile" }, sandbox: { state: "unknown", source: "not_recorded" },
    } }] };
    renderWith(<Host status={status} />, fakeCli({}));
    const facts = row(card("Protected"), "Codex").textContent ?? "";
    expect(facts).toMatch(/Administrator-owned · Last seen .+ · Goal checks: Warn · Doesn't report tool results/);
    expect(facts).not.toMatch(/Unknown|test-session|Sandbox/);
  });

  it("keeps asking to move Codex's hooks to administrator-owned settings, and moves them with one administrator step", async () => {
    function LiveHost() {
      const { doc } = useDocument(STATUS_SUMMARY_ARGS, isStatus);
      return doc && <Host status={doc} />;
    }
    const plan = "/Users/dev/.openbox/admin/plan-hooks.json";
    const tool = { provider: "codex", installed: true, selected: true, governed: true };
    const toMove = { ...STATUS, health: "warn", tools: [{ ...tool, hooks_state: "needs_migration" }], health_reasons: [{
      code: "provider.codex.hooks_needs_admin_install", severity: "attention", subject: "codex",
      summary: "codex's OpenBox hooks are still in your own settings; move them to the administrator-owned file (one administrator prompt)",
      action: { type: "cli", argv: ["init", "--json", "--provider", "codex", "--standalone"] },
    }] };
    const moved = { ...STATUS, tools: [{ ...tool, hooks_state: "managed" }] };
    const cli = fakeCli({
      "status --summary": [{ lines: [doc(toMove)] }, { lines: [doc(moved)] }],
      "init --provider codex --standalone": {
        lines: [ev("step", { name: "managed_hooks", status: "needs_admin", plan, tools: ["codex"] }), ev("result", { ok: true, pending_admin: true })],
      },
      [`admin-apply --plan ${plan}`]: ok(),
      [`admin-finalize --plan ${plan}`]: ok({ confirmed: true }),
    });
    renderWith(<LiveHost />, cli);
    const codex = row(await screen.findByRole("region", { name: "Protected" }), "Codex");
    expect(within(codex).getByText("Needs Attention")).toBeTruthy();
    expect(codex.textContent).toContain("In your own settings");
    expect(codex.textContent).toContain("takes one administrator prompt; the current hooks keep working until then.");
    expect(within(codex).getByRole("button", { name: "Settings" })).toBeTruthy();
    fireEvent.click(within(codex).getByRole("button", { name: "Move to Administrator Install" }));
    const dialog = await screen.findByRole("dialog", { name: macosStrings.adminTitle });
    expect(dialog.textContent).toContain(macosStrings.hooksAdmin.explain);
    expect(dialog.textContent).not.toMatch(/system proxy|keychain/i);
    fireEvent.click(within(dialog).getByRole("button", { name: "Continue" }));
    await waitFor(() => expect(within(card("Protected")).queryByRole("button", { name: "Move to Administrator Install" })).toBeNull());
    expect(cli.argsOf().filter((a) => !a.startsWith("status"))).toEqual(["init --provider codex --standalone", `admin-apply --plan ${plan}`, `admin-finalize --plan ${plan}`]);
    expect(row(card("Protected"), "Codex").textContent).toContain("Administrator-owned");
  });

  it.each([
    ["managed", "Administrator-owned", null],
    ["user_level", "In your own settings", "Muse Code has no administrator-owned settings on this Mac, so its hooks are in your own settings."],
    // An older CLI's Codex trust states, and none at all: protected, with nothing about trusting hooks.
    ["ok", null, null],
    ["needs-review", null, null],
    ["not-loaded", null, null],
    [undefined, null, null],
  ] as const)("lists an agent whose hooks are %s as Protected, saying where they are", (hooks_state, fact, note) => {
    const status: StatusDoc = { ...STATUS, tools: [{ provider: "muse", installed: true, selected: true, governed: true, hooks_state }] };
    renderWith(<Host status={status} />, fakeCli({}));
    const muse = row(card("Protected"), "Muse Code");
    expect(within(muse).queryByText(/Needs/)).toBeNull();
    expect(within(muse).queryByRole("button", { name: "Move to Administrator Install" })).toBeNull();
    if (fact) expect(muse.textContent).toContain(fact);
    if (note) expect(within(muse).getByText(note)).toBeTruthy();
    else expect(muse.textContent).not.toContain("your own settings");
    expect(document.body.textContent).not.toMatch(/Review Hooks|\/hooks|Verification pending/);
  });

  it("says installing hooks needs an administrator, with what to ask IT for, when this account can't approve it", async () => {
    const message = "installing OpenBox's hooks for claude-code needs an administrator: they go in files only an administrator can change, " +
      "so the agent cannot switch them off, and this account cannot approve that here. Ask IT for one of these: an administrator enters their " +
      "name and password at the OpenBox app's install prompt, or IT deploys OpenBox's managed hook files with your device-management tool. Nothing was changed";
    const cli = fakeCli({ "init --provider claude-code --standalone": fail("failed", message) });
    renderWith(<Host />, cli);
    fireEvent.click(within(row(card("Not Protected"), "Claude Code")).getByRole("button", { name: "Protect" }));
    const note = await screen.findByRole("alert");
    expect(within(note).getByText("Installing OpenBox's hooks needs an administrator")).toBeTruthy();
    expect(within(note).getAllByRole("listitem")).toHaveLength(2);
    expect(note.textContent).not.toContain(message);
  });

  it("offers Protect again for a selected agent whose protection is off", () => {
    const off: StatusDoc = { ...STATUS, tools: [{ provider: "codex", installed: true, selected: true, governed: false }] };
    renderWith(<Host status={off} />, fakeCli({}));
    const codex = row(card("Not Protected"), "Codex");
    expect(within(codex).getByText("Off")).toBeTruthy();
    expect(within(codex).getByRole("button", { name: "Protect" })).toBeTruthy();
  });

  it("lists what needs attention, and opens Diagnostics for a problem outside the agents", async () => {
    const status: StatusDoc = { ...STATUS, health: "warn", health_reasons: [{ code: "system_proxy.admin_pending", severity: "attention", subject: "system_proxy", summary: "Finish the administrator step", action: { type: "navigate", destination: "protection" } }] };
    renderWith(<Host status={status} />, fakeCli({ doctor: { lines: [doc({ findings: [] })] } }));
    fireEvent.click(within(card("Needs Attention")).getByRole("button", { name: "Open Diagnostics" }));
    expect(screen.getByRole("tab", { name: "Diagnostics" }).getAttribute("aria-selected")).toBe("true");
  });

  it("puts Scan This Mac in the toolbar on the Scan tab, and nothing to refresh anywhere", () => {
    renderWith(<Host start="scan" />, fakeCli({}));
    expect(within(screen.getByRole("banner")).getByRole("button", { name: "Scan This Mac" })).toBeTruthy();
    expect(screen.getByText("No scan yet")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Refresh/ })).toBeNull();
    expect(screen.queryByRole("region", { name: "Live monitor" })).toBeNull();
  });
});
