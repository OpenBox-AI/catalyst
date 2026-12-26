// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { doc, ev, fail, fakeCli, mismatch, ok, renderWith } from "../testing/harness";
import Health from "./Health";
import { MOVE_HOOKS_NOTE } from "../ui/sections";

const missing = {
  id: "hooks.codex_missing",
  severity: "error",
  area: "hooks",
  summary: "Codex hooks are not installed",
  fix: { argv: ["openbox", "init", "--json", "--provider", "codex"], needs_admin: false },
};
const proxy = {
  id: "system_proxy.admin_pending",
  severity: "warn",
  area: "system_proxy",
  summary: "The system proxy change waits for an administrator",
  fix: { needs_admin: true, plan_path: "/Users/dev/.openbox/admin/p.json" },
};
const lms = { id: "inference.claude-code", severity: "warn", area: "lms", summary: "Claude Code is signed out", fix: { needs_admin: false, needs_user: "Sign in with claude auth login." } };
const healthy = { id: "hooks.ok", severity: "ok", area: "hooks", summary: "Hooks installed" };
const pending = {
  id: "relay.setup_pending",
  severity: "info",
  state: "pending",
  area: "relay",
  summary: "Browser Chats setup is pending",
  detail: "Catalyst has not seen a chat through the relay yet.",
  fix: {
    needs_admin: false,
    needs_user: "Open a chat in Safari or Chrome, then check again.",
  },
};
const quiet = {
  id: "lanes.telemetry_quiet",
  severity: "warn",
  area: "lanes",
  summary: "The telemetry lane has not received data in a recent session",
  detail: "Catalyst did not observe telemetry after the lane started.",
};
const unknown = {
  id: "report.lanes_unknown",
  severity: "info",
  state: "unknown",
  area: "report",
  summary: "Lane verification is unavailable",
  detail: "OpenBox could not read the local lane evidence.",
};
/** An agent whose hooks are still in the developer's own settings, as doctor reports it (paths shortened). */
const toMove = {
  id: "hooks.claude_code_needs_admin_install",
  severity: "warn",
  state: "needs_migration",
  area: "hooks",
  summary: "claude-code's Catalyst hooks are still in your own /Users/dev/agent/user-settings.json, from an older install. Open the Catalyst app " +
    "to move them to the administrator-owned /Library/Application Support/Agent/admin-settings.json with one administrator prompt",
  fix: { argv: ["init", "--json", "--provider", "claude-code"], needs_admin: false },
};

describe("Health: a model provider signed out of its own CLI", () => {
  const signedOut = {
    id: "inference.codex.unavailable", severity: "warn", area: "lms", summary: "codex: model_not_ready (run codex login)",
    fix: { needs_admin: false, needs_user: "run codex login", sign_in: "codex" },
  };
  const ready = { id: "inference.codex.ready", severity: "ok", area: "lms", summary: "codex: available" };

  it("offers Sign in… in place of the instruction, and the finding turns ready once signed in", async () => {
    let signedIn = false;
    const cli = fakeCli({
      doctor: () => ({ lines: [doc({ findings: [signedIn ? ready : signedOut, healthy] })] }),
      "lms login --provider codex": () => {
        signedIn = true;
        return { lines: [ev("open_url", { url: "https://auth.example.test/authorize", expires_in: 300 }), ev("result", { ok: true, provider: "codex", sign_in: "signed_in" })] };
      },
    });
    renderWith(<Health />, cli);
    const card = await screen.findByRole("region", { name: "1 to fix" });
    expect(within(card).queryByText("run codex login")).toBeNull();
    expect(within(card).queryByRole("button", { name: /^Fix/ })).toBeNull();
    fireEvent.click(within(card).getByRole("button", { name: "Sign in to Codex" }));
    expect(await screen.findByRole("region", { name: "All checks passed" })).toBeTruthy();
    expect(cli.argsOf()).toContain("lms login --provider codex");
  });

  it("keeps a finding with no sign-in fix as it was", async () => {
    renderWith(<Health />, fakeCli({ doctor: { lines: [doc({ findings: [lms] })] } }));
    const card = await screen.findByRole("region", { name: "1 to fix" });
    expect(within(card).getByText("Sign in with claude auth login.")).toBeTruthy();
    expect(within(card).queryByRole("button", { name: /^Sign in to/ })).toBeNull();
  });
});

