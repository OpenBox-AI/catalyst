// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { STATUS, doc, ev, fail, fakeCli, fakePlatform, mismatch, ok, renderWith } from "../testing/harness";
import { macosStrings } from "../platform/macos/strings";
import Tools, { useProtectAgents } from "./Tools";

const status = { lines: [doc(STATUS)] };
const governedAll = { lines: [doc({ ...STATUS, tools: STATUS.tools.map((t) => ({ ...t, selected: true, governed: true })) })] };

/** Codex with its hooks still in the developer's own settings, and the status reason that moves them. */
const codexToMove = {
  ...STATUS,
  tools: [{ provider: "codex", installed: true, selected: true, governed: true, hooks_state: "needs_migration" }],
  health: "warn",
  health_reasons: [{ code: "provider.codex.hooks_needs_admin_install", severity: "attention", subject: "codex",
    summary: "codex's OpenBox hooks are still in your own settings; move them to the administrator-owned file (one administrator prompt)",
    action: { type: "cli", argv: ["init", "--json", "--provider", "codex"] } }],
};

/** The CLI's message when this account cannot approve the hooks install (the terminal command it names is left out here). */
const NEEDS_ADMIN = "installing OpenBox's hooks for claude-code needs an administrator: they go in files only an administrator can change, " +
  "so the agent cannot switch them off, and this account cannot approve that here. Ask IT for one of these: an administrator enters " +
  "their name and password at the OpenBox app's install prompt (or runs the setup with you in this terminal), or IT deploys OpenBox's " +
  "managed hook files with your device-management tool (deployments/managed in the OpenBox release). Nothing was changed";
const DECLINED = "the administrator step was declined, so OpenBox's hooks were not installed for claude-code. " +
  "Nothing was changed; anything installed before keeps working. Run the same command again to retry";

