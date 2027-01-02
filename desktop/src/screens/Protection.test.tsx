// @vitest-environment jsdom
import { cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { STATUS_SUMMARY_ARGS, useDocument } from "../app-context";
import { isStatus, type StatusDoc } from "../cli/types";
import { macosStrings } from "../platform/macos/strings";
import { STATUS, doc, ev, fail, fakeAgentDownloads, fakeCli, fakePlatform, fakeShell, inShell, ok, renderWith } from "../testing/harness";
import Protection, { protectionIndicatorOf, type ProtectionTab } from "./Protection";
import { MOVE_HOOKS_LABEL, MOVE_HOOKS_NOTE } from "../ui/sections";

afterEach(cleanup);
beforeEach(() => localStorage.clear());

function Host({ status = STATUS, start = "agents", onOpenSettings = vi.fn() }: { status?: StatusDoc; start?: ProtectionTab; onOpenSettings?: (pane?: string) => void }) {
  const [tab, setTab] = useState<ProtectionTab>(start);
  return inShell(<Protection status={status} tab={tab} onTabChange={setTab} standalone />, fakeShell({ openSettings: onOpenSettings }));
}
const card = (title: string) => screen.getByRole("region", { name: title });
const row = (region: HTMLElement, name: string) => within(region).getByText(name).closest('[data-slot="setting-row"]') as HTMLElement;

describe("Protection", () => {
  it.each([false, true])("keeps the installed CLI selected when a fallback is present or downloaded (present=%s)", async (present) => {
    const downloads = fakeAgentDownloads();
    const status: StatusDoc = { ...STATUS, tools: [{ provider: "codex", installed: true, selected: true,
      governed: true, runtime_source: "external-verified", runtime_version: "0.180.0-alpha.5.1", sign_in: "signed_in" }] };
    const cli = fakeCli({
      status: { lines: [doc({ ...status })] },
      "setup runtime": { lines: [doc({ installed: present, version: "0.172.0", size: 180_000_000, state: present ? "ready" : "missing" })] },
    });
    renderWith(<Host status={status} />, cli, fakePlatform(cli, { agentDownloads: downloads.bridge }));
    const label = /Using your installed Codex 0\.180\.0-alpha\.5\.1/;
    expect(await screen.findByText(label)).toBeTruthy();
    expect(downloads.bridge.start).not.toHaveBeenCalled();
    if (present) {
      expect(screen.queryByRole("button", { name: /fallback|Use Catalyst’s verified copy/ })).toBeNull();
    } else {
      fireEvent.click(await screen.findByRole("button", { name: "Download fallback for Codex" }));
      expect(downloads.bridge.start).toHaveBeenCalledExactlyOnceWith("codex");
      expect(await screen.findByRole("progressbar")).toBeTruthy();
      expect(screen.getByText(label)).toBeTruthy();
    }
  });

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
    expect(protectionIndicatorOf(attention)).toEqual({ tone: "warn", label: "Needs attention: Finish relay setup", reason: "Finish relay setup" });
    expect(protectionIndicatorOf(danger)).toEqual({ tone: "error", label: "Checks stopped: Codex is not protected", reason: "Codex is not protected" });
    expect(protectionIndicatorOf(unselectedMuse)).toBeNull();
  });

  it("warns while Catalyst is paused, and while protection is changing", () => {
    expect(protectionIndicatorOf({ ...STATUS, protection_lifecycle: "paused", health: "paused" })).toEqual({ tone: "warn", label: "Catalyst is paused. Resume it in Settings.", reason: "Catalyst is paused. Resume it in Settings." });
    expect(protectionIndicatorOf({ ...STATUS, protection_lifecycle: "pausing" })).toEqual(expect.objectContaining({ tone: "warn", label: "Catalyst needs your attention in Settings" }));
    // The document can't tell a Resume that failed from one still running, so it says neither.
    expect(protectionIndicatorOf({ ...STATUS, protection_lifecycle: "resuming" })).toEqual({ tone: "warn", label: "Catalyst hasn’t resumed yet. Check it in Settings.", reason: "Catalyst hasn’t resumed yet. Some agents may still run without checks." });
    expect(protectionIndicatorOf({ ...STATUS, protection_lifecycle: "recovery_required" })?.reason).toBe("Catalyst needs recovery. Some agents may run without checks.");
  });

  it("is one page: Manage agents in the toolbar, then Agents, Security Check and Diagnostics, with no tabs or subtitle", async () => {
    const settings = vi.fn();
    renderWith(<Host onOpenSettings={settings} />, fakeCli({ status: { lines: [doc(STATUS)] }, doctor: { lines: [doc({ findings: [] })] } }));
    const toolbar = screen.getByRole("banner");
    expect(within(toolbar).getByRole("heading", { name: "Agents" })).toBeTruthy();
    expect(toolbar.querySelector('[data-slot="toolbar-subtitle"]')).toBeNull();
    expect(screen.queryAllByRole("tab")).toEqual([]);
    expect(screen.getAllByRole("heading", { level: 3 }).map((h) => h.textContent)).toEqual(expect.arrayContaining(["Agents", "Security Check", "Rule review", "Diagnostics"]));
    fireEvent.click(within(toolbar).getByRole("button", { name: "Manage agents" }));
    expect(settings).toHaveBeenCalledWith("codex");
  });

  it("opens Diagnostics as its own page, with Back to Agents", async () => {
    renderWith(<Host />, fakeCli({ status: { lines: [doc(STATUS)] }, doctor: { lines: [doc({ findings: [] })] } }));
    fireEvent.click(within(card("Diagnostics")).getByRole("button", { name: "Open diagnostics" }));
    expect(within(screen.getByRole("banner")).getByRole("heading", { name: "Diagnostics" })).toBeTruthy();
    expect(await screen.findByRole("heading", { name: "All checks passed" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Back" }));
    expect(within(screen.getByRole("banner")).getByRole("heading", { name: "Agents" })).toBeTruthy();
  });

  it("keeps the built-in checks' settings, with what they do in one line, on a page of their own", async () => {
    renderWith(<Host start="checks" />, fakeCli({ status: { lines: [doc(STATUS)] } }));
    expect(within(screen.getByRole("banner")).getByRole("heading", { name: "Built-in checks" })).toBeTruthy();
    expect(screen.getByText(/^Most warn you, for example about downloaded scripts\. Change them in Settings › Safety checks\.$/)).toBeTruthy();
  });

  it("shows Security Check's three areas, each with its result, and what it reads", async () => {
    renderWith(<Host />, fakeCli({}));
    const check = card("Security Check");
    expect(within(check).getByRole("button", { name: "Run Security Check" })).toBeTruthy();
    for (const [title, line] of ([["Agent settings", "Permissions and automatic commands"], ["Instructions and skills", "Directions that could lead your agent off task"], ["Connected tools", "Unexpected commands or requests for access"]] as const)) {
      const r = row(check, title);
      expect(within(r).getByText(line)).toBeTruthy();
      expect(within(r).getByText("Not run yet")).toBeTruthy();
    }
    expect(within(check).getByText("Checks agent settings, instructions and connected tools on this Mac. It is not a full code or malware audit.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Refresh/ })).toBeNull();
    expect(screen.queryByRole("region", { name: "Live monitor" })).toBeNull();
  });

  it("lists every agent with its checks badge and the line under it, and offers Set up to one not connected", () => {
    const cli = fakeCli({});
    const settings = vi.fn();
    renderWith(<Host onOpenSettings={settings} />, cli);
    const codex = row(card("Agents"), "Codex");
    expect(within(codex).getByText("Checks on")).toBeTruthy();
    fireEvent.click(within(codex).getByRole("button", { name: "Settings" }));
    expect(settings).toHaveBeenCalledWith("codex");
    const claude = row(card("Agents"), "Claude Code");
    expect(within(claude).getByText("Not connected")).toBeTruthy();
    expect(within(claude).getByText("Off")).toBeTruthy();
    expect(within(claude).getByRole("button", { name: "Set up" })).toBeTruthy();
    // Showing the agents changes nothing.
    expect(cli.calls).toEqual([]);
  });

  it("protects an agent through init", async () => {
    const cli = fakeCli({ "init --provider claude-code --standalone": ok(), status: { lines: [doc({ ...STATUS, tools: STATUS.tools.map(t => ({ ...t, governed: true })) })] } });
    const { platform } = renderWith(<Host />, cli);
    fireEvent.click(within(row(card("Agents"), "Claude Code")).getByRole("button", { name: "Set up" }));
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
    const trigger = screen.getByRole("button", { name: "Verify" });
    fireEvent.click(trigger);
    const dialog = screen.getByRole("dialog", { name: "Check Codex is working with Catalyst" });
    expect(within(dialog).getByText(/^Start a new chat in this folder\. Catalyst shows it here as soon as it sees the agent’s first action\.$/)).toBeTruthy();
    // Codex runs OpenBox's administrator-owned hooks without a trust step, so the test asks for none.
    expect(dialog.textContent).not.toMatch(/\/hooks|Trust/);
    fireEvent.click(within(dialog).getByRole("button", { name: "Use Catalyst’s copy" }));
    expect(await within(dialog).findByText(/Waiting for a fresh action from Catalyst’s copy/)).toBeTruthy();
    expect(bundledSessions.launch).toHaveBeenCalledWith("codex", null, false);
    await waitFor(() => expect(bundledSessions.status).toHaveBeenCalledWith("test-attempt"));
    expect(within(dialog).queryByText("Catalyst can see Codex")).toBeNull();
    bundledSessions.status.mockResolvedValue({ verified: true, session_id: "fresh-session" });
    fireEvent.focus(window);
    expect(await within(dialog).findByText("Catalyst can see Codex")).toBeTruthy();
    expect(within(dialog).getByText("Catalyst checked an action from Catalyst’s copy.")).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    expect(screen.queryByText("Catalyst can see Codex")).toBeNull();
    expect(bundledSessions.cancel).not.toHaveBeenCalled();
    await waitFor(() => expect(document.activeElement).toBe(trigger));
  });

  it.each([["claude-code", "Claude Code"], ["codex", "Codex"], ["muse", "Muse Code"]])("says what %s last did, dropping what is unknown", (provider, name) => {
    const status: StatusDoc = { ...STATUS, tools: [{ provider, installed: true, selected: true, governed: true, hooks_state: "managed", coverage: {
      schema_version: 1, provider_version: null, capabilities: [{ key: "tool_gate", supported: true }],
      hooks: { state: "observed", source: "local_trace", observed_at: "2026-11-15T17:00:00Z" },
      goal: { state: "observed", mode: "notify", source: "user", observed_at: "2026-11-15T17:00:00Z", session_id: "test-session" },
      outcomes: { state: "unreported", source: "provider_capability_profile" }, sandbox: { state: "unknown", source: "not_recorded" },
    } }] };
    renderWith(<Host status={status} />, fakeCli({}));
    const agent = row(card("Agents"), name);
    const facts = agent.textContent ?? "";
    expect(facts).toMatch(new RegExp(`${name}\\s*Locked · Last seen .+ · Goal checks: Warn`));
    // The limit is a line of its own that wraps, and a screen reader hears whose it is.
    const limit = within(agent).getByText(/^Catalyst can’t see what this agent’s actions returned$/);
    expect(limit.className).not.toMatch(/truncate/);
    expect(limit.textContent).toBe(`${name}: Catalyst can’t see what this agent’s actions returned`);
    expect(within(agent).getByText(/^Locked · Last seen/).textContent).not.toContain("can’t see");
    expect(facts).not.toContain("Administrator-owned");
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
      summary: "codex's Catalyst hooks are still in your own settings; move them to the administrator-owned file (one administrator prompt)",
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
    const codex = row(await screen.findByRole("region", { name: "Agents" }), "Codex");
    expect(within(codex).getByText("Needs attention")).toBeTruthy();
    expect(codex.textContent).toContain(MOVE_HOOKS_NOTE);
    expect(within(codex).getByRole("button", { name: "Settings" })).toBeTruthy();
    fireEvent.click(within(codex).getByRole("button", { name: MOVE_HOOKS_LABEL }));
    const dialog = await screen.findByRole("dialog", { name: macosStrings.adminTitle });
    expect(dialog.textContent).toContain(macosStrings.hooksAdmin.explain);
    expect(dialog.textContent).not.toMatch(/system proxy|keychain/i);
    fireEvent.click(within(dialog).getByRole("button", { name: "Continue" }));
    await waitFor(() => expect(within(card("Agents")).queryByRole("button", { name: MOVE_HOOKS_LABEL })).toBeNull());
    expect(cli.argsOf().filter((a) => !a.startsWith("status"))).toEqual(["init --provider codex --standalone", `admin-apply --plan ${plan}`, `admin-finalize --plan ${plan}`]);
    expect(row(card("Agents"), "Codex").textContent).not.toContain("Administrator-owned");
  });

  it.each([
    ["managed", null, null],
    ["user_level", null, "Muse Code has no administrator-owned settings on this Mac, so its hooks are in your own settings."],
    // An older CLI's Codex trust states, and none at all: protected, with nothing about trusting hooks.
    ["ok", null, null],
    ["needs-review", null, null],
    ["not-loaded", null, null],
    [undefined, null, null],
  ] as const)("lists an agent whose hooks are %s as Protected, saying where they are", (hooks_state, fact, note) => {
    const status: StatusDoc = { ...STATUS, tools: [{ provider: "muse", installed: true, selected: true, governed: true, hooks_state }] };
    renderWith(<Host status={status} />, fakeCli({}));
    const muse = row(card("Agents"), "Muse Code");
    expect(within(muse).queryByText(/Needs/)).toBeNull();
    expect(within(muse).getByText("Checks on")).toBeTruthy();
    expect(within(muse).queryByRole("button", { name: MOVE_HOOKS_LABEL })).toBeNull();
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
    fireEvent.click(within(row(card("Agents"), "Claude Code")).getByRole("button", { name: "Set up" }));
    const note = await screen.findByRole("alert");
    expect(within(note).getByText("Setting up Catalyst needs an administrator")).toBeTruthy();
    expect(within(note).getAllByRole("listitem")).toHaveLength(2);
    expect(note.textContent).not.toContain(message);
  });

  it("offers Set up again for a selected agent whose protection is off", () => {
    const off: StatusDoc = { ...STATUS, tools: [{ provider: "codex", installed: true, selected: true, governed: false }] };
    renderWith(<Host status={off} />, fakeCli({}));
    const codex = row(card("Agents"), "Codex");
    expect(within(codex).getByText("Off")).toBeTruthy();
    expect(within(codex).getByRole("button", { name: "Set up" })).toBeTruthy();
  });

  it("lists what needs attention, and opens Diagnostics for a problem outside the agents", async () => {
    const status: StatusDoc = { ...STATUS, health: "warn", health_reasons: [{ code: "system_proxy.admin_pending", severity: "attention", subject: "system_proxy", summary: "Finish the administrator step", action: { type: "navigate", destination: "protection" } }] };
    renderWith(<Host status={status} />, fakeCli({ doctor: { lines: [doc({ findings: [] })] } }));
    fireEvent.click(within(card("Needs attention")).getByRole("button", { name: "Open diagnostics" }));
    expect(within(screen.getByRole("banner")).getByRole("heading", { name: "Diagnostics" })).toBeTruthy();
  });

  it("badges every protected agent Paused while Catalyst is paused, and offers no Verify", () => {
    const status: StatusDoc = { ...STATUS, protection_lifecycle: "paused", tools: [{ provider: "codex", installed: true, selected: true, governed: true, runtime_source: "bundled", sign_in: "signed_in", hooks_state: "managed" }, { provider: "muse", installed: true, selected: false, governed: true }] };
    const cli = fakeCli({ status: { lines: [doc(status as unknown as Record<string, unknown>)] } });
    const bundledSessions = { launch: vi.fn(), status: vi.fn(), restart: vi.fn(), cancel: vi.fn() };
    renderWith(<Host status={status} />, cli, fakePlatform(cli, { bundledSessions }));
    expect(within(row(card("Agents"), "Muse Code")).getByText("Paused")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Verify" })).toBeNull();
  });

});

describe("Rule review", () => {
  it("shows the CLI's scored denominator and asks before recording a disputed interruption", async () => {
    const { default: golden } = await import("../cli/__fixtures__/checks__review.json.golden?raw");
    const id = JSON.parse(golden).items[0].decision_id;
    const feedback = `checks wrong ${id}`;
    const cli = fakeCli({
      "checks review": { lines: [golden.trim()] },
      [feedback]: ok({ text: "OpenBox: marked wrong. The answer stays local." }),
    });
    renderWith(<Host />, cli);
    fireEvent.click(within(card("Rule review")).getByRole("button", { name: "Open rule review" }));
    expect(within(screen.getByRole("banner")).getByRole("heading", { name: "Rule review" })).toBeTruthy();
    expect(await screen.findByText("2 scored · 1 missed")).toBeTruthy();
    expect(screen.getByText("50.0%")).toBeTruthy();
    expect(screen.getByText("Jev was busy · 1")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Mark rule wrong…" }));
    expect(cli.argsOf()).not.toContain(feedback);
    const dialog = await screen.findByRole("dialog");
    expect(dialog.textContent).toContain("does not change the check’s mode");
    fireEvent.click(within(dialog).getByRole("button", { name: "Mark as wrong" }));
    await waitFor(() => expect(cli.argsOf()).toContain(feedback));
    expect(await screen.findByRole("dialog", { name: "Marked wrong" })).toBeTruthy();
  });

  it("shows record-only risks without offering interruption feedback", async () => {
    const { default: golden } = await import("../cli/__fixtures__/checks__review.json.golden?raw");
    const view = JSON.parse(golden);
    view.items[0].action = "record";
    view.items[0].jev = "risk";
    delete view.items[0].occurrence_id;
    const cli = fakeCli({ "checks review": { lines: [JSON.stringify(view)] } });
    renderWith(<Host start="review" />, cli);
    expect(await screen.findByText(/Recorded only · Jev assessed a risk/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Mark rule wrong…" })).toBeNull();
  });

  it("distinguishes absent coverage from agreement", async () => {
    const cli = fakeCli({ "checks review": { lines: [doc({
      items: [], total_items: 0, miss_reasons: { no_spare_stream: 2, no_worker: 1 },
      rows: [{ row_id: "clean", agreed: 0, disagreed: 0, missed: 3, agreement_rate: null }],
    })] } });
    renderWith(<Host start="review" />, cli);
    expect(await screen.findByText("No scored decisions yet")).toBeTruthy();
    expect(screen.getByText("No spare scorer was ready · 2")).toBeTruthy();
    expect(screen.getByText("Could not hand off to Jev · 1")).toBeTruthy();
    expect(screen.getByText("No scores")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Mark rule wrong…" })).toBeNull();
  });
});