describe("Health", () => {
  it("counts the problems to fix and runs a fix, then checks again", async () => {
    const cli = fakeCli({
      doctor: [{ lines: [doc({ findings: [missing, lms, healthy] })] }, { lines: [doc({ findings: [healthy] })] }],
      "init --provider codex": ok(),
    });
    renderWith(<Health />, cli);
    const card = await screen.findByRole("region", { name: "2 to fix" });
    expect(card.textContent).toContain("Codex hooks are not installed");
    expect(card.textContent).not.toContain("Hooks installed");
    expect(screen.getByText("Sign in with claude auth login.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Fix it: Codex hooks are not installed" }));
    await waitFor(() => expect(screen.queryByText("Codex hooks are not installed")).toBeNull());
    expect(screen.getByRole("heading", { name: "All checks passed" })).toBeTruthy();
    expect(cli.argsOf()).toEqual(["doctor", "init --provider codex", "doctor"]);
  });

  it("keeps information apart from passed checks and never ticks it", async () => {
    const gap = { id: "report.claude_desktop_app", severity: "info", area: "report", summary: "Claude desktop app: running and NOT routed through the relay" };
    const notSetUp = { id: "report.muse", severity: "info", area: "report", summary: "muse: ~/.openbox/muse/dev.json (absent)", detail: "not set up" };
    renderWith(<Health />, fakeCli({ doctor: { lines: [doc({ findings: [gap, notSetUp, healthy] })] } }));
    const card = await screen.findByRole("region", { name: "All checks passed" });
    const info = (text: RegExp) => within(card).getByText(text).closest('[data-slot="setting-row"]')!;
    expect(info(/NOT routed/).textContent).not.toContain("✓");
    expect(info(/^muse$/).textContent).not.toContain("✓");
    expect(card.textContent).not.toContain("Hooks installed");
    fireEvent.click(within(card).getByRole("button", { name: "Show 1 passed check" }));
    expect(within(card).getByText("Hooks installed").closest('[data-slot="setting-row"]')!.textContent).toContain("✓");
  });

  it("shows report times in local words and keeps a CLI command under Technical details", async () => {
    const state = { id: "report.state", severity: "info", area: "report", summary: "state: pending; the newest chat did not start after the hooks file changed (2026-11-19T16:40:14.619930999+07:00)" };
    const muse = { id: "report.muse", severity: "info", area: "report", summary: "muse: ~/.openbox/muse/dev.json (absent)", detail: "not set up; run `openbox init --provider muse --standalone`" };
    renderWith(<Health />, fakeCli({ doctor: { lines: [doc({ findings: [state, muse, healthy] })] } }));
    const card = await screen.findByRole("region", { name: "All checks passed" });
    expect(card.textContent).not.toMatch(/\d{2}:\d{2}:\d{2}\.\d{3,}|openbox [a-z-]+ --/);
    expect(card.textContent).toContain("the hooks file changed (Nov 19");
    const row = within(card).getByText(/^muse$/).closest('[data-slot="setting-row"]') as HTMLElement;
    expect(row.textContent).toContain("not set up");
    fireEvent.click(within(row).getByRole("button", { name: "Technical details" }));
    expect(row.textContent).toContain("openbox init --provider muse --standalone");
  });

  it("pages the passed checks under a disclosure, and checks again from the card's header", async () => {
    const checks = Array.from({ length: 40 }, (_, index) => ({ id: `hooks.pass.${index}`, severity: "ok", area: "hooks", summary: `Healthy check ${index}` }));
    const cli = fakeCli({ doctor: [{ lines: [doc({ findings: checks })] }, { lines: [doc({ findings: checks })] }] });
    renderWith(<Health />, cli);
    const card = await screen.findByRole("region", { name: "All checks passed" });
    expect(card.textContent).not.toContain("Healthy check 0");
    fireEvent.click(within(card).getByRole("button", { name: "Show 40 checks" }));
    expect(within(card).getByText("Healthy check 0")).toBeTruthy();
    expect(within(card).queryByText("Healthy check 10")).toBeNull();
    expect(within(card).getByRole("navigation", { name: "Pages" })).toBeTruthy();
    fireEvent.click(within(card).getByRole("button", { name: "Check again" }));
    await waitFor(() => expect(cli.argsOf()).toEqual(["doctor", "doctor"]));
  });

  it("says an agent's hooks are still in your own settings in plain words, and its Fix moves them through the administrator step for hooks", async () => {
    const plan = "/Users/dev/.openbox/admin/plan-hooks.json";
    const moved = { id: "hooks.claude_code", severity: "ok", area: "hooks", summary: "claude-code: administrator-owned" };
    const cli = fakeCli({
      doctor: [{ lines: [doc({ findings: [toMove, healthy] })] }, { lines: [doc({ findings: [moved, healthy] })] }],
      "init --provider claude-code": { lines: [ev("step", { name: "managed_hooks", status: "needs_admin", plan, tools: ["claude-code"] }), ev("result", { ok: true, pending_admin: true })] },
      [`admin-apply --plan ${plan}`]: ok(),
      [`admin-finalize --plan ${plan}`]: ok({ confirmed: true }),
    });
    renderWith(<Health />, cli);
    const card = await screen.findByRole("region", { name: "1 to fix" });
    const row = within(card).getByText("Catalyst is still set up in Claude Code’s own settings").closest('[data-slot="setting-row"]') as HTMLElement;
    expect(row.textContent).toContain(MOVE_HOOKS_NOTE);
    // The report, paths included, waits under Technical details.
    expect(within(row).queryByText(/admin-settings\.json/)).toBeNull();
    fireEvent.click(within(row).getByRole("button", { name: "Technical details" }));
    expect(row.textContent).toContain("/Library/Application Support/Agent/admin-settings.json");
    fireEvent.click(within(row).getByRole("button", { name: `Fix it: ${toMove.summary}` }));
    const dialog = await screen.findByRole("dialog");
    expect(dialog.textContent).toContain("Catalyst puts its checks where only an administrator can change them");
    expect(dialog.textContent).not.toMatch(/system proxy|keychain/i);
    fireEvent.click(within(dialog).getByRole("button", { name: "Continue" }));
    expect(await screen.findByRole("region", { name: "All checks passed" })).toBeTruthy();
    expect(cli.argsOf()).toEqual(["doctor", "init --provider claude-code", `admin-apply --plan ${plan}`, `admin-finalize --plan ${plan}`, "doctor"]);
  });

  it("does not count a warning without a real action as one to fix", async () => {
    renderWith(<Health />, fakeCli({ doctor: { lines: [doc({ findings: [quiet] })] } }));
    const card = await screen.findByRole("region", { name: "Worth a look" });
    expect(card.textContent).toContain("The telemetry lane has not received data in a recent session");
    // The card's title and the finding's own marker.
    expect(within(card).getAllByText("Worth a look")).toHaveLength(2);
    expect(card.textContent).not.toContain("✓");
    expect(screen.queryByText(/to fix/)).toBeNull();
  });

  it("shows pending setup as such, with the desktop instructions", async () => {
    renderWith(<Health />, fakeCli({ doctor: { lines: [doc({ findings: [pending, healthy] })] } }));
    const setup = await screen.findByRole("region", { name: "Setup in progress" });
    expect(setup.textContent).toContain("Browser Chats setup is pending");
    expect(setup.textContent).toContain("Open a chat in Safari or Chrome, then check again.");
    expect(screen.queryByText(/to Fix|All Checks Passed/)).toBeNull();
  });

  it("shows unavailable verification neutrally without claiming all checks passed", async () => {
    renderWith(<Health />, fakeCli({ doctor: { lines: [doc({ findings: [unknown, healthy] })] } }));
    const unavailable = await screen.findByRole("region", { name: "Couldn’t finish checking" });
    expect(unavailable.textContent).toContain("could not read the local lane evidence");
    expect(screen.queryByText("All checks passed")).toBeNull();
    expect(screen.queryByText(/to Fix/)).toBeNull();
  });

  it("polls while setup is pending and stops as soon as it resolves", async () => {
    vi.useFakeTimers();
    try {
      const cli = fakeCli({
        doctor: [
          { lines: [doc({ findings: [pending] })] },
          { lines: [doc({ findings: [healthy] })] },
        ],
      });
      renderWith(<Health />, cli);
      await act(async () => undefined);
      expect(cli.argsOf()).toEqual(["doctor"]);

      await act(async () => vi.advanceTimersByTimeAsync(5_000));
      expect(cli.argsOf()).toEqual(["doctor", "doctor"]);
      expect(screen.queryByRole("region", { name: "Setup in progress" })).toBeNull();
      expect(screen.getByText("All checks passed")).toBeTruthy();

      await act(async () => vi.advanceTimersByTimeAsync(60_000));
      expect(cli.argsOf()).toEqual(["doctor", "doctor"]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("bounds pending polling to one minute and clears timers on unmount", async () => {
    vi.useFakeTimers();
    try {
      const cli = fakeCli({ doctor: { lines: [doc({ findings: [pending] })] } });
      const view = renderWith(<Health />, cli);
      await act(async () => undefined);

      await act(async () => vi.advanceTimersByTimeAsync(65_000));
      expect(cli.argsOf()).toHaveLength(13);
      await act(async () => vi.advanceTimersByTimeAsync(60_000));
      expect(cli.argsOf()).toHaveLength(13);

      view.unmount();
      expect(vi.getTimerCount()).toBe(0);
    } finally {
      vi.useRealTimers();
    }
  });

  it("does not queue more polling while a pending doctor read is in flight", async () => {
    vi.useFakeTimers();
    try {
      const cli = fakeCli({ doctor: { lines: [doc({ findings: [pending] })] } });
      renderWith(<Health />, cli);
      await act(async () => undefined);
      const release = cli.hold("doctor");

      await act(async () => vi.advanceTimersByTimeAsync(5_000));
      expect(cli.argsOf()).toEqual(["doctor", "doctor"]);
      await act(async () => vi.advanceTimersByTimeAsync(55_000));
      expect(cli.argsOf()).toEqual(["doctor", "doctor"]);

      release();
      await act(async () => undefined);
      await act(async () => vi.advanceTimersByTimeAsync(60_000));
      expect(cli.argsOf()).toEqual(["doctor", "doctor"]);
    } finally {
      vi.useRealTimers();
    }
  });

  it("refreshes doctor when the app returns to the foreground", async () => {
    const cli = fakeCli({ doctor: { lines: [doc({ findings: [healthy] })] } });
    renderWith(<Health />, cli);
    await screen.findByText("All checks passed");
    await act(async () => window.dispatchEvent(new Event("focus")));
    await waitFor(() => expect(cli.argsOf()).toEqual(["doctor", "doctor"]));
  });

  it("runs an administrator fix and confirms it", async () => {
    const cli = fakeCli({
      doctor: [{ lines: [doc({ findings: [proxy] })] }, { lines: [doc({ findings: [] })] }],
      "admin-apply --plan /Users/dev/.openbox/admin/p.json": ok(),
      "admin-finalize --plan /Users/dev/.openbox/admin/p.json": ok({ confirmed: true }),
    });
    renderWith(<Health />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Fix it: The system proxy change waits for an administrator" }));
    fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
    await waitFor(() => expect(cli.argsOf().at(-1)).toBe("doctor"));
    expect(cli.argsOf()).toContain("admin-finalize --plan /Users/dev/.openbox/admin/p.json");
  });

  it("re-prepares the administrator step before running it, so an old plan is never applied", async () => {
    const fresh = "/Users/dev/.openbox/admin/plan-fresh.json";
    const reprepare = { ...proxy, fix: { argv: ["openbox", "init", "--json", "--provider", "claude-code"], needs_admin: true, plan_path: "/Users/dev/.openbox/admin/p.json" } };
    const cli = fakeCli({
      doctor: [{ lines: [doc({ findings: [reprepare] })] }, { lines: [doc({ findings: [] })] }],
      "init --provider claude-code": { lines: [ev("step", { name: "system proxy", status: "needs_admin", plan: fresh }), ev("result", { ok: true, pending_admin: true })] },
      [`admin-apply --plan ${fresh}`]: ok(),
      [`admin-finalize --plan ${fresh}`]: ok({ confirmed: true }),
    });
    renderWith(<Health />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Fix it: The system proxy change waits for an administrator" }));
    fireEvent.click(await screen.findByRole("button", { name: "Continue" }));
    await waitFor(() => expect(cli.argsOf().at(-1)).toBe("doctor"));
    expect(cli.argsOf()).toEqual(["doctor", "init --provider claude-code", `admin-apply --plan ${fresh}`, `admin-finalize --plan ${fresh}`, "doctor"]);
  });

  it("shows a fix that failed", async () => {
    const cli = fakeCli({ doctor: { lines: [doc({ findings: [missing] })] }, "init --provider codex": fail("failed", "codex is not installed") });
    renderWith(<Health />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Fix it: Codex hooks are not installed" }));
    expect((await screen.findByRole("alert")).textContent).toContain("codex is not installed");
  });

  it("explains a schema mismatch", async () => {
    renderWith(<Health />, fakeCli({ doctor: mismatch }));
    expect((await screen.findByRole("alert")).textContent).toContain("Parts of Catalyst are out of step. Update Catalyst, then reopen it.");
  });

  it("has no page header or subtitle of its own, and checks again", async () => {
    const cli = fakeCli({ doctor: [{ lines: [doc({ findings: [healthy] })] }, { lines: [doc({ findings: [healthy] })] }] });
    renderWith(<Health />, cli);
    expect(await screen.findByRole("heading", { name: "All checks passed" })).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "Health" })).toBeNull();
    expect(screen.queryByText(/Whether OpenBox is set up/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Check again" }));
    await waitFor(() => expect(cli.argsOf()).toEqual(["doctor", "doctor"]));
  });

  it("disables fixes while one runs", async () => {
    const cli = fakeCli({ doctor: { lines: [doc({ findings: [missing] })] }, "init --provider codex": ok() });
    const release = cli.hold("init --provider codex");
    renderWith(<Health />, cli);
    const fix = (await screen.findByRole("button", { name: "Fix it: Codex hooks are not installed" })) as HTMLButtonElement;
    fireEvent.click(fix);
    await waitFor(() => expect(fix.disabled).toBe(true));
    release();
  });
});