describe("Tools", () => {
  it("keeps an installed but unselected provider neutral and available to protect", async () => {
    const tools = [{ provider: "muse", installed: true, selected: false, governed: false }];
    renderWith(<Tools standalone={false} embedded />, fakeCli({ status: { lines: [doc({ ...STATUS, tools })] } }));
    const muse = await screen.findByRole("region", { name: "Muse Code" });
    expect(screen.getByRole("heading", { name: "Available to protect" })).toBeTruthy();
    expect(muse.textContent).toContain("Found on this Mac");
    expect(screen.getByRole("button", { name: "Protect Muse Code" })).toBeTruthy();
    expect(muse.textContent).not.toContain("Needs attention");
  });

  it("keeps selected intent when a provider hook is removed and offers repair", async () => {
    const tools = [{ provider: "codex", installed: true, selected: true, governed: false }];
    renderWith(<Tools standalone={false} embedded />, fakeCli({ status: { lines: [doc({ ...STATUS, tools })] } }));
    const codex = await screen.findByRole("region", { name: "Codex" });
    expect(screen.getByRole("heading", { name: "Protected agents" })).toBeTruthy();
    expect(codex.textContent).toContain("Needs attention");
    expect(codex.textContent).toContain("Protection is interrupted");
    expect(screen.getByRole("button", { name: "Repair Codex protection" })).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Protect Codex" })).toBeNull();
  });

  it("governs a tool and shows each setup step", async () => {
    const cli = fakeCli({
      status: [status, governedAll],
      "init --provider claude-code --standalone": {
        lines: [ev("step", { name: "hooks", status: "done" }), ev("result", { ok: true, follow_up: [], pending_admin: false })],
      },
    });
    renderWith(<Tools standalone />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Protect Claude Code" }));
    expect(await screen.findByText("hooks")).toBeTruthy();
    await waitFor(() => expect(screen.queryByRole("button", { name: "Protect Claude Code" })).toBeNull());
    expect(screen.getAllByText("Protected")).toHaveLength(2);
  });

  it("runs the administrator step, then confirms it", async () => {
    const plan = "/Users/dev/.openbox/admin/plan-1.json";
    const cli = fakeCli({
      status: [status, governedAll],
      "init --provider claude-code": {
        lines: [ev("step", { name: "system proxy", status: "needs_admin", plan }), ev("result", { ok: true, pending_admin: true })],
      },
      [`admin-apply --plan ${plan}`]: ok(),
      [`admin-finalize --plan ${plan}`]: ok({ confirmed: true }),
    });
    renderWith(<Tools standalone={false} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Protect Claude Code" }));
    fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
    await waitFor(() => expect(cli.argsOf()).toContain(`admin-finalize --plan ${plan}`));
    expect(cli.argsOf().indexOf(`admin-apply --plan ${plan}`)).toBeLessThan(cli.argsOf().indexOf(`admin-finalize --plan ${plan}`));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
  });

  it("does not offer the password step when this build cannot run it, and keeps the rest of the setup", async () => {
    const plan = "/Users/dev/.openbox/admin/plan-1.json";
    const cli = fakeCli({
      status: [status, governedAll],
      "init --provider claude-code": {
        lines: [
          ev("step", { name: "hooks", status: "done" }),
          ev("step", { name: "system proxy", status: "needs_admin", plan, manual: ["sudo networksetup -setautoproxyurl Wi-Fi http://127.0.0.1:8790/proxy.pac"] }),
          ev("result", { ok: true, pending_admin: true }),
        ],
      },
    });
    const platform = fakePlatform(cli, { adminReadiness: vi.fn(async () => ({ ready: false, reason: "this build of the app has no signing team" })) });
    renderWith(<Tools standalone={false} />, cli, platform);
    fireEvent.click(await screen.findByRole("button", { name: "Protect Claude Code" }));
    const dialog = await screen.findByRole("dialog", { name: platform.strings.adminUnavailableTitle });
    expect(screen.queryByRole("button", { name: "Continue" })).toBeNull();
    expect(dialog.textContent).toContain("Agent protection keeps working");
    fireEvent.click(screen.getByRole("button", { name: "Close" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(cli.argsOf().some((a) => a.startsWith("admin-apply"))).toBe(false);
  });

  it("lists each protected agent's lanes, with the relay only where it is on and has seen traffic", async () => {
    const base = { ...STATUS, tools: STATUS.tools.map((t) => ({ ...t, selected: true, governed: true })), lanes: [{ lane: "telemetry", addr: "127.0.0.1:8789", up: true }] };
    const relayOn = { ...base, relay: { consent: "granted", available: true, active: true, providers: ["claude-code", "codex"], seen: ["codex"] } };
    renderWith(<Tools standalone />, fakeCli({ status: { lines: [doc(relayOn)] } }));
    const claude = await screen.findByRole("region", { name: "Claude Code" });
    // How each agent is recorded stays under Technical details, out of the card's own text.
    expect(claude.textContent).not.toMatch(/Lanes:|telemetry/i);
    fireEvent.click(within(claude).getByRole("button", { name: "Technical details" }));
    expect(within(claude).getByText("Up")).toBeTruthy();
    // The relay is named as the app names it everywhere else.
    expect(within(claude).getByText("Browser Chats")).toBeTruthy();
    expect(within(claude).queryByText("Relay")).toBeNull();
    expect(within(claude).getByText("On, no traffic seen yet")).toBeTruthy();
    const codex = screen.getByRole("region", { name: "Codex" });
    fireEvent.click(within(codex).getByRole("button", { name: "Technical details" }));
    expect(within(codex).getByText("On")).toBeTruthy();
    expect(codex.textContent).not.toContain("no traffic seen yet");
  });

  it("says the relay is off when the developer has not turned it on", async () => {
    const base = { ...STATUS, tools: STATUS.tools.map((t) => ({ ...t, selected: true, governed: true })), lanes: [{ lane: "telemetry", addr: "127.0.0.1:8789", up: true }] };
    renderWith(<Tools standalone />, fakeCli({ status: { lines: [doc({ ...base, relay: { consent: "declined", available: true, active: false, providers: [] } })] } }));
    const claude = await screen.findByRole("region", { name: "Claude Code" });
    fireEvent.click(within(claude).getByRole("button", { name: "Technical details" }));
    expect(within(claude).getByText("Off")).toBeTruthy();
  });

  it.each([
    ["managed", "codex", "Protected", "OpenBox checks this agent's actions. Its hooks are in settings only an administrator can change."],
    ["user_level", "muse", "Protected", "Muse Code has no administrator-owned settings on this Mac, so its hooks are in your own settings."],
    ["needs_migration", "codex", "Needs attention", "takes one administrator prompt; the current hooks keep working until then."],
  ] as const)("says where an agent's hooks are when they are %s", async (hooksState, provider, badge, detail) => {
    const tool = { provider, installed: true, selected: true, governed: true, hooks_state: hooksState };
    renderWith(<Tools standalone={false} />, fakeCli({ status: { lines: [doc({ ...STATUS, tools: [tool] })] } }));
    const card = await screen.findByRole("region", { name: provider === "muse" ? "Muse Code" : "Codex" });
    expect(card.textContent).toContain(badge);
    expect(card.textContent).toContain(detail);
    expect(Boolean(within(card).queryByRole("button", { name: "Move to Administrator Install" }))).toBe(hooksState === "needs_migration");
  });

  it.each(["ok", "needs-review", "not-loaded", "not-firing", "unknown", undefined])(
    "shows an older CLI's Codex hook state %s as plain Protected, with nothing about trusting hooks",
    async (hooks_state) => {
      const tool = { provider: "codex", installed: true, selected: true, governed: true, hooks_state };
      renderWith(<Tools standalone={false} />, fakeCli({ status: { lines: [doc({ ...STATUS, tools: [tool] })] } }));
      const codex = await screen.findByRole("region", { name: "Codex" });
      expect(codex.textContent).toContain("Protected");
      expect(codex.textContent).toContain("OpenBox checks this agent's actions.");
      expect(codex.textContent).not.toMatch(/Needs|verified|administrator/);
      expect(document.body.textContent).not.toMatch(/\/hooks|Trust OpenBox|Check Again/);
    },
  );

  it("moves Codex's hooks with the command status names, through the administrator step for hooks", async () => {
    const plan = "/Users/dev/.openbox/admin/plan-hooks.json";
    const moved = { ...codexToMove, health: "ok", health_reasons: [], tools: [{ ...codexToMove.tools[0], hooks_state: "managed" }] };
    const cli = fakeCli({
      status: [{ lines: [doc(codexToMove)] }, { lines: [doc(moved)] }],
      "init --provider codex": {
        lines: [
          ev("step", { name: "managed_hooks", status: "needs_admin", detail: "needs administrator approval", plan, tools: ["codex"] }),
          ev("result", { ok: true, pending_admin: true, follow_up: [{ kind: "admin", message: "approve the install of OpenBox's hooks in the administrator-owned settings", plan }] }),
        ],
      },
      [`admin-apply --plan ${plan}`]: ok(),
      [`admin-finalize --plan ${plan}`]: ok({ confirmed: true }),
    });
    renderWith(<Tools standalone />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Move to Administrator Install" }));
    const dialog = await screen.findByRole("dialog", { name: macosStrings.adminTitle });
    expect(dialog.textContent).toContain(macosStrings.hooksAdmin.explain);
    expect(dialog.textContent).not.toMatch(/system proxy|keychain|certificate/i);
    // The staged step reads in words, not as the CLI's identifier.
    expect(screen.getByText("administrator-owned hooks")).toBeTruthy();
    expect(document.body.textContent).not.toContain("managed_hooks");
    fireEvent.click(within(dialog).getByRole("button", { name: "Continue" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(cli.argsOf().filter((a) => !a.startsWith("status"))).toEqual(["init --provider codex", `admin-apply --plan ${plan}`, `admin-finalize --plan ${plan}`]);
    expect(await screen.findByText(/Its hooks are in settings only an administrator can change/)).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Move to Administrator Install" })).toBeNull();
  });

  it("says the hooks install needs an administrator, with what to ask IT for, instead of an error", async () => {
    const cli = fakeCli({ status, "init --provider claude-code": fail("failed", NEEDS_ADMIN) });
    renderWith(<Tools standalone={false} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Protect Claude Code" }));
    const note = await screen.findByRole("alert");
    expect(within(note).getByText("Installing OpenBox's hooks needs an administrator")).toBeTruthy();
    expect(note.textContent).toContain("OpenBox's hooks for Claude Code go in settings only an administrator can change");
    expect(note.textContent).toContain("Nothing was changed.");
    expect(within(note).getByText("Ask IT for one of these:")).toBeTruthy();
    expect(within(note).getAllByRole("listitem").map((li) => li.textContent)).toEqual([
      "An administrator enters their name and password at the OpenBox app's install prompt (or runs the setup with you in this terminal).",
      "IT deploys OpenBox's managed hook files with your device-management tool (deployments/managed in the OpenBox release).",
    ]);
    expect(note.textContent).not.toContain("installing OpenBox's hooks for claude-code");
  });

  it("says a declined administrator step changed nothing, and lets the developer try again", async () => {
    const cli = fakeCli({ status, "init --provider claude-code": [fail("failed", DECLINED), ok()] });
    renderWith(<Tools standalone={false} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Protect Claude Code" }));
    const note = await screen.findByRole("alert");
    expect(within(note).getByText("The administrator step was declined")).toBeTruthy();
    expect(note.textContent).toContain("OpenBox's hooks weren't installed for Claude Code. Nothing was changed, and anything installed before keeps working.");
    fireEvent.click(screen.getByRole("button", { name: "Protect Claude Code" }));
    await waitFor(() => expect(screen.queryByRole("alert")).toBeNull());
  });

  it("shows a CLI error", async () => {
    const cli = fakeCli({ status, "init --provider claude-code": fail("governed_session", "run this from the app, not from an agent") });
    renderWith(<Tools standalone={false} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Protect Claude Code" }));
    expect((await screen.findByRole("alert")).textContent).toContain("not from an agent");
  });

  it("explains a schema mismatch", async () => {
    renderWith(<Tools standalone={false} />, fakeCli({ status: mismatch }));
    expect((await screen.findByRole("alert")).textContent).toContain("installed CLI reports 2");
  });

  it("shows the setup running and offers no other Protect meanwhile", async () => {
    const two = { lines: [doc({ ...STATUS, tools: [{ provider: "claude-code", installed: true, selected: false, governed: false }, { provider: "codex", installed: true, selected: false, governed: false }] })] };
    const cli = fakeCli({ status: two, "init --provider claude-code": ok() });
    const release = cli.hold("init --provider claude-code");
    renderWith(<Tools standalone={false} />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Protect Claude Code" }));
    expect(await screen.findByText("Setting up")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Protect Claude Code" })).toBeNull();
    expect((screen.getByRole("button", { name: "Protect Codex" }) as HTMLButtonElement).disabled).toBe(true);
    release();
  });
});

/** The agents a setup step protects: its list, and the one Continue the step puts in its footer. */
function Picker({ standalone, link = false, everyAgent = false, onDone }: { standalone: boolean; link?: boolean; everyAgent?: boolean; onDone: () => void }) {
  const agents = useProtectAgents({ standalone, link, onDone, everyAgent });
  return (
    <>
      {agents.picker}
      <output aria-label="Chosen">{agents.chosen.join(",")}</output>
      <button type="button" disabled={!agents.canContinue} onClick={agents.start}>Continue</button>
    </>
  );
}

describe("useProtectAgents", () => {
  const none = { ...STATUS, tools: [
    { provider: "claude-code", installed: true, selected: false, governed: false },
    { provider: "codex", installed: true, selected: false, governed: false },
    { provider: "muse", installed: false, selected: false, governed: false },
  ] };
  const box = (name: string) => screen.getByRole("checkbox", { name: `Protect ${name}` });
  const next = () => screen.getByRole<HTMLButtonElement>("button", { name: "Continue" });

  it("lists the installed agents with a checkbox each, and waits for one to be checked", async () => {
    renderWith(<Picker standalone onDone={vi.fn()} />, fakeCli({ status: { lines: [doc(none)] } }));
    await screen.findByRole("checkbox", { name: "Protect Claude Code" });
    expect(screen.getAllByRole("checkbox").map((b) => b.getAttribute("aria-label"))).toEqual(["Protect Claude Code", "Protect Codex"]);
    expect(next().disabled).toBe(true);
    fireEvent.click(box("Codex"));
    expect(next().disabled).toBe(false);
  });

  it("with every agent, shows one not installed as Not installed and not checkable, and reports the checked ones", async () => {
    renderWith(<Picker standalone everyAgent onDone={vi.fn()} />, fakeCli({ status: { lines: [doc({ ...none, tools: [...none.tools.slice(0, 2), { ...none.tools[2], selected: true }] })] } }));
    await screen.findByRole("checkbox", { name: "Protect Claude Code" });
    expect(screen.getAllByRole("checkbox").map((b) => b.getAttribute("aria-label"))).toEqual(["Protect Claude Code", "Protect Codex", "Protect Muse Code"]);
    const muse = box("Muse Code") as HTMLButtonElement;
    expect(muse.disabled).toBe(true);
    // A selection left over from before the agent was removed does not check it.
    expect(muse.getAttribute("aria-checked")).toBe("false");
    expect(within(screen.getByText("Muse Code").closest('[data-slot="setting-row"]') as HTMLElement).getByText("Not installed")).toBeTruthy();
    expect(screen.getByRole("status", { name: "Chosen" }).textContent).toBe("");
    fireEvent.click(box("Codex"));
    fireEvent.click(box("Claude Code"));
    expect(screen.getByRole("status", { name: "Chosen" }).textContent).toBe("claude-code,codex");
    expect(next().disabled).toBe(false);
  });

  it("protects each checked agent in turn, on this Mac, then reports done", async () => {
    const both = { ...none, tools: none.tools.map((t) => (t.installed ? { ...t, selected: true, governed: true } : t)) };
    const cli = fakeCli({
      status: [{ lines: [doc(none)] }, { lines: [doc(both)] }],
      "init --provider claude-code --standalone": { lines: [ev("step", { name: "hooks", status: "done" }), ev("result", { ok: true })] },
      "init --provider codex --standalone": ok(),
    });
    const onDone = vi.fn();
    renderWith(<Picker standalone onDone={onDone} />, cli);
    fireEvent.click(await screen.findByRole("checkbox", { name: "Protect Claude Code" }));
    fireEvent.click(box("Codex"));
    fireEvent.click(next());
    await waitFor(() => expect(onDone).toHaveBeenCalledOnce());
    expect(cli.argsOf().filter((a) => a.startsWith("init"))).toEqual(["init --provider claude-code --standalone", "init --provider codex --standalone"]);
  });

  it("stops at a failure with the reason, and Continue tries again", async () => {
    const cli = fakeCli({ status: { lines: [doc(none)] }, "init --provider claude-code --standalone": [fail("governed_session", "run this from the app, not from an agent"), ok()] });
    const onDone = vi.fn();
    renderWith(<Picker standalone onDone={onDone} />, cli);
    fireEvent.click(await screen.findByRole("checkbox", { name: "Protect Claude Code" }));
    fireEvent.click(next());
    expect((await screen.findByRole("alert")).textContent).toContain("not from an agent");
    expect(onDone).not.toHaveBeenCalled();
    await waitFor(() => expect(next().disabled).toBe(false));
    fireEvent.click(next());
    await waitFor(() => expect(onDone).toHaveBeenCalledOnce());
  });

  it("runs an agent's administrator step, then goes on with the rest", async () => {
    const plan = "/Users/dev/.openbox/admin/plan-1.json";
    const cli = fakeCli({
      status: { lines: [doc(none)] },
      "init --provider claude-code --standalone": { lines: [ev("step", { name: "system proxy", status: "needs_admin", plan }), ev("result", { ok: true, pending_admin: true })] },
      "init --provider codex --standalone": ok(),
      [`admin-apply --plan ${plan}`]: ok(),
      [`admin-finalize --plan ${plan}`]: ok({ confirmed: true }),
    });
    const onDone = vi.fn();
    renderWith(<Picker standalone onDone={onDone} />, cli);
    fireEvent.click(await screen.findByRole("checkbox", { name: "Protect Claude Code" }));
    fireEvent.click(box("Codex"));
    fireEvent.click(next());
    fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Continue" }));
    await waitFor(() => expect(onDone).toHaveBeenCalledOnce());
    expect(cli.argsOf().filter((a) => !a.startsWith("status"))).toEqual([
      "init --provider claude-code --standalone", `admin-apply --plan ${plan}`, `admin-finalize --plan ${plan}`, "init --provider codex --standalone",
    ]);
  });

  it("registers checked agents with the organization, links them, and shows the browser step while it waits", async () => {
    const registered = { ...none, mode: "cloud", tools: none.tools.map((t) => (t.provider === "claude-code" ? { ...t, selected: true, governed: true } : t)) };
    const cli = fakeCli({
      status: [{ lines: [doc({ ...none, mode: "cloud" })] }, { lines: [doc(registered)] }],
      "init --provider claude-code": ok(),
      "auth --login": { lines: [ev("device_code", { user_code: "LINK-1234", verification_uri: "https://id.openbox.ai/device" }), ev("result", { ok: true })] },
    });
    const approve = cli.hold("auth --login", "afterOutput");
    const onDone = vi.fn();
    const { platform } = renderWith(<Picker standalone={false} link onDone={onDone} />, cli);
    fireEvent.click(await screen.findByRole("checkbox", { name: "Protect Claude Code" }));
    fireEvent.click(next());
    expect(await screen.findByText("LINK-1234")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Open Browser" }));
    expect(platform.openUrl).toHaveBeenCalledWith("https://id.openbox.ai/device");
    approve();
    await waitFor(() => expect(onDone).toHaveBeenCalledOnce());
    expect(cli.argsOf().filter((a) => !a.startsWith("status"))).toEqual(["init --provider claude-code", "auth --login"]);
  });

  it("keeps an agent already protected checked, and does not set it up again", async () => {
    const claudeOn = { ...none, tools: none.tools.map((t) => (t.provider === "claude-code" ? { ...t, selected: true, governed: true } : t)) };
    const cli = fakeCli({ status: { lines: [doc(claudeOn)] } });
    const onDone = vi.fn();
    renderWith(<Picker standalone onDone={onDone} />, cli);
    const claude = await screen.findByRole("checkbox", { name: "Protect Claude Code" });
    expect(claude.getAttribute("aria-checked")).toBe("true");
    expect((claude as HTMLButtonElement).disabled).toBe(true);
    await waitFor(() => expect(next().disabled).toBe(false));
    fireEvent.click(next());
    await waitFor(() => expect(onDone).toHaveBeenCalledOnce());
    expect(cli.argsOf().some((a) => a.startsWith("init"))).toBe(false);
  });
});
