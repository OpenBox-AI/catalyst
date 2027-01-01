// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { afterEach, describe, expect, it, vi } from "vitest";
import { STATUS, doc, ev, fail, fakeCli, fakeNotifications, fakePlatform, fakeShell, mismatch, ok, renderWith } from "../testing/harness";
import { clearUninstallPending, markUninstallPending } from "../desktop-reset";
import { initializeTheme } from "../theme";
import { macosStrings } from "../platform/macos/strings";
import { windowsStrings } from "../platform/windows/strings";
import { ShellContext, type LeaveGuard } from "../ui/window";
import Settings from "./Settings";
import { readTeamSuggestions } from "../ui/TeamSuggestion";

afterEach(() => {
  localStorage.clear();
  initializeTheme();
});

const safetyShow = { lines: [readFileSync(join(__dirname, "../cli/__fixtures__", "safety__show.json.golden"), "utf8").trim()] };
const AUTONOMOUS_JUDGING_KEY = "local_constraints.autonomous_judging";
const finopsStatus = { lines: [readFileSync(join(__dirname, "../cli/testdata", "finops-status.json"), "utf8").trim()] };

const bool = (key: string, advanced = false) => ({ key, scope: "tool", type: "bool", applies: "immediate", advanced });
/** The checks Settings → Safety Checks gained when every security check became configurable. */
const NEW_CHECKS = ["personal_data_transfer", "proxy_secret_hold", "threat_in_prompt", "threat_in_tool_call", "threat_in_tool_result", "org_block_list", "self_protection"];
const check = (id: string) => ({ key: `safety.checks.${id}`, scope: "machine", type: "enum", values: ["off", "monitor", "enforce"], applies: "immediate", advanced: false });
/** The keys `config schema` lists, as the CLI declares them. */
const KEYS = [
  bool("content_capture"), bool("findings"), bool("telemetry"), bool("local_constraints.enabled"),
  { key: "local_constraints.action", scope: "tool", type: "enum", values: ["notify", "block"], applies: "immediate", advanced: false },
  { ...bool(AUTONOMOUS_JUDGING_KEY), scope: "machine" },
  { key: "inference.provider", scope: "tool", type: "enum", values: ["same", "claude-code", "codex", "muse"], applies: "immediate", advanced: false },
  { key: "inference.model", scope: "tool", type: "string", applies: "immediate", advanced: false },
  { key: "inference.effort", scope: "tool", type: "string", applies: "immediate", advanced: false },
  { key: "inference.default.provider", scope: "machine", type: "enum", values: ["claude-code", "codex", "muse"], applies: "immediate", advanced: false },
  { key: "inference.default.model", scope: "machine", type: "string", applies: "immediate", advanced: false },
  { key: "inference.default.effort", scope: "machine", type: "string", applies: "immediate", advanced: false },
  { key: "safety.preset", scope: "machine", type: "enum", values: ["relaxed", "recommended", "lockdown"], applies: "immediate", advanced: false },
  { key: "retention_days", scope: "machine", type: "int", min: 1, max: 3650, unit: "days", applies: "immediate", advanced: false },
  { key: "finops_price_updates", scope: "machine", type: "bool", applies: "immediate", advanced: true },
  check("secret_in_prompt"), check("secret_in_tool_call"), check("secret_in_tool_result"), check("personal_data"),
  ...NEW_CHECKS.map(check),
  bool("secret_detection", true), bool("finops", true), bool("realtime_flush", true), bool("org_constraints", true),
  { key: "approval_hold_ms", scope: "tool", type: "int", max: 3600000, unit: "milliseconds", applies: "immediate", advanced: true },
  { key: "mode", scope: "tool", type: "enum", values: ["cloud", "standalone"], applies: "reinit", advanced: false, read_only: true, changed_by: "auth" },
  { key: "backend_url", scope: "tool", type: "string", applies: "reinit", advanced: false, read_only: true, changed_by: "auth" },
  { key: "core_url", scope: "tool", type: "string", applies: "reinit", advanced: false, read_only: true, changed_by: "auth" },
];
const schema = { lines: [doc({ keys: KEYS })] };

const MODELS: Record<string, { model: string; efforts: string[]; provider: string }[]> = {
  "claude-code": [
    { model: "claude-opus-5-5", efforts: ["default", "high", "max"], provider: "claude-code" },
    { model: "claude-sonnet-5", efforts: ["default", "low"], provider: "claude-code" },
  ],
  codex: [{ model: "gpt-6-codex", efforts: ["default", "medium", "high"], provider: "codex" }],
  muse: [{ model: "muse-large", efforts: ["default", "high"], provider: "muse" }],
};
type Triple = [string, string, string];
const value = (key: string, v: unknown, source = "user", extra: Record<string, unknown> = {}) => ({ key, value: v, source: v === null ? "unset" : source, read_only: false, ...extra });

/** `config get --provider <tool>`: every key's value, the checker and default model, and who can run them. */
function config(tool: string, o: { mode?: string; checker?: Triple; fallback?: Triple | null; options?: { provider: string; available?: boolean; reason?: string; sign_in?: string }[]; values?: Record<string, unknown>[] } = {}) {
  const checker = o.checker ?? ["same", MODELS[tool]?.[0]?.model ?? "", "default"];
  const fallback = o.fallback === undefined ? (["claude-code", "claude-opus-5-5", "high"] as Triple) : o.fallback;
  const options = o.options ?? [{ provider: "claude-code" }, { provider: "codex" }, { provider: "muse" }];
  const overrides = new Map((o.values ?? []).map((v) => [v.key as string, v]));
  const base = [
    value("content_capture", false, "default"), value("findings", true, "default"), value("telemetry", true, "default"),
    value("local_constraints.enabled", true, "default"), value("local_constraints.action", "notify"),
    value("inference.provider", checker[0]), value("inference.model", checker[1]), value("inference.effort", checker[2]),
    value("inference.default.provider", fallback?.[0] ?? null), value("inference.default.model", fallback?.[1] ?? null), value("inference.default.effort", fallback?.[2] ?? null),
    value("local_constraints.autonomous_judging", false, "default"), value("safety.preset", "recommended"), value("retention_days", 7, "default"), value("finops_price_updates", true, "default"),
    value("safety.checks.secret_in_prompt", "monitor", "preset"), value("safety.checks.secret_in_tool_call", "monitor", "preset"),
    value("safety.checks.secret_in_tool_result", "enforce"), value("safety.checks.personal_data", "monitor", "preset"),
    ...NEW_CHECKS.map((id) => value(`safety.checks.${id}`, "monitor", "preset")),
    value("secret_detection", true, "default"), value("finops", true, "default"), value("realtime_flush", false, "default"), value("org_constraints", true, "default"),
    value("approval_hold_ms", 30000, "default"),
    value("mode", o.mode ?? "standalone", "user", { read_only: true }), value("backend_url", "https://ob.acme.test", "user", { read_only: true }), value("core_url", "https://core.acme.test", "user", { read_only: true }),
  ];
  const keys = new Map(base.map((v) => [v.key, v as Record<string, unknown>]));
  for (const [key, setting] of overrides) keys.set(key, setting);
  const checkerProvider = checker[0] === "same" ? tool : checker[0];
  return { lines: [doc({
    provider: tool, env_visibility: "app_only", models: MODELS[checkerProvider], inference_destination: `https://api.${checkerProvider}.example`,
    checker_options: options.map((x) => ({ provider: x.provider, available: x.available ?? true, ...(x.reason ? { reason: x.reason } : {}), ...(x.sign_in ? { sign_in: x.sign_in } : {}), models: MODELS[x.provider] })),
    values: [...keys.values()],
  })] };
}

const tools = (selected: string[], governed = selected) => [
  { provider: "claude-code", installed: true, selected: selected.includes("claude-code"), governed: governed.includes("claude-code"), capture: { state: "enabled" } },
  { provider: "codex", installed: true, selected: selected.includes("codex"), governed: governed.includes("codex"), capture: { state: "disabled" } },
  { provider: "muse", installed: true, selected: selected.includes("muse"), governed: governed.includes("muse") },
];
const statusOf = (selected: string[], extra: Record<string, unknown> = {}) => ({ lines: [doc({ ...STATUS, tools: tools(selected), analytics: { consent: "declined" }, relay: { consent: "not_asked", available: true, active: false, providers: [] }, ...extra })] });

function settingsCli(routes: Parameters<typeof fakeCli>[0] = {}) {
  return fakeCli({
    status: statusOf(["claude-code", "codex"]),
    "config schema": schema,
    "safety show": safetyShow,
    "finops status": finopsStatus,
    "config get --provider claude-code": config("claude-code"),
    "config get --provider codex": config("codex", { checker: ["same", "gpt-6-codex", "medium"] }),
    "config get --provider muse": config("muse"),
    ...routes,
  });
}
const savesOf = (cli: ReturnType<typeof fakeCli>) => cli.calls.filter((c) => c.args.join(" ") === "config set").map((c) => JSON.parse(c.stdin ?? "{}"));

/** Radix opens a pop-up on a primary-button press. */
function open(label: string, scope: HTMLElement = document.body) {
  fireEvent.pointerDown(within(scope).getByRole("combobox", { name: label }), { button: 0, ctrlKey: false, pointerType: "mouse" });
  return screen.getByRole("listbox");
}
function pick(label: string, option: string | RegExp, scope?: HTMLElement) {
  fireEvent.click(within(open(label, scope)).getByRole("option", { name: option }));
}
function itemsOf(label: string, scope?: HTMLElement) {
  const list = open(label, scope);
  const items = within(list).getAllByRole("option").map((o) => (o.getAttribute("aria-disabled") === "true" ? `(${o.textContent})` : o.textContent));
  fireEvent.keyDown(list, { key: "Escape" });
  return items;
}
const shownIn = (label: string) => screen.getByRole("combobox", { name: label }).textContent;
const saveBar = () => screen.queryByRole("region", { name: "Unsaved changes" });
const card = (name: string) => screen.getByRole("region", { name });
async function openAdvanced() {
  fireEvent.click(await screen.findByRole("button", { name: "Advanced" }));
}

describe("Settings", () => {
  it("is a place in the window: a Settings toolbar with tabs for General, each selected agent, Safety checks, Privacy, Resources, Storage and Vault", async () => {
    renderWith(<Settings />, settingsCli());
    await screen.findByRole("tab", { name: "Claude Code" });
    expect(screen.getByRole("heading", { level: 1, name: "Settings" })).toBeTruthy();
    expect(screen.getAllByRole("tab").map((t) => t.textContent)).toEqual(["General", "Claude Code", "Codex", "Safety checks", "Privacy", "Resources", "Storage", "Vault"]);
    expect(screen.getByRole("tab", { name: "General" }).getAttribute("aria-selected")).toBe("true");
  });

  it("shows only the built-in checks, with no window or tabs of its own, inside Protection", async () => {
    renderWith(<Settings section="safety" />, settingsCli());
    expect(await screen.findByRole("radio", { name: "Recommended" })).toBeTruthy();
    expect(screen.queryByRole("tab")).toBeNull();
    expect(screen.queryByRole("heading", { level: 1, name: "Settings" })).toBeNull();
  });

  it("shows privacy controls when an older engine still advertises retired detector settings", async () => {
    const cli = settingsCli({
      "config schema": { lines: [doc({ keys: [...KEYS, check("dangerous_commands"), { ...check("tool_drift"), read_only: true, changed_by: "the ATR runtime policy" }] })] },
    });
    renderWith(<Settings section="safety" />, cli);
    expect(await screen.findByRole("combobox", { name: "Secret in prompt" })).toBeTruthy();
    expect(screen.queryByRole("combobox", { name: "Dangerous commands" })).toBeNull();
    expect(screen.queryByRole("combobox", { name: "Tool changed after trust" })).toBeNull();
  });

  it("opens General for a link to the old Account tab", async () => {
    renderWith(<Settings initialTab="account" />, settingsCli());
    expect((await screen.findByRole("tab", { name: "General" })).getAttribute("aria-selected")).toBe("true");
    expect(await screen.findByRole("region", { name: "Your plan" })).toBeTruthy();
  });

  it("asks the person by default and saves one account-wide value", async () => {
    const enabled = value(AUTONOMOUS_JUDGING_KEY, true);
    const cli = settingsCli({
      "config get --provider claude-code": [config("claude-code"), config("claude-code", { values: [enabled] })],
      "config get --provider codex": config("codex", { values: [enabled] }),
      "config set": ok({ changes: [{ key: AUTONOMOUS_JUDGING_KEY, applies: "immediate" }] }),
    });
    renderWith(<Settings />, cli);
    const toggle = await screen.findByRole("switch", { name: "Let my agent decide" });
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    expect(screen.getByText("You decide whether a paused action can be tried again.")).toBeTruthy();
    fireEvent.click(toggle);
    // Giving answers away is confirmed first, and says what it gives away.
    const confirm = screen.getByRole("alertdialog", { name: "Let your agent decide?" });
    expect(confirm.textContent).toContain("Rules set to Block still block");
    expect(saveBar()).toBeNull();
    fireEvent.click(within(confirm).getByRole("button", { name: "Let my agent decide" }));
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(saveBar()).toBeNull());
    expect(savesOf(cli)).toEqual([{ provider: "claude-code", changes: { [AUTONOMOUS_JUDGING_KEY]: true } }]);
    await waitFor(() => expect(toggle.getAttribute("aria-checked")).toBe("true"));
    fireEvent.click(screen.getByRole("tab", { name: "Codex" }));
    expect(await screen.findByText("Checks each action against your goal and rules.")).toBeTruthy();
    expect(screen.queryByRole("switch", { name: "Let my agent decide" })).toBeNull();
    fireEvent.click(screen.getByRole("tab", { name: "General" }));
    expect((await screen.findByRole("switch", { name: "Let my agent decide" })).getAttribute("aria-checked")).toBe("true");
    expect(screen.getByText("If Catalyst stops an action, the agent can let itself try once more. It can still leave a decision to you.")).toBeTruthy();
    fireEvent.click(screen.getByRole("tab", { name: "Privacy" }));
    await screen.findByText(/To understand your requests, Catalyst sends them to /);
    expect(screen.queryByRole("switch", { name: "Let my agent decide" })).toBeNull();
    // What is sent?: the model provider, this device, and the organization or personal use. App analytics only while shared.
    fireEvent.click(screen.getByRole("button", { name: "What is sent?" }));
    const sent = within(screen.getByRole("dialog", { name: "What is sent?" })).getByRole("region", { name: "What is sent" });
    expect(within(sent).getByText("Your model provider")).toBeTruthy();
    expect(within(sent).getByText("On this Mac")).toBeTruthy();
    expect(within(sent).getByText("Personal use")).toBeTruthy();
    expect(within(sent).queryByText("App analytics")).toBeNull();
    expect(sent.textContent).toMatch(/Catalyst may miss some private details/);
    expect(sent.textContent).toMatch(/are saved here unless you turn off Save chat content/);
  });

  it("uses the managed autonomous judging value and disables edits", async () => {
    const locked = value(AUTONOMOUS_JUDGING_KEY, false, "managed", { read_only: true, reason: "Organization settings" });
    const cli = settingsCli({ "config get --provider claude-code": config("claude-code", { values: [locked] }) });
    renderWith(<Settings />, cli);
    const toggle = await screen.findByRole<HTMLButtonElement>("switch", { name: "Let my agent decide" });
    expect(toggle.disabled).toBe(true);
    expect(screen.getByText("Organization settings")).toBeTruthy();
    fireEvent.click(toggle);
    expect(saveBar()).toBeNull();
    expect(savesOf(cli)).toEqual([]);
  });

  it("moves selection and focus to General when the open agent is no longer selected", async () => {
    const cli = settingsCli({ status: [statusOf(["claude-code"]), statusOf([])] });
    renderWith(<Settings initialTab="claude-code" />, cli);
    (await screen.findByRole("tab", { name: "Claude Code" })).focus();
    await fireEvent.focus(window);
    await waitFor(() => expect(screen.getByRole("tab", { name: "General" }).getAttribute("aria-selected")).toBe("true"));
    await waitFor(() => expect(document.activeElement).toBe(screen.getByRole("tab", { name: "General" })));
    expect(screen.getByText("Claude Code is no longer selected. Settings moved to General.").getAttribute("role")).toBe("status");
  });

  it("explains a schema mismatch", async () => {
    renderWith(<Settings />, settingsCli({ "config schema": mismatch }));
    expect((await screen.findByRole("alert")).textContent).toContain("Parts of Catalyst are out of step. Update Catalyst, then reopen it.");
  });

  it("says nothing internal on any pane: no config keys, build hash, next-action caption or shell-profile banner", async () => {
    renderWith(<Settings initialTab="claude-code" />, settingsCli());
    await openAdvanced();
    for (const tab of ["General", "Claude Code", "Privacy"]) {
      fireEvent.click(screen.getByRole("tab", { name: tab }));
      await waitFor(() => expect(screen.queryByRole("status", { name: /Loading/ })).toBeNull());
      const text = document.body.textContent ?? "";
      expect(text).not.toMatch(/content_capture|approval_hold_ms|retention_days|Applies to the next agent action|aren't visible to the app|write_failure_continuity_unknown|OpenBox CLI|abcdef0|MiB/);
    }
  });
});

describe("General", () => {
  const plan = () => screen.getByRole("region", { name: "Your plan" });
  /** Opens Upgrade to Team Plan from Your plan: Upgrade to Team Plan on Personal, Manage once connected. */
  async function openPlan(name: "Upgrade to the Team plan" | "Manage") {
    const region = await screen.findByRole("region", { name: "Your plan" });
    fireEvent.click(await within(region).findByRole("button", { name }));
    return screen.getByRole("dialog", { name: name === "Manage" ? "Your Team plan" : "Upgrade to the Team plan" });
  }

  it("shows the plan: Catalyst Personal with Upgrade to Team Plan, and no control plane", async () => {
    renderWith(<Settings initialTab="general" />, settingsCli());
    const region = await screen.findByRole("region", { name: "Your plan" });
    await waitFor(() => expect(within(region).getByText("Personal")).toBeTruthy());
    expect(within(region).getByText("Use Security Check and personal rules for free.")).toBeTruthy();
    expect(within(region).getByRole("button", { name: "Upgrade to the Team plan" })).toBeTruthy();
    expect(within(region).queryByText("Dashboard address")).toBeNull();
    expect(screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent)).toEqual(["Who decides", "Your plan", "Appearance and notifications", "Remove Catalyst"]);
  });

  it("says when the organization's policy cannot be reached: what needs its decision is denied, not Personal", async () => {
    const summary = "Organization policy unreachable — actions that need an organization decision are denied";
    const reason = { code: "provider.claude-code.policy_unreachable", severity: "danger", subject: "claude-code", summary, action: { type: "navigate", destination: "settings" } };
    const cli = settingsCli({ status: statusOf(["claude-code", "codex"], { health: "error", health_reasons: [reason], problems: [summary] }), "config get --provider claude-code": config("claude-code", { mode: "cloud" }) });
    renderWith(<Settings initialTab="general" />, cli);
    const region = await screen.findByRole("region", { name: "Your plan" });
    await waitFor(() => expect(within(region).getByRole("alert").textContent).toContain(summary));
    expect(within(region).getByText("Team")).toBeTruthy();
    expect(within(region).queryByText("Personal")).toBeNull();
  });

  it("shows no policy note in Personal mode or while the policy is reachable", async () => {
    renderWith(<Settings initialTab="general" />, settingsCli());
    const region = await screen.findByRole("region", { name: "Your plan" });
    await waitFor(() => expect(within(region).getByText("Personal")).toBeTruthy());
    expect(within(region).queryByText(/policy unreachable/)).toBeNull();
  });

  it("shows an organization's control plane as the developer's own data, and disconnects only after the confirmation", async () => {
    const cli = settingsCli({ "config get --provider claude-code": config("claude-code", { mode: "cloud" }), "init --provider claude-code --standalone": ok(), "init --provider codex --standalone": ok() });
    renderWith(<Settings initialTab="general" />, cli);
    const region = await screen.findByRole("region", { name: "Your plan" });
    await waitFor(() => expect(within(region).getByText("Your organization’s rules apply.")).toBeTruthy());
    expect(within(region).getByText("https://ob.acme.test").closest("[data-user-content]")).not.toBeNull();
    expect(within(region).getByRole("button", { name: "Sign in again…" })).toBeTruthy();
    const dialog = await openPlan("Manage");
    expect(dialog.textContent).toContain("Your organization’s rules now apply.");
    fireEvent.click(within(dialog).getByRole("button", { name: "Disconnect" }));
    const confirm = screen.getByRole("alertdialog", { name: "Switch to the Personal plan?" });
    expect(confirm.textContent).toContain("Your activity, rule checks and approval requests stop going to your organization.");
    expect(cli.argsOf().some((a) => a.startsWith("init"))).toBe(false);
    fireEvent.click(within(confirm).getByRole("button", { name: "Switch" }));
    await waitFor(() => expect(cli.argsOf()).toContain("init --provider codex --standalone"));
    expect(cli.argsOf()).toContain("init --provider claude-code --standalone");
  });

  it("says what a switch to Personal changes and keeps the organization shown until it is confirmed", async () => {
    const cli = settingsCli({ "config get --provider claude-code": config("claude-code", { mode: "cloud" }) });
    renderWith(<Settings initialTab="general" />, cli);
    await waitFor(() => expect(within(plan()).getByRole("button", { name: "Manage" })).toBeTruthy());
    const region = plan();
    fireEvent.click(within(await openPlan("Manage")).getByRole("button", { name: "Disconnect" }));
    const confirm = screen.getByRole("alertdialog", { name: "Switch to the Personal plan?" });
    for (const heading of ["What stops", "What applies in Personal mode", "What your organization keeps"]) expect(within(confirm).getByText(heading)).toBeTruthy();
    expect(confirm.textContent).toContain("Claude Code and Codex are set up again in Personal mode.");
    expect(confirm.textContent).toContain("Only clear harms, such as running a downloaded script unread, are blocked. Any other check set to Block warns instead.");
    expect(confirm.textContent).toContain("Project and personal rules, chat goals, history, usage and costs. Records stay on this Mac.");
    expect(confirm.textContent).toContain("The AI model you chose (for example Claude) still receives the parts of your requests Catalyst needs to check them.");
    expect(confirm.textContent).toContain("Events it already received and the decisions recorded there. Switching doesn’t delete them.");
    expect(within(confirm).getByText("https://ob.acme.test").closest("[data-user-content]")).not.toBeNull();
    // Your plan still shows the organization while the question is open.
    expect(within(region).getByText("Team")).toBeTruthy();
    expect(within(region).getByText("https://ob.acme.test")).toBeTruthy();

    fireEvent.click(within(confirm).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(cli.argsOf().some((a) => a.startsWith("init") || a.startsWith("auth"))).toBe(false);
    expect(within(plan()).getByText("Team")).toBeTruthy();
    expect(within(plan()).getByText("https://ob.acme.test")).toBeTruthy();
    expect(within(await openPlan("Manage")).getByRole("button", { name: "Disconnect" })).toBeTruthy();
  });

  it("offers no switch to Personal while the organization's managed settings lock the mode", async () => {
    const locked = value("mode", "cloud", "managed", { read_only: true, reason: "/Library/Application Support/OpenBox/managed.json" });
    const cli = settingsCli({ "config get --provider claude-code": config("claude-code", { mode: "cloud", values: [locked] }) });
    renderWith(<Settings initialTab="general" />, cli);
    await waitFor(() => expect(within(plan()).getByRole("button", { name: "Manage" })).toBeTruthy());
    const dialog = await openPlan("Manage");
    expect(within(dialog).getByText("Your organization doesn’t allow switching to the Personal plan.")).toBeTruthy();
    expect(within(dialog).queryByRole("button", { name: "Disconnect" })).toBeNull();
  });

  it("offers no switch to Personal while the shell profile sets the mode", async () => {
    const fromEnv = value("mode", "cloud", "env", { read_only: true, reason: "OPENBOX_MODE" });
    const cli = settingsCli({ "config get --provider claude-code": config("claude-code", { mode: "cloud", values: [fromEnv] }) });
    renderWith(<Settings initialTab="general" />, cli);
    await waitFor(() => expect(within(plan()).getByRole("button", { name: "Manage" })).toBeTruthy());
    const dialog = await openPlan("Manage");
    expect(within(dialog).getByText("This is set by your shell profile, so you can’t switch here.")).toBeTruthy();
    expect(within(dialog).queryByRole("button", { name: "Disconnect" })).toBeNull();
  });

  it("switches the next agent to Personal only after an administrator approves the hooks of the one before", async () => {
    const plan = "/Users/dev/.openbox/admin/plan-hooks.json";
    let inits = 0;
    const init = () => (++inits === 1
      ? { lines: [ev("step", { name: "managed_hooks", status: "needs_admin", plan, tools: ["claude-code"] }), ev("result", { ok: true, pending_admin: true })] }
      : ok());
    const cli = settingsCli({
      "config get --provider claude-code": config("claude-code", { mode: "cloud" }),
      "init --provider claude-code --standalone": init,
      "init --provider codex --standalone": init,
      [`admin-apply --plan ${plan}`]: ok(),
      [`admin-finalize --plan ${plan}`]: ok({ confirmed: true }),
    });
    const { platform } = renderWith(<Settings initialTab="general" />, cli);
    const region = await screen.findByRole("region", { name: "Your plan" });
    await waitFor(() => expect(within(region).getByRole("button", { name: "Manage" })).toBeTruthy());
    fireEvent.click(within(await openPlan("Manage")).getByRole("button", { name: "Disconnect" }));
    fireEvent.click(within(screen.getByRole("alertdialog", { name: "Switch to the Personal plan?" })).getByRole("button", { name: "Switch" }));
    const dialog = await screen.findByRole("dialog", { name: platform.strings.adminTitle });
    expect(dialog.textContent).toContain(platform.strings.hooksAdmin.explain);
    // The second agent waits for the first one's administrator step.
    expect(cli.argsOf().filter((a) => a.startsWith("init"))).toHaveLength(1);
    fireEvent.click(within(dialog).getByRole("button", { name: "Continue" }));
    await waitFor(() => expect(cli.argsOf().filter((a) => a.startsWith("init"))).toHaveLength(2));
    const args = cli.argsOf();
    const secondInit = args.findLastIndex((a) => a.startsWith("init"));
    expect(args.indexOf(`admin-finalize --plan ${plan}`)).toBeLessThan(secondInit);
  });

  it("offers Upgrade to Team Plan on Personal, and Not now changes nothing", async () => {
    const cli = settingsCli();
    renderWith(<Settings initialTab="general" />, cli);
    await waitFor(() => expect(within(plan()).getByText("Personal")).toBeTruthy());
    const upgrade = await openPlan("Upgrade to the Team plan");
    expect(within(upgrade).getByText("Current")).toBeTruthy();
    const before = cli.argsOf().length;
    fireEvent.click(within(upgrade).getByRole("button", { name: "Stay on Personal" }));
    expect(screen.queryByRole("dialog", { name: "Upgrade to the Team plan" })).toBeNull();
    expect(cli.argsOf().slice(before).filter((a) => a.startsWith("auth") || a.startsWith("init"))).toEqual([]);
  });

  it("hands a server address from Upgrade to the Team plan to the sign-in, as a self-hosted dashboard", async () => {
    renderWith(<Settings initialTab="general" />, settingsCli());
    await screen.findByRole("tab", { name: "Claude Code" });
    const upgrade = await openPlan("Upgrade to the Team plan");
    fireEvent.click(within(upgrade).getByRole("button", { name: "Connect your organization" }));
    fireEvent.change(within(upgrade).getByLabelText("Organization name"), { target: { value: "acme" } });
    fireEvent.change(within(upgrade).getByLabelText(/Server address/), { target: { value: "https://ob.acme.test" } });
    fireEvent.click(within(upgrade).getByRole("button", { name: "Connect" }));
    const form = screen.getByRole("dialog", { name: "Connect your organization" });
    expect((within(form).getByLabelText("Dashboard address") as HTMLInputElement).value).toBe("https://ob.acme.test");
  });

  it("goes from Upgrade to Team Plan to the organization sign-in with the name filled in, and offers Manage once connected", async () => {
    const first = renderWith(<Settings initialTab="general" />, settingsCli());
    await waitFor(() => expect(within(plan()).getByText("Personal")).toBeTruthy());
    await screen.findByRole("tab", { name: "Claude Code" });
    const upgrade = await openPlan("Upgrade to the Team plan");
    fireEvent.click(within(upgrade).getByRole("button", { name: "Connect your organization" }));
    fireEvent.change(within(upgrade).getByLabelText("Organization name"), { target: { value: "acme" } });
    fireEvent.click(within(upgrade).getByRole("button", { name: "Connect" }));
    const form = screen.getByRole("dialog", { name: "Connect your organization" });
    expect((within(form).getByLabelText("Organization") as HTMLInputElement).value).toBe("acme");
    expect(screen.queryByRole("dialog", { name: "Upgrade to the Team plan" })).toBeNull();
    first.unmount();
    renderWith(<Settings initialTab="general" />, settingsCli({ "config get --provider claude-code": config("claude-code", { mode: "cloud" }) }));
    const org = await screen.findByRole("region", { name: "Your plan" });
    await waitFor(() => expect(within(org).getByRole("button", { name: "Manage" })).toBeTruthy());
    expect(within(org).queryByRole("button", { name: "Upgrade to the Team plan" })).toBeNull();
  });

  /** A Mac with Claude Code protected in Personal mode until `init` registers it, and `auth` reaching acme. */
  function connectCli(o: { linkTakes?: boolean; routes?: Parameters<typeof fakeCli>[0] } = {}) {
    let registered = false;
    const cloud = () => registered && o.linkTakes !== false;
    return settingsCli({
      status: () => ({ lines: [doc({ ...STATUS, mode: cloud() ? "cloud" : "standalone", tools: [{ provider: "claude-code", installed: true, selected: true, governed: true, mode: cloud() ? "cloud" : "standalone", needs_registration: !registered }] })] }),
      "config get --provider claude-code": () => config("claude-code", { mode: cloud() ? "cloud" : "standalone" }),
      auth: { lines: [ev("saved_login", { organization: "acme", backend_url: "https://ob.acme.test", core_url: "https://core.acme.test" }), ev("result", { ok: true })] },
      "init --provider claude-code": () => { registered = true; return ok(); },
      "auth --login": ok(),
      ...o.routes,
    });
  }

  async function signInToAcme() {
    await screen.findByRole("tab", { name: "Claude Code" });
    await waitFor(() => expect(within(plan()).getByText("Personal")).toBeTruthy());
    const upgrade = await openPlan("Upgrade to the Team plan");
    fireEvent.click(within(upgrade).getByRole("button", { name: "Connect your organization" }));
    fireEvent.change(within(upgrade).getByLabelText("Organization name"), { target: { value: "acme" } });
    fireEvent.click(within(upgrade).getByRole("button", { name: "Connect" }));
    const form = screen.getByRole("dialog", { name: "Connect your organization" });
    fireEvent.click(within(form).getByRole("button", { name: "Continue" }));
  }

  it("names the organization the CLI reports, even for a connection made in a terminal, over the app's own copy", async () => {
    window.localStorage.setItem("openbox.organization", JSON.stringify({ name: "stale-name", backend_url: "https://ob.acme.test" }));
    const reported = value("organization", "acme.dev", "user", { read_only: true });
    renderWith(<Settings initialTab="general" />, settingsCli({ "config get --provider claude-code": config("claude-code", { mode: "cloud", values: [reported] }) }));
    const region = await screen.findByRole("region", { name: "Your plan" });
    expect(await within(region).findByText("acme.dev")).toBeTruthy();
    expect(within(region).queryByText("stale-name")).toBeNull();
    expect(within(region).getByText("acme.dev").closest("[data-user-content]")).not.toBeNull();
    window.localStorage.removeItem("openbox.organization");
  });

  it("names no organization when the CLI reports none saved, whatever the app kept", async () => {
    window.localStorage.setItem("openbox.organization", JSON.stringify({ name: "stale-name", backend_url: "https://ob.acme.test" }));
    const none = value("organization", null, "unset", { read_only: true });
    renderWith(<Settings initialTab="general" />, settingsCli({ "config get --provider claude-code": config("claude-code", { mode: "cloud", values: [none] }) }));
    const region = await screen.findByRole("region", { name: "Your plan" });
    await within(region).findByText("https://ob.acme.test");
    expect(within(region).queryByText("stale-name")).toBeNull();
    window.localStorage.removeItem("openbox.organization");
  });

  it("connects an organization through a review, and says its rules apply only once status shows the agent in Organization mode", async () => {
    const cli = connectCli();
    renderWith(<Settings initialTab="general" />, cli);
    await signInToAcme();
    const review = await screen.findByRole("dialog", { name: "Review organization" });
    // Nothing is set up while the developer reviews.
    expect(cli.argsOf().filter((c) => c.startsWith("auth") || c.startsWith("init") || c === "config set")).toEqual(["auth"]);
    const organization = within(review).getByRole("region", { name: "Organization" });
    expect(within(organization).getByText("acme")).toBeTruthy();
    expect(within(organization).getByText("Pending")).toBeTruthy();
    expect(within(organization).getByText("https://ob.acme.test")).toBeTruthy();
    expect(within(review).getByRole("checkbox", { name: "Protect Claude Code" }).getAttribute("aria-checked")).toBe("true");
    expect(within(review).getByRole("region", { name: "Required rules and reviewer" }).textContent).toContain("Not available until linked");
    expect(within(review).getByRole("region", { name: "Your organization always receives" }).textContent).toContain("For every agent action: what kind it was");
    await waitFor(() => expect(within(review).getByText("Send prompts and command text")).toBeTruthy());
    expect(within(review).getAllByRole("button").map((b) => b.textContent).slice(-2)).toEqual(["Back", "Confirm"]);
    fireEvent.click(within(review).getByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(cli.argsOf().filter((c) => c.startsWith("auth") || c.startsWith("init"))).toEqual(["auth", "init --provider claude-code", "auth --login"]);
    await waitFor(() => expect(within(plan()).getByRole("status").textContent).toBe("Connected to acme. Your organization’s rules apply to Claude Code."));
    // The plan names it, as the developer's own data.
    expect(within(plan()).getAllByText("acme").every((el) => el.closest("[data-user-content]"))).toBe(true);
  });

  it("keeps the organization pending when status still shows the agent in Personal mode after linking", async () => {
    const cli = connectCli({ linkTakes: false });
    renderWith(<Settings initialTab="general" />, cli);
    await signInToAcme();
    const review = await screen.findByRole("dialog", { name: "Review organization" });
    await waitFor(() => expect(within(review).getByRole<HTMLButtonElement>("button", { name: "Confirm" }).disabled).toBe(false));
    fireEvent.click(within(review).getByRole("button", { name: "Confirm" }));
    expect((await within(review).findByRole("alert")).textContent).toContain("Claude Code still uses Personal mode. Your organization’s rules don’t apply to it yet.");
    expect(within(review).getByText("Pending")).toBeTruthy();
    expect(screen.queryByText(/Your organization’s rules apply to/)).toBeNull();
  });

  it("leaves a personal setup untouched when the sign-in fails: no agent is set up and no setting is saved", async () => {
    const cli = connectCli({ routes: { auth: fail("login_failed", "login failed: access denied\n  No login was written.") } });
    renderWith(<Settings initialTab="general" />, cli);
    await signInToAcme();
    const form = screen.getByRole("dialog", { name: "Connect your organization" });
    expect((await within(form).findByRole("alert")).textContent).toContain("access denied");
    expect(form.textContent).toContain("Your agents, rules and sharing settings are unchanged.");
    fireEvent.click(within(form).getByRole("button", { name: "Cancel" }));
    expect(within(plan()).getByText("Personal")).toBeTruthy();
    expect(cli.argsOf().filter((c) => c.startsWith("auth") || c.startsWith("init") || c.startsWith("config set") || c.startsWith("rules"))).toEqual(["auth"]);
    expect(savesOf(cli)).toEqual([]);
  });

  it("turns team suggestions off on Personal through the save bar, keeping the choice on this Mac only", async () => {
    localStorage.removeItem("openbox.team-suggestions");
    const cli = settingsCli();
    renderWith(<Settings initialTab="general" />, cli);
    const toggle = await screen.findByRole("switch", { name: "Show team suggestions" });
    expect(toggle.getAttribute("aria-checked")).toBe("true");
    const before = cli.argsOf().length;
    fireEvent.click(toggle);
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(saveBar()).toBeNull());
    expect(readTeamSuggestions(localStorage).hidden).toBe(true);
    expect(screen.getByRole("switch", { name: "Show team suggestions" }).getAttribute("aria-checked")).toBe("false");
    expect(cli.argsOf().slice(before).filter((a) => a.startsWith("config set"))).toEqual([]);
    localStorage.removeItem("openbox.team-suggestions");
  });

  it("offers no team suggestions switch in Organization mode", async () => {
    renderWith(<Settings initialTab="general" />, settingsCli({ "config get --provider claude-code": config("claude-code", { mode: "cloud" }) }));
    const org = await screen.findByRole("region", { name: "Your plan" });
    await waitFor(() => expect(within(org).getByText("Team")).toBeTruthy());
    expect(screen.queryByRole("switch", { name: "Show team suggestions" })).toBeNull();
  });

  it("holds an appearance change for the save bar, and changes the window's look only on Save", async () => {
    renderWith(<Settings initialTab="general" />, settingsCli());
    await screen.findByRole("region", { name: "Your plan" });
    expect(shownIn("Appearance")).toBe("System");
    expect(itemsOf("Appearance")).toEqual(["System", "Light", "Dark"]);
    pick("Appearance", "Dark");
    expect(shownIn("Appearance")).toBe("Dark");
    expect(localStorage.getItem("openbox.theme")).toBeNull();
    expect(document.documentElement.dataset.theme).toBe("light");
    expect(within(saveBar()!).getByText("1 unsaved change")).toBeTruthy();
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(saveBar()).toBeNull());
    expect(localStorage.getItem("openbox.theme")).toBe("dark");
    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(shownIn("Appearance")).toBe("Dark");
  });

  it("restores the saved appearance on Discard, without touching the window", async () => {
    localStorage.setItem("openbox.theme", "dark");
    renderWith(<Settings initialTab="general" />, settingsCli());
    await screen.findByRole("region", { name: "Your plan" });
    pick("Appearance", "Light");
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Discard" }));
    expect(saveBar()).toBeNull();
    expect(shownIn("Appearance")).toBe("Dark");
    expect(localStorage.getItem("openbox.theme")).toBe("dark");
    expect(document.documentElement.dataset.theme).toBe("dark");
  });

  it("offers only encrypted backup and restore controls in General", async () => {
    const cli = settingsCli();
    const transfer = {
      status: vi.fn().mockResolvedValue({ historyAvailable: false, recoveryRequired: false }),
      recover: vi.fn(), choose: vi.fn(), export: vi.fn(), preview: vi.fn(), apply: vi.fn(), cancel: vi.fn(),
    };
    renderWith(<Settings initialTab="general" />, cli, fakePlatform(cli, { backupTransfer: transfer }));
    expect(await screen.findByRole("button", { name: "Export backup" })).toBeTruthy();
    expect(screen.getByRole("button", { name: "Restore backup" })).toBeTruthy();
    expect(screen.queryByText(/SQLite snapshot/i)).toBeNull();
  });

  describe("notifications", () => {
    const NOTIFY = "Tell me when an agent stops being checked";
    const notifySwitch = () => screen.getByRole<HTMLButtonElement>("switch", { name: NOTIFY });
    const notifyRow = () => notifySwitch().closest('[data-slot="settings-item"]') as HTMLElement;
    /** Settings → General once the saved choice is read. */
    async function general(cli = settingsCli(), platform = fakePlatform(cli)) {
      const view = renderWith(<Settings initialTab="general" />, cli, platform);
      await waitFor(() => expect(notifySwitch().disabled).toBe(false));
      return view;
    }

    it("is a switch, on by default, with macOS's part said under it and nothing asked of macOS", async () => {
      const { platform } = await general();
      expect(notifySwitch().getAttribute("aria-checked")).toBe("true");
      expect(within(notifyRow()).getByText("macOS still decides whether Catalyst’s notifications appear.")).toBeTruthy();
      expect(within(notifyRow()).queryByRole("button", { name: /Turn on/ })).toBeNull();
      expect(platform.notifications.setEnabled).not.toHaveBeenCalled();
      expect(saveBar()).toBeNull();
    });

    it("holds a change for the save bar, saves it on Save, and shows the saved value when Settings opens again", async () => {
      const cli = settingsCli();
      const platform = fakePlatform(cli);
      const { unmount } = await general(cli, platform);
      fireEvent.click(notifySwitch());
      expect(notifySwitch().getAttribute("aria-checked")).toBe("false");
      expect(within(saveBar()!).getByText("1 unsaved change")).toBeTruthy();
      expect(platform.notifications.setEnabled).not.toHaveBeenCalled();
      fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
      await waitFor(() => expect(saveBar()).toBeNull());
      expect(platform.notifications.setEnabled).toHaveBeenCalledExactlyOnceWith(false);
      expect(notifySwitch().getAttribute("aria-checked")).toBe("false");
      expect(savesOf(cli)).toEqual([]);

      unmount();
      await general(cli, platform);
      expect(notifySwitch().getAttribute("aria-checked")).toBe("false");
      expect(saveBar()).toBeNull();
    });

    it("restores the saved value on Discard without saving anything", async () => {
      const cli = settingsCli();
      const platform = fakePlatform(cli, { notifications: fakeNotifications(false) });
      await general(cli, platform);
      expect(notifySwitch().getAttribute("aria-checked")).toBe("false");
      fireEvent.click(notifySwitch());
      expect(notifySwitch().getAttribute("aria-checked")).toBe("true");
      fireEvent.click(within(saveBar()!).getByRole("button", { name: "Discard" }));
      expect(saveBar()).toBeNull();
      expect(notifySwitch().getAttribute("aria-checked")).toBe("false");
      expect(platform.notifications.setEnabled).not.toHaveBeenCalled();
    });

    it("keeps the change and says why when it could not be saved", async () => {
      const cli = settingsCli();
      const notifications = fakeNotifications();
      notifications.setEnabled.mockRejectedValueOnce(new Error("disk full"));
      await general(cli, fakePlatform(cli, { notifications }));
      fireEvent.click(notifySwitch());
      fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
      expect((await within(saveBar()!).findByRole("alert")).textContent).toContain("Couldn’t save notification settings. Try again.");
      expect(notifySwitch().getAttribute("aria-checked")).toBe("false");
      expect(within(saveBar()!).getByText("1 unsaved change")).toBeTruthy();
    });

    it("reads the choice back after saving and keeps the change when it did not take", async () => {
      const cli = settingsCli();
      const notifications = fakeNotifications();
      notifications.setEnabled.mockImplementationOnce(async () => undefined);
      await general(cli, fakePlatform(cli, { notifications }));
      fireEvent.click(notifySwitch());
      fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
      expect((await within(saveBar()!).findByRole("alert")).textContent).toContain("Couldn’t save notification settings. Try again.");
      expect(within(saveBar()!).getByText(/Choose Save to try again/)).toBeTruthy();
    });

    it("opens macOS's notification settings at once, without a change to save", async () => {
      const { platform } = await general();
      fireEvent.click(within(notifyRow()).getByRole("button", { name: "Open notification settings…" }));
      expect(platform.notifications.openSettings).toHaveBeenCalledOnce();
      expect(saveBar()).toBeNull();
    });

    it.each([[macosStrings, "System Settings"], [windowsStrings, "Windows Settings"]] as const)("names the system settings for $0.device when opening them fails", async (strings, name) => {
      const cli = settingsCli();
      const notifications = fakeNotifications();
      notifications.openSettings.mockRejectedValueOnce(new Error("no handler"));
      await general(cli, fakePlatform(cli, { strings, notifications }));
      fireEvent.click(within(notifyRow()).getByRole("button", { name: "Open notification settings…" }));
      expect((await within(notifyRow()).findByRole("alert")).textContent).toContain(`${name} couldn’t be opened: no handler`);
    });

    it("keeps the switch off limits and says why when the saved choice cannot be read", async () => {
      const cli = settingsCli();
      const notifications = fakeNotifications();
      notifications.enabled.mockRejectedValueOnce(new Error("unreadable"));
      renderWith(<Settings initialTab="general" />, cli, fakePlatform(cli, { notifications }));
      expect((await screen.findByText(/Catalyst couldn’t read this setting: unreadable/)).closest('[data-slot="settings-item"]')).toBe(notifyRow());
      expect(notifySwitch().disabled).toBe(true);
    });
  });

  it("offers one default model list across agents, named for people, and holds the pick for the save bar", async () => {
    const cli = settingsCli({ "config set": ok({ changes: [] }) });
    renderWith(<Settings initialTab="claude-code" />, cli);
    const model = await screen.findByRole("region", { name: "Claude Code" });
    await waitFor(() => expect(shownIn("Default model")).toBe("Claude Opus 5.5 · Claude Code"));
    expect(within(model).getByText("Model for understanding your requests")).toBeTruthy();
    expect(within(model).getByText("Reads your requests and writes rules from them.")).toBeTruthy();
    expect(itemsOf("Default model")).toEqual(["Claude Opus 5.5 · Claude Code", "Claude Sonnet 5 · Claude Code", "GPT 6 Codex · Codex", "Muse Large · Muse Code"]);
    expect(itemsOf("Default effort")).toEqual(["Default", "High", "Max"]);
    pick("Default model", "GPT 6 Codex · Codex");
    expect(shownIn("Default effort")).toBe("High");
    expect(within(saveBar()!).getByText("2 unsaved changes")).toBeTruthy();
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(savesOf(cli)).toHaveLength(1));
    expect(savesOf(cli)[0]).toEqual({
      provider: "claude-code", verify_inference: true,
      changes: { "inference.default.provider": "codex", "inference.default.model": "gpt-6-codex", "inference.default.effort": "high" },
    });
    await waitFor(() => expect(saveBar()).toBeNull());
  });

  it("asks for a default model when none is saved", async () => {
    renderWith(<Settings initialTab="claude-code" />, settingsCli({ "config get --provider claude-code": config("claude-code", { fallback: null }) }));
    const model = await screen.findByRole("region", { name: "Claude Code" });
    await waitFor(() => expect(shownIn("Default model")).toBe("Choose a model"));
    expect(within(model).getByText("Choose the model that reads your requests and writes rules from them.")).toBeTruthy();
    expect(itemsOf("Default model")[0]).toBe("(Choose a model)");
  });

  it("ends with Remove Catalyst, whose Uninstall Catalyst asks first, and has no commit stamping", async () => {
    const cli = settingsCli();
    renderWith(<Settings initialTab="uninstall" />, cli);
    await screen.findByRole("tab", { name: "Claude Code" });
    expect(screen.getByRole("tab", { name: "General" }).getAttribute("aria-selected")).toBe("true");
    const remove = screen.getByRole("region", { name: "Remove Catalyst" });
    expect(remove.textContent).toContain("Remove the app, its checks and local history.");
    fireEvent.click(within(remove).getByRole("button", { name: "Uninstall" }));
    expect(screen.getByRole("alertdialog", { name: "Uninstall Catalyst?" })).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(cli.argsOf().some((a) => a.startsWith("uninstall"))).toBe(false);
    expect(screen.queryByText(/Commit stamping|Stamp commits/i)).toBeNull();
  });

  it("says who decides: the built-in checks' preset and Agent Sync, in the design's words", async () => {
    renderWith(<Settings initialTab="general" />, settingsCli({ "config schema": { lines: [doc({ keys: [...KEYS, bool("multiplayer")] })] } }));
    const who = await screen.findByRole("region", { name: "Who decides" });
    await waitFor(() => expect(within(who).getByText("Built-in checks")).toBeTruthy());
    expect(who.textContent).toContain("Catalyst blocks clear harms, and warns about other risky actions and about private data leaving your device.");
    expect(within(who).getByRole("switch", { name: "Agent Sync" })).toBeTruthy();
    expect(who.textContent).toContain("Let chats in the same project see what each other is editing on this Mac.");
  });

  it("changes the built-in checks in Rules, from an outline button in the row's control slot", async () => {
    const navigate = vi.fn();
    const cli = settingsCli();
    renderWith(<ShellContext.Provider value={fakeShell({ navigate })}><Settings initialTab="general" /></ShellContext.Provider>, cli);
    const who = await screen.findByRole("region", { name: "Who decides" });
    const row = (await within(who).findByText("Built-in checks")).closest('[data-slot="settings-item"]') as HTMLElement;
    const change = within(row).getByRole("button", { name: "Change in Rules" });
    expect(change.getAttribute("data-variant")).toBe("outline");
    expect(change.getAttribute("data-size")).toBe("sm");
    fireEvent.click(change);
    expect(navigate).toHaveBeenCalledWith("rules");
  });

  it("pauses Catalyst from General with the shared lifecycle action", async () => {
    const cli = settingsCli();
    const active = { phase: "active", eligible: true, busy: false, message: "", reason: "" } as const;
    const protectionLifecycle = { status: vi.fn(async () => active), subscribe: vi.fn(async () => () => undefined), change: vi.fn(async () => ({ ...active, phase: "paused" as const })) };
    renderWith(<Settings initialTab="general" />, cli, fakePlatform(cli, { protectionLifecycle }));
    const catalyst = await screen.findByRole("region", { name: "Catalyst" });
    expect(within(catalyst).getByText("Pause Catalyst")).toBeTruthy();
    fireEvent.click(await within(catalyst).findByRole("button", { name: "Pause" }));
    await waitFor(() => expect(protectionLifecycle.change).toHaveBeenCalledWith("pause"));
    expect(await within(catalyst).findByText("Catalyst is paused")).toBeTruthy();
    expect(within(catalyst).getByRole("button", { name: "Resume" })).toBeTruthy();
  });
});

describe("An agent's tab", () => {
  it("groups what is sent to Catalyst, the goal rules, and Advanced, and holds each change for the save bar", async () => {
    const cli = settingsCli({ status: statusOf(["claude-code"], { mode: "cloud" }), "config set": ok({ changes: [] }) });
    renderWith(<Settings initialTab="claude-code" />, cli);
    const sent = await screen.findByRole("region", { name: "Sent to your organization" });
    // Session content moved to Privacy, where it is one switch for every agent.
    expect(within(sent).getAllByRole("switch").map((s) => s.getAttribute("aria-label"))).toEqual(["Send activity to OpenBox", "Send token usage"]);
    expect(within(sent).getByText("How much each reply cost and which model wrote it is sent to your organization’s OpenBox dashboard. Off: it’s still kept on this Mac for Costs.")).toBeTruthy();
    expect(sent.textContent).not.toMatch(/Nothing leaves|Secrets are removed first/);
    fireEvent.click(within(sent).getByRole("switch", { name: "Send token usage" }));
    expect(within(saveBar()!).getByText("1 unsaved change")).toBeTruthy();
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(savesOf(cli)).toEqual([{ provider: "claude-code", changes: { finops: false } }]));
  });

  it("shows the connection, the model and a way to check the connection for the agent", async () => {
    const cli = settingsCli();
    const sessions = { open: vi.fn(), close: vi.fn(), list: vi.fn(async () => []), subscribe: vi.fn(async () => () => undefined) };
    renderWith(<Settings initialTab="claude-code" />, cli, fakePlatform(cli, { bundledSessions: sessions as never }));
    const agent = await screen.findByRole("region", { name: "Claude Code" });
    await waitFor(() => expect(within(agent).getByText("Checks on")).toBeTruthy());
    expect(within(agent).getByText("Connection")).toBeTruthy();
    expect(within(agent).getByText("Model for understanding your requests")).toBeTruthy();
    expect(within(agent).getByText("Check the connection")).toBeTruthy();
    expect(within(agent).getByRole("button", { name: "Open Claude Code" })).toBeTruthy();
  });

  it("changes only the recording preference on Privacy: analytics stays as it was, and says when recording changes (F29)", async () => {
    const cli = settingsCli({
      status: statusOf(["claude-code"], { mode: "cloud" }),
      "config get --provider claude-code": [config("claude-code"), config("claude-code", { values: [value("content_capture", true)] })],
      "config set": ok({ changes: [{ key: "content_capture", value: true, applies: "immediate" }] }),
    });
    renderWith(<Settings initialTab="privacy" />, cli);
    const capture = await screen.findByRole("switch", { name: "Save chat content" });
    const row = capture.closest('[data-slot="settings-item"]') as HTMLElement;
    expect(within(row).getByText("Applies from now on. Older records, and your agents’ own chat history, are kept.")).toBeTruthy();
    fireEvent.click(capture);
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(saveBar()).toBeNull());
    expect(savesOf(cli)).toEqual([{ provider: "claude-code", changes: { content_capture: true } }]);
    expect(cli.argsOf().filter((a) => a.startsWith("analytics"))).toEqual([]);
    await waitFor(() => expect(capture.getAttribute("aria-checked")).toBe("true"));
    expect(screen.queryByText("A saved setting didn’t take effect")).toBeNull();
  });

  it("says recording changes only after setting the agents up again when the CLI declares it", async () => {
    const reinit = KEYS.map((k) => (k.key === "content_capture" ? { ...k, applies: "reinit" } : k));
    renderWith(<Settings initialTab="privacy" />, settingsCli({ "config schema": { lines: [doc({ keys: reinit })] } }));
    const capture = await screen.findByRole("switch", { name: "Save chat content" });
    const row = capture.closest('[data-slot="settings-item"]') as HTMLElement;
    expect(within(row).getByText("Applies after each agent is set up again.")).toBeTruthy();
    expect(row.textContent).toContain("Keep prompts and action details in local history.");
  });

  it("reads a saved value back, shows what the tool holds, and names who kept it", async () => {
    const env = value("telemetry", true, "env", { read_only: false, reason: "OPENBOX_TELEMETRY" });
    const cli = settingsCli({
      "config get --provider claude-code": [config("claude-code"), config("claude-code", { values: [env] })],
      "config set": ok({ changes: [] }),
    });
    renderWith(<Settings initialTab="claude-code" />, cli);
    const usage = await screen.findByRole("switch", { name: "Record token usage" });
    fireEvent.click(usage);
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    expect(await screen.findByText("Send activity to OpenBox reads On after saving. Another program on this Mac controls this setting.")).toBeTruthy();
    expect(usage.getAttribute("aria-checked")).toBe("true");
    expect(saveBar()).toBeNull();
  });

  it("names a managed lock as managed settings, with its path as the developer's own data", async () => {
    const managed = value("telemetry", true, "managed", { read_only: true, reason: "/Library/Application Support/OpenBox/managed.json" });
    renderWith(<Settings initialTab="claude-code" />, settingsCli({ "config get --provider claude-code": config("claude-code", { values: [managed] }) }));
    const usage = await screen.findByRole<HTMLButtonElement>("switch", { name: "Record token usage" });
    await waitFor(() => expect(usage.disabled).toBe(true));
    const row = usage.closest('[data-slot="settings-item"]') as HTMLElement;
    expect(within(row).getByText("Locked by your organization")).toBeTruthy();
    expect(row.textContent).not.toContain("managed.json");
  });

  it("drops a change undone before Save, and Discard drops them all", async () => {
    renderWith(<Settings initialTab="claude-code" />, settingsCli());
    const usage = await screen.findByRole("switch", { name: "Record token usage" });
    fireEvent.click(usage);
    fireEvent.click(usage);
    expect(saveBar()).toBeNull();
    fireEvent.click(usage);
    fireEvent.click(screen.getByRole("switch", { name: "Remember goals and chat rules" }));
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Discard" }));
    expect(saveBar()).toBeNull();
    expect(usage.getAttribute("aria-checked")).toBe("true");
  });

  it("disables the drift action, model and effort while the agent is not kept on its goal", async () => {
    const cli = settingsCli({ "config get --provider claude-code": config("claude-code", { values: [value(AUTONOMOUS_JUDGING_KEY, false)] }) });
    renderWith(<Settings initialTab="claude-code" />, cli);
    const rules = await screen.findByRole("region", { name: "Goal and chat rules" });
    expect(within(rules).queryByRole("combobox", { name: "When the agent goes off its goal" })).toBeNull();
    const pops = () => ["Checking model", "Checking effort"].map((l) => (within(rules).getByRole("combobox", { name: l }) as HTMLButtonElement).disabled);
    expect(pops()).toEqual([false, false]);
    fireEvent.click(within(rules).getByRole("switch", { name: "Remember goals and chat rules" }));
    expect(pops()).toEqual([true, true]);
  });

  it("offers one goal check model list, the agent's own models first, and saves another agent's model as a checked pair", async () => {
    const cli = settingsCli({ "config set": ok({ changes: [] }) });
    renderWith(<Settings initialTab="codex" />, cli);
    await waitFor(() => expect(shownIn("Checking model")).toBe("GPT 6 Codex · Codex"));
    expect(shownIn("Checking effort")).toBe("Medium");
    expect(itemsOf("Checking model")).toEqual(["GPT 6 Codex · Codex", "Claude Opus 5.5 · Claude Code", "Claude Sonnet 5 · Claude Code", "Muse Large · Muse Code"]);
    expect(screen.queryByText(/Same as/)).toBeNull();
    pick("Checking model", "Claude Opus 5.5 · Claude Code");
    // The effort follows to one the new model supports.
    expect(shownIn("Checking effort")).toBe("High");
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(savesOf(cli)).toHaveLength(1));
    expect(savesOf(cli)[0]).toEqual({ provider: "codex", verify_inference: true, changes: { "inference.provider": "claude-code", "inference.model": "claude-opus-5-5", "inference.effort": "high" } });
  });

  it("can configure the coding-agent checker when autonomous judging is on and goal checks are off", async () => {
    const cli = settingsCli({
      "config get --provider codex": config("codex", { values: [
        value(AUTONOMOUS_JUDGING_KEY, true),
        value("local_constraints.enabled", false),
      ] }),
      "config set": ok({ changes: [] }),
    });
    renderWith(<Settings initialTab="codex" />, cli);
    await screen.findByRole("combobox", { name: "Checking model" });
    expect(screen.queryByRole("combobox", { name: "When the agent goes off its goal" })).toBeNull();
    pick("Checking model", "Claude Opus 5.5 · Claude Code");
    pick("Checking effort", "Max");
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(savesOf(cli)[0]).toEqual({
      provider: "codex",
      verify_inference: true,
      changes: { "inference.provider": "claude-code", "inference.model": "claude-opus-5-5", "inference.effort": "max" },
    }));
  });

  it("saves the agent's own model as checking with the agent itself", async () => {
    const cli = settingsCli({ "config get --provider codex": config("codex", { checker: ["claude-code", "claude-opus-5-5", "high"] }), "config set": ok({ changes: [] }) });
    renderWith(<Settings initialTab="codex" />, cli);
    await waitFor(() => expect(shownIn("Checking model")).toBe("Claude Opus 5.5 · Claude Code"));
    pick("Checking model", "GPT 6 Codex · Codex");
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(savesOf(cli)[0]).toEqual({ provider: "codex", verify_inference: true, changes: { "inference.provider": "same", "inference.model": "gpt-6-codex", "inference.effort": "high" } }));
  });

  it("checks a new model on Save, keeps the change when the check fails, and saves it on retry", async () => {
    const cli = settingsCli({ "config set": [fail("inference_unverified", "The availability check timed out."), ok({ changes: [] })] });
    const finishCheck = cli.holdCall("config set", 0);
    renderWith(<Settings initialTab="claude-code" />, cli);
    await waitFor(() => expect(shownIn("Checking model")).toBe("Claude Opus 5.5 · Claude Code"));
    pick("Checking model", "Claude Sonnet 5 · Claude Code");
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    const checking = await within(saveBar()!).findByRole<HTMLButtonElement>("button", { name: "Checking…" });
    expect(checking.disabled).toBe(true);
    expect(within(saveBar()!).getByText("Checking the model…")).toBeTruthy();
    await act(async () => finishCheck());
    expect((await within(saveBar()!).findByRole("alert")).textContent).toContain("timed out");
    expect(shownIn("Checking model")).toBe("Claude Sonnet 5 · Claude Code");
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(saveBar()).toBeNull());
    expect(savesOf(cli)).toHaveLength(2);
  });

  it("keeps a signed-out checker chosen, says so, offers no other signed-out agent, and signs it in there", async () => {
    let signedIn = false;
    const claude = () => (signedIn ? { provider: "claude-code", sign_in: "signed_in" } : { provider: "claude-code", available: false, reason: "run claude auth login", sign_in: "signed_out" });
    const cli = settingsCli({
      "config get --provider codex": () => config("codex", { checker: ["claude-code", "claude-opus-5-5", "high"], options: [claude(), { provider: "codex" }, { provider: "muse", available: false, sign_in: "signed_out" }] }),
      "lms login --provider claude-code": () => {
        signedIn = true;
        return { lines: [ev("open_url", { url: "https://claude.example.test/authorize", expires_in: 300 }), ev("result", { ok: true, provider: "claude-code", sign_in: "signed_in" })] };
      },
    });
    renderWith(<Settings initialTab="codex" />, cli);
    await waitFor(() => expect(shownIn("Checking model")).toBe("Claude Opus 5.5 · Claude Code (signed out)"));
    expect(itemsOf("Checking model")).toEqual(["GPT 6 Codex · Codex", "Claude Opus 5.5 · Claude Code (signed out)", "Claude Sonnet 5 · Claude Code (signed out)"]);
    const row = () => screen.getByRole("combobox", { name: "Checking model" }).closest('[data-slot="settings-item"]') as HTMLElement;
    expect(within(row()).getByRole("alert").textContent).toBe("Claude Code is signed out, so Catalyst can’t use it.");
    expect(within(row()).queryByText("run claude auth login")).toBeNull();
    fireEvent.click(within(row()).getByRole("button", { name: "Sign in to Claude Code" }));
    await waitFor(() => expect(shownIn("Checking model")).toBe("Claude Opus 5.5 · Claude Code"));
    expect(within(row()).queryByRole("alert")).toBeNull();
  });

  it("names a chosen model that is unavailable for a reason other than sign-in, without Sign in…", async () => {
    const options = [{ provider: "claude-code", available: false, reason: "install claude and add it to PATH" }, { provider: "codex" }];
    renderWith(<Settings initialTab="codex" />, settingsCli({ "config get --provider codex": config("codex", { checker: ["claude-code", "claude-opus-5-5", "high"], options }) }));
    const row = await waitFor(() => screen.getByRole("combobox", { name: "Checking model" }).closest('[data-slot="settings-item"]') as HTMLElement);
    expect((await within(row).findByRole("alert")).textContent).toBe("Claude Code isn’t available, so Catalyst can’t use it.");
    expect(within(row).getByText("install claude and add it to PATH")).toBeTruthy();
    expect(within(row).queryByRole("button", { name: "Sign in to Claude Code" })).toBeNull();
  });

  it("keeps Organization Advanced closed and holds the approver wait in seconds", async () => {
    const cli = settingsCli({ status: statusOf(["claude-code"], { mode: "cloud" }), "config get --provider claude-code": config("claude-code", { mode: "cloud" }), "config set": ok({ changes: [] }) });
    renderWith(<Settings initialTab="claude-code" />, cli);
    await screen.findByRole("region", { name: "Sent to your organization" });
    expect(screen.queryByRole("switch", { name: "Detect secrets" })).toBeNull();
    await openAdvanced();
    expect(screen.getByRole("switch", { name: "Show findings in the chat" })).toBeTruthy();
    expect(screen.getByText("Catalyst hides them on this Mac before anything is saved or sent. It may miss some.")).toBeTruthy();
    expect(screen.getByRole("switch", { name: "Send activity straight away" })).toBeTruthy();
    expect(screen.getByRole("switch", { name: "Apply organization rules" })).toBeTruthy();
    const seconds = screen.getByRole<HTMLInputElement>("spinbutton", { name: "Seconds to wait for an answer" });
    expect(seconds.value).toBe("30");
    expect(screen.getByText("0 blocks straight away.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "More seconds" }));
    expect(seconds.value).toBe("35");
    fireEvent.change(seconds, { target: { value: "9999" } });
    expect(seconds.value).toBe("3600");
    fireEvent.change(seconds, { target: { value: "60" } });
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(savesOf(cli)).toEqual([{ provider: "claude-code", changes: { approval_hold_ms: 60000 } }]));
  });

  it("shows that a Personal warning does not wait for approval", async () => {
    renderWith(<Settings initialTab="claude-code" />, settingsCli());
    await openAdvanced();
    expect(await screen.findByText("Catalyst pauses the action. You answer in Claude Code’s chat, unless you’ve let your agent decide.")).toBeTruthy();
    expect(screen.queryByRole("spinbutton", { name: "Seconds to wait for an answer" })).toBeNull();
  });

  it("offers Apply organization rules with an organization", async () => {
    renderWith(<Settings initialTab="claude-code" />, settingsCli({ "config get --provider claude-code": config("claude-code", { mode: "cloud" }) }));
    await openAdvanced();
    expect(await screen.findByRole("switch", { name: "Apply organization rules" })).toBeTruthy();
  });

  it("says a value is set by the shell profile only on the row it overrides, and locks that row", async () => {
    const env = value("telemetry", false, "env", { read_only: true, reason: "OPENBOX_TELEMETRY" });
    renderWith(<Settings initialTab="claude-code" />, settingsCli({ "config get --provider claude-code": config("claude-code", { values: [env] }) }));
    const telemetry = await screen.findByRole<HTMLButtonElement>("switch", { name: "Record token usage" });
    await waitFor(() => expect(telemetry.disabled).toBe(true));
    const row = telemetry.closest('[data-slot="settings-item"]') as HTMLElement;
    expect(within(row).getByText("Set by your shell profile")).toBeTruthy();
    expect(screen.getAllByText("Set by your shell profile")).toHaveLength(1);
  });

  it("asks to protect an agent that is selected but not protected", async () => {
    const onOpenAgents = vi.fn();
    renderWith(<Settings initialTab="claude-code" onOpenAgents={onOpenAgents} />, settingsCli({ status: { lines: [doc({ ...STATUS, tools: tools(["claude-code"], []) })] } }));
    expect(await screen.findByText("Claude Code isn’t checked yet")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Set up Claude Code" }));
    expect(onOpenAgents).toHaveBeenCalledOnce();
  });

  it("asks nothing about trusting hooks in Codex: its administrator-owned hooks need no approval there", async () => {
    renderWith(<Settings initialTab="codex" />, settingsCli());
    await screen.findByRole("region", { name: "Activity settings" });
    expect(document.body.textContent).not.toMatch(/approve OpenBox again|Trust OpenBox|\/hooks/);
  });

  it("asks before another tab replaces unsaved edits: Cancel stays, Save saves them and then switches", async () => {
    const cli = settingsCli({ "config set": ok({ changes: [] }) });
    renderWith(<Settings initialTab="claude-code" />, cli);
    await waitFor(() => expect(shownIn("Checking model")).toBe("Claude Opus 5.5 · Claude Code"));
    pick("Checking model", "Claude Sonnet 5 · Claude Code");
    fireEvent.click(screen.getByRole("tab", { name: "Codex" }));
    let ask = screen.getByRole("dialog", { name: "Save your changes?" });
    expect(ask.textContent).toContain("1 unsaved change here.");
    expect(within(ask).getAllByRole("button").map((b) => b.textContent)).toEqual(["Discard", "Cancel", "Save"]);
    fireEvent.click(within(ask).getByRole("button", { name: "Cancel" }));
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(screen.getByRole("tab", { name: "Claude Code" }).getAttribute("aria-selected")).toBe("true");
    expect(shownIn("Checking model")).toBe("Claude Sonnet 5 · Claude Code");
    expect(savesOf(cli)).toEqual([]);

    fireEvent.click(screen.getByRole("tab", { name: "Codex" }));
    ask = screen.getByRole("dialog", { name: "Save your changes?" });
    fireEvent.click(within(ask).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(screen.getByRole("tab", { name: "Codex" }).getAttribute("aria-selected")).toBe("true"));
    expect(savesOf(cli)).toEqual([{ provider: "claude-code", verify_inference: true, changes: { "inference.provider": "same", "inference.model": "claude-sonnet-5", "inference.effort": "default" } }]);
    await waitFor(() => expect(shownIn("Checking model")).toBe("GPT 6 Codex · Codex"));
    expect(saveBar()).toBeNull();
  });

  it("drops unsaved edits and switches tabs on Discard", async () => {
    const cli = settingsCli();
    renderWith(<Settings initialTab="claude-code" />, cli);
    fireEvent.click(await screen.findByRole("switch", { name: "Record token usage" }));
    fireEvent.click(screen.getByRole("tab", { name: "Privacy" }));
    fireEvent.click(within(screen.getByRole("dialog", { name: "Save your changes?" })).getByRole("button", { name: "Discard" }));
    await waitFor(() => expect(screen.getByRole("tab", { name: "Privacy" }).getAttribute("aria-selected")).toBe("true"));
    expect(saveBar()).toBeNull();
    fireEvent.click(screen.getByRole("tab", { name: "Claude Code" }));
    expect((await screen.findByRole("switch", { name: "Record token usage" })).getAttribute("aria-checked")).toBe("true");
    expect(savesOf(cli)).toEqual([]);
  });

  it("stays on its tab when a Save from the question fails, with the error in the save bar", async () => {
    renderWith(<Settings initialTab="claude-code" />, settingsCli({ "config set": fail("read_only", "content_capture is set by OPENBOX_CONTENT_CAPTURE") }));
    fireEvent.click(await screen.findByRole("switch", { name: "Record token usage" }));
    fireEvent.click(screen.getByRole("tab", { name: "General" }));
    fireEvent.click(within(screen.getByRole("dialog", { name: "Save your changes?" })).getByRole("button", { name: "Save" }));
    expect((await within(saveBar()!).findByRole("alert")).textContent).toContain("set by OPENBOX_CONTENT_CAPTURE");
    expect(screen.getByRole("tab", { name: "Claude Code" }).getAttribute("aria-selected")).toBe("true");
  });

  it("shows a refused change in the save bar, says the saved value still applies and how to retry", async () => {
    renderWith(<Settings initialTab="claude-code" />, settingsCli({ "config set": fail("read_only", "content_capture is set by OPENBOX_CONTENT_CAPTURE") }));
    fireEvent.click(await screen.findByRole("switch", { name: "Record token usage" }));
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    expect((await within(saveBar()!).findByRole("alert")).textContent).toContain("set by OPENBOX_CONTENT_CAPTURE");
    expect(within(saveBar()!).getByText("These changes weren’t saved. Choose Save to try again, or Discard to drop them.")).toBeTruthy();
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Discard" }));
    expect(screen.getByRole("switch", { name: "Record token usage" }).getAttribute("aria-checked")).toBe("true");
  });

  it("disables Save while saving", async () => {
    const cli = settingsCli({ "config set": ok({ changes: [] }) });
    const release = cli.hold("config set");
    renderWith(<Settings initialTab="claude-code" />, cli);
    fireEvent.click(await screen.findByRole("switch", { name: "Record token usage" }));
    const save = within(saveBar()!).getByRole<HTMLButtonElement>("button", { name: "Save" });
    fireEvent.click(save);
    await waitFor(() => expect(save.disabled).toBe(true));
    release();
  });

  it("offers to set the agent up again after a change that needs it, and does it", async () => {
    const cli = settingsCli({
      "config set": { lines: [ev("result", { ok: true, changes: [{ key: "content_capture", value: true, applies: "reinit" }] })] },
      "init --provider claude-code --standalone": ok(),
    });
    renderWith(<Settings initialTab="claude-code" />, cli);
    fireEvent.click(await screen.findByRole("switch", { name: "Record token usage" }));
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    fireEvent.click(await screen.findByRole("button", { name: "Apply now" }));
    await waitFor(() => expect(cli.argsOf()).toContain("init --provider claude-code --standalone"));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Apply now" })).toBeNull());
  });

  it("finishes a set-up-again that rewrites administrator-owned hooks only once the administrator step is done", async () => {
    const plan = "/Users/dev/.openbox/admin/plan-hooks.json";
    const cli = settingsCli({
      "config set": { lines: [ev("result", { ok: true, changes: [{ key: "content_capture", value: true, applies: "reinit" }] })] },
      "init --provider claude-code --standalone": { lines: [ev("step", { name: "managed_hooks", status: "needs_admin", plan, tools: ["claude-code"] }), ev("result", { ok: true, pending_admin: true })] },
      [`admin-apply --plan ${plan}`]: ok(),
      [`admin-finalize --plan ${plan}`]: ok({ confirmed: true }),
    });
    const { platform } = renderWith(<Settings initialTab="claude-code" />, cli);
    fireEvent.click(await screen.findByRole("switch", { name: "Record token usage" }));
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    fireEvent.click(await screen.findByRole("button", { name: "Apply now" }));
    const dialog = await screen.findByRole("dialog", { name: platform.strings.adminTitle });
    expect(dialog.textContent).toContain(platform.strings.hooksAdmin.explain);
    // Behind the dialog, the set-up-again stays offered until the administrator step is done.
    expect(screen.getByRole("button", { name: "Apply now", hidden: true })).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "Continue" }));
    await waitFor(() => expect(screen.queryByRole("button", { name: "Apply now" })).toBeNull());
    expect(cli.argsOf()).toContain(`admin-finalize --plan ${plan}`);
  });

  it("says a change that can lower protection is confirmed in a macOS prompt", async () => {
    const { platform } = renderWith(<Settings initialTab="claude-code" />, settingsCli());
    fireEvent.click(await screen.findByRole("switch", { name: "Record token usage" }));
    expect(screen.queryByText(platform.strings.systemConfirm)).toBeNull();
    fireEvent.click(screen.getByRole("switch", { name: "Remember goals and chat rules" }));
    expect(within(saveBar()!).getByText(platform.strings.systemConfirm)).toBeTruthy();
  });

  it("pins the save bar to the window's bottom, edge to edge, on an opaque brand-edged surface, with its content in the page gutter", async () => {
    renderWith(<Settings initialTab="claude-code" />, settingsCli());
    fireEvent.click(await screen.findByRole("switch", { name: "Record token usage" }));
    const classes = saveBar()?.getAttribute("class")?.split(/\s+/) ?? [];
    expect(classes).toEqual(expect.arrayContaining(["sticky", "bottom-0", "border-t-2", "border-primary", "bg-card", "shadow-lg"]));
    expect(classes.filter((c) => c.startsWith("max-w-") || c.includes("/"))).toEqual([]);
    const inner = saveBar()?.firstElementChild?.getAttribute("class")?.split(/\s+/) ?? [];
    expect(inner).toEqual(expect.arrayContaining(["bg-tint-brand", "px-(--page-gutter)"]));
    // The order of a Mac sheet's buttons: Discard, then Save last.
    expect(within(saveBar()!).getAllByRole("button").map((b) => b.textContent)).toEqual(["Discard", "Save"]);
  });
});

describe("Every tab", () => {
  /** One change on each tab, made the way a developer makes it. */
  const CHANGES: [string, string, () => Promise<void>][] = [
    ["general", "Appearance", async () => {
      await screen.findByRole("region", { name: "Your plan" });
      pick("Appearance", "Dark");
    }],
    ["general", "notifications", async () => {
      const toggle = await screen.findByRole<HTMLButtonElement>("switch", { name: "Tell me when an agent stops being checked" });
      await waitFor(() => expect(toggle.disabled).toBe(false));
      fireEvent.click(toggle);
    }],
    ["claude-code", "an agent's switch", async () => {
      fireEvent.click(await screen.findByRole("switch", { name: "Record token usage" }));
    }],
    ["codex", "another agent's goal check", async () => {
      fireEvent.click(await screen.findByRole("switch", { name: "Remember goals and chat rules" }));
    }],
    ["safety", "a check", async () => {
      fireEvent.click(await screen.findByRole("button", { name: "Every check" }));
      await waitFor(() => expect(shownIn("Personal data")).toBe("Warn"));
      pick("Personal data", "Off");
    }],
    ["relay", "Browser Chats", async () => {
      const toggle = await screen.findByRole<HTMLButtonElement>("switch", { name: "Check Claude and ChatGPT chats in your browser and desktop apps" });
      await waitFor(() => expect(toggle.disabled).toBe(false));
      fireEvent.click(toggle);
    }],
    ["privacy", "Share analytics", async () => {
      const toggle = await screen.findByRole<HTMLButtonElement>("switch", { name: "Share app analytics" });
      await waitFor(() => expect(toggle.disabled).toBe(false));
      fireEvent.click(toggle);
    }],
  ];

  for (const [tab, what, make] of CHANGES) {
    it(`shows the save bar on ${tab} after a change to ${what}, writes nothing until Save, and Discard restores it`, async () => {
      const cli = settingsCli();
      renderWith(<Settings initialTab={tab} />, cli);
      await waitFor(() => expect(screen.queryByRole("status", { name: /Loading/ })).toBeNull());
      expect(saveBar()).toBeNull();
      await make();
      expect(within(saveBar()!).getByText("1 unsaved change")).toBeTruthy();
      expect(cli.argsOf().filter((a) => /^(config set|analytics|relay)/.test(a))).toEqual([]);
      expect(localStorage.getItem("openbox.theme")).toBeNull();
      fireEvent.click(within(saveBar()!).getByRole("button", { name: "Discard" }));
      expect(saveBar()).toBeNull();
    });
  }
});

describe("Leaving with unsaved changes", () => {
  function guarded(initialTab: string, cli = settingsCli()) {
    let guard: LeaveGuard | null = null;
    const guardLeave = vi.fn((g: LeaveGuard | null) => {
      guard = g;
    });
    const view = renderWith(
      <ShellContext.Provider value={fakeShell({ guardLeave })}>
        <Settings initialTab={initialTab} />
      </ShellContext.Provider>,
      cli,
    );
    /** The window's move away from Settings, as Shell makes it: true when Settings held it. */
    const leave = (move: () => void) => {
      let held = false;
      act(() => {
        held = guard?.(move) ?? false;
      });
      return held;
    };
    return { ...view, cli, leave, guardLeave };
  }

  it("lets the window leave at once with nothing unsaved, and stops guarding once Settings closes", async () => {
    const { leave, guardLeave, unmount } = guarded("claude-code");
    await screen.findByRole("switch", { name: "Record token usage" });
    const move = vi.fn();
    expect(leave(move)).toBe(false);
    expect(screen.queryByRole("dialog")).toBeNull();
    unmount();
    expect(guardLeave).toHaveBeenLastCalledWith(null);
  });

  it("holds the window's move for Save, Discard or Cancel", async () => {
    const { leave } = guarded("claude-code", settingsCli({ "config set": ok({ changes: [] }) }));
    fireEvent.click(await screen.findByRole("switch", { name: "Record token usage" }));
    const move = vi.fn();
    expect(leave(move)).toBe(true);
    fireEvent.click(within(screen.getByRole("dialog", { name: "Save your changes?" })).getByRole("button", { name: "Cancel" }));
    expect(move).not.toHaveBeenCalled();
    expect(saveBar()).not.toBeNull();

    expect(leave(move)).toBe(true);
    fireEvent.click(within(screen.getByRole("dialog", { name: "Save your changes?" })).getByRole("button", { name: "Discard" }));
    expect(move).toHaveBeenCalledOnce();
    expect(saveBar()).toBeNull();

    fireEvent.click(screen.getByRole("switch", { name: "Record token usage" }));
    const after = vi.fn();
    expect(leave(after)).toBe(true);
    fireEvent.click(within(screen.getByRole("dialog", { name: "Save your changes?" })).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(after).toHaveBeenCalledOnce());
  });

  it("asks before a reload key, but lets ⌘R refresh in place with the changes kept", async () => {
    renderWith(<Settings initialTab="claude-code" />, settingsCli());
    fireEvent.click(await screen.findByRole("switch", { name: "Record token usage" }));
    fireEvent.keyDown(window, { key: "r", metaKey: true });
    expect(screen.queryByRole("dialog")).toBeNull();
    for (const key of [{ key: "F5" }, { key: "r", ctrlKey: true }, { key: "R", metaKey: true, shiftKey: true }]) {
      const event = new KeyboardEvent("keydown", { ...key, bubbles: true, cancelable: true });
      act(() => {
        window.dispatchEvent(event);
      });
      expect(event.defaultPrevented).toBe(true);
      const ask = await screen.findByRole("dialog", { name: "Save your changes?" });
      fireEvent.click(within(ask).getByRole("button", { name: "Cancel" }));
      await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    }
    expect(within(saveBar()!).getByText("1 unsaved change")).toBeTruthy();
  });

  /** The app's hold on closing the window, with a way to press the window's close button. */
  function windowCloseBridge() {
    let listener: (() => void) | null = null;
    const bridge = {
      setHeld: vi.fn(async (_held: boolean) => undefined),
      onCloseRequested: vi.fn(async (l: () => void) => {
        listener = l;
        return () => {
          listener = null;
        };
      }),
      close: vi.fn(async () => undefined),
    };
    const pressClose = () =>
      act(() => {
        listener?.();
      });
    return { bridge, pressClose, listening: () => listener !== null };
  }
  function renderClosable(initialTab: string, cli = settingsCli()) {
    const close = windowCloseBridge();
    const view = renderWith(<Settings initialTab={initialTab} />, cli, fakePlatform(cli, { windowClose: close.bridge }));
    return { ...view, ...close };
  }

  it("holds the window's close only while a change is unsaved, and lets go when Settings closes", async () => {
    const { bridge, listening, unmount } = renderClosable("claude-code");
    const capture = await screen.findByRole("switch", { name: "Record token usage" });
    await waitFor(() => expect(listening()).toBe(true));
    expect(bridge.setHeld).toHaveBeenLastCalledWith(false);
    fireEvent.click(capture);
    await waitFor(() => expect(bridge.setHeld).toHaveBeenLastCalledWith(true));
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Discard" }));
    await waitFor(() => expect(bridge.setHeld).toHaveBeenLastCalledWith(false));
    fireEvent.click(capture);
    await waitFor(() => expect(bridge.setHeld).toHaveBeenLastCalledWith(true));
    unmount();
    expect(bridge.setHeld).toHaveBeenLastCalledWith(false);
    expect(listening()).toBe(false);
  });

  it("closes at once when the window's close arrives with nothing unsaved", async () => {
    const { bridge, pressClose, listening } = renderClosable("claude-code");
    await screen.findByRole("switch", { name: "Record token usage" });
    await waitFor(() => expect(listening()).toBe(true));
    pressClose();
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(bridge.close).toHaveBeenCalledOnce();
  });

  it("asks when the window is closed with a change unsaved: Cancel keeps it open, Discard closes it", async () => {
    const { bridge, pressClose, listening } = renderClosable("claude-code");
    fireEvent.click(await screen.findByRole("switch", { name: "Record token usage" }));
    await waitFor(() => expect(listening()).toBe(true));
    pressClose();
    fireEvent.click(within(screen.getByRole("dialog", { name: "Save your changes?" })).getByRole("button", { name: "Cancel" }));
    expect(bridge.close).not.toHaveBeenCalled();
    expect(within(saveBar()!).getByText("1 unsaved change")).toBeTruthy();
    pressClose();
    fireEvent.click(within(screen.getByRole("dialog", { name: "Save your changes?" })).getByRole("button", { name: "Discard" }));
    expect(bridge.close).toHaveBeenCalledOnce();
    expect(saveBar()).toBeNull();
  });

  it("closes the window after Save from the question, once everything is saved", async () => {
    const cli = settingsCli({ "config set": ok({ changes: [] }) });
    const { bridge, pressClose, listening } = renderClosable("claude-code", cli);
    fireEvent.click(await screen.findByRole("switch", { name: "Record token usage" }));
    await waitFor(() => expect(listening()).toBe(true));
    pressClose();
    fireEvent.click(within(screen.getByRole("dialog", { name: "Save your changes?" })).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(bridge.close).toHaveBeenCalledOnce());
    expect(savesOf(cli)).toEqual([{ provider: "claude-code", changes: { telemetry: false } }]);
  });

  it("keeps the window open when the Save it asked for fails, with the error in the save bar", async () => {
    const { bridge, pressClose, listening } = renderClosable("claude-code", settingsCli({ "config set": fail("read_only", "content_capture is set by OPENBOX_CONTENT_CAPTURE") }));
    fireEvent.click(await screen.findByRole("switch", { name: "Record token usage" }));
    await waitFor(() => expect(listening()).toBe(true));
    pressClose();
    fireEvent.click(within(screen.getByRole("dialog", { name: "Save your changes?" })).getByRole("button", { name: "Save" }));
    expect((await within(saveBar()!).findByRole("alert")).textContent).toContain("set by OPENBOX_CONTENT_CAPTURE");
    expect(bridge.close).not.toHaveBeenCalled();
  });

  it("keeps the window open when a question its Save asks is cancelled", async () => {
    const cli = settingsCli({ "config get --provider claude-code": config("claude-code", { values: [value("retention_days", 30)] }), "config set": ok({ changes: [] }) });
    const { bridge, pressClose, listening } = renderClosable("privacy", cli);
    await waitFor(() => expect(shownIn("Keep detailed records for")).toBe("1 month"));
    pick("Keep detailed records for", "1 week");
    await waitFor(() => expect(listening()).toBe(true));
    pressClose();
    fireEvent.click(within(screen.getByRole("dialog", { name: "Save your changes?" })).getByRole("button", { name: "Save" }));
    fireEvent.click(within(await screen.findByRole("alertdialog", { name: "Keep records for less time?" })).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(bridge.close).not.toHaveBeenCalled();
    expect(savesOf(cli)).toEqual([]);
    expect(within(saveBar()!).getByText("1 unsaved change")).toBeTruthy();
  });

  it("asks the browser to warn before unloading only while a change is unsaved", async () => {
    renderWith(<Settings initialTab="claude-code" />, settingsCli());
    const capture = await screen.findByRole("switch", { name: "Record token usage" });
    const unload = () => {
      const event = new Event("beforeunload", { cancelable: true });
      window.dispatchEvent(event);
      return event.defaultPrevented;
    };
    expect(unload()).toBe(false);
    fireEvent.click(capture);
    expect(unload()).toBe(true);
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Discard" }));
    expect(unload()).toBe(false);
  });
});

describe("Safety checks", () => {
  /** Every check sits under a disclosure below the preset and the three switches. */
  async function openEveryCheck() {
    fireEvent.click(await screen.findByRole("button", { name: "Every check" }));
  }
  const preset = (name: string) => screen.getByRole("radio", { name });
  const presetText = () => document.querySelector('[data-slot="preset-text"]')?.textContent ?? "";
  function organizationSafety(routes: Parameters<typeof fakeCli>[0] = {}) {
    const shown = JSON.parse(safetyShow.lines[0]!) as { checks: Record<string, unknown>[] };
    const privacy = { ...shown, checks: shown.checks.map((check) => check.check === "personal_data" ? {
      ...check, mode: "monitor", source: "preset",
      presets: { relaxed: { mode: "off" }, recommended: { mode: "monitor" }, lockdown: { mode: "enforce" } },
    } : check) };
    return settingsCli({ status: statusOf(["claude-code"], { mode: "cloud" }), "safety show": { lines: [JSON.stringify(privacy)] }, ...routes });
  }

  it("never offers Block in Personal mode, nor advises it", async () => {
    renderWith(<Settings initialTab="safety" />, settingsCli());
    await openEveryCheck();
    await waitFor(() => expect(shownIn("Secret in what the agent got back")).toBe("Warn"));
    expect(itemsOf("Personal data")).toEqual(["Off", "Warn"]);
    expect(screen.queryByText(/Block needs Cloud mode/)).toBeNull();
    expect(screen.queryByRole("button", { name: /always blocked/ })).toBeNull();
  });
  it("has a preset, three switches, then every check grouped, each a pop-up of Off, Warn and Block", async () => {
    renderWith(<Settings initialTab="safety" />, organizationSafety());
    await openEveryCheck();
    await waitFor(() => expect(preset("Recommended")).toBeTruthy());
    expect(screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent)).toEqual(["Safety preset", "Checks", "Secrets and data", "Threats", "Organization", "Catalyst checks"]);
    expect(within(card("Secrets and data")).getByRole("combobox", { name: "Secret in what the agent got back" }).textContent).toBe("Block");
    expect(itemsOf("Personal data")).toEqual(["Off", "Warn", "Block"]);
    expect(within(card("Secrets and data")).getAllByRole("combobox").map((c) => c.getAttribute("aria-label"))).toEqual([
      "Secret in prompt", "Secret in an agent action", "Secret in what the agent got back", "Secret in model request", "Personal data", "Personal data leaving the project",
    ]);
    expect(within(card("Threats")).getAllByRole("combobox").map((c) => c.getAttribute("aria-label"))).toEqual(["Threat in prompt", "Threat in tool call", "Threat in tool result"]);
    expect(within(card("Organization")).getByRole("combobox", { name: "Organization block list" }).textContent).toBe("Warn");
    expect(within(card("Catalyst checks")).getByRole("combobox", { name: "OpenBox self-protection" }).textContent).toBe("Warn");
    // Each row says what the check looks at.
    const row = screen.getByRole("combobox", { name: "Threat in prompt" }).closest('[data-slot="settings-item"]') as HTMLElement;
    expect(row.textContent).toContain("ATR threat rules matched in a submitted prompt.");
  });

  it("lists the optional packs in a group of their own, off", async () => {
    const packs = ["cloud_production", "database_destruction", "infrastructure_destruction", "kubernetes_production"];
    renderWith(<Settings initialTab="safety" />, organizationSafety({
      "config schema": { lines: [doc({ keys: [...KEYS, ...packs.map(check)] })] },
      "config get --provider claude-code": config("claude-code", { mode: "cloud", values: packs.map((id) => value(`safety.checks.${id}`, "off", "preset")) }),
    }));
    await openEveryCheck();
    await waitFor(() => expect(card("Production systems")).toBeTruthy());
    expect(presetText()).toContain("Production systems checks stay off");
    expect(within(card("Production systems")).getAllByRole("combobox").map((c) => `${c.getAttribute("aria-label")}: ${c.textContent}`)).toEqual([
      "Cloud deletion: Off", "Database destruction: Off", "Infrastructure stack destruction: Off", "Kubernetes deletion and secrets: Off",
    ]);
  });

  it("warns on every check of a fresh install except clear harms, and says so", async () => {
    const shown = JSON.parse(safetyShow.lines[0]!) as { checks: Record<string, unknown>[] };
    const freshDoc = { lines: [JSON.stringify({ ...shown, preset_source: "default", checks: shown.checks.map((c) => ({ ...c, mode: c.check === "clear_harm" ? "enforce" : "monitor", source: "preset", locked: false })) })] };
    const fresh = settingsCli({ "safety show": freshDoc, "config get --provider claude-code": config("claude-code", { values: [value("safety.checks.secret_in_tool_result", "monitor", "preset"), value("safety.checks.clear_harm", "enforce", "preset")] }), "config schema": { lines: [doc({ keys: [...KEYS, check("clear_harm")] })] } });
    renderWith(<Settings initialTab="safety" />, fresh);
    await openEveryCheck();
    await waitFor(() => expect(shownIn("Threat in prompt")).toBe("Warn"));
    for (const box of screen.getAllByRole("combobox")) expect(box.textContent).toBe(box.getAttribute("aria-label") === "Clear harm" ? "Block" : "Warn");
    expect(preset("Recommended").getAttribute("aria-checked")).toBe("true");
    expect(presetText()).toContain("Catalyst blocks clear harms, and warns about other risky actions");
    expect(itemsOf("Clear harm")).toEqual(["Off", "Warn", "Block"]);
  });

  it("shows a check the organization locked as set, disabled, with Block even in Personal mode", async () => {
    const shown = JSON.parse(safetyShow.lines[0]!) as { checks: Record<string, unknown>[] };
    const lockedDoc = { lines: [JSON.stringify({ ...shown, checks: shown.checks.map((c) => (c.check === "self_protection" ? { ...c, mode: "enforce", source: "server lock", locked: true, presets: undefined } : c)) })] };
    renderWith(<Settings initialTab="safety" />, settingsCli({ "safety show": lockedDoc }));
    await openEveryCheck();
    const box = await screen.findByRole<HTMLButtonElement>("combobox", { name: "OpenBox self-protection" });
    await waitFor(() => expect(box.textContent).toBe("Block"));
    expect(box.disabled).toBe(true);
    expect((box.closest('[data-slot="settings-item"]') as HTMLElement).textContent).toContain("Set by your organization");
    // Other checks stay Off or Warn in Personal mode.
    expect(itemsOf("Threat in prompt")).toEqual(["Off", "Warn"]);
  });

  it("shows Custom, which cannot be chosen, while a check differs from the level, and picking a level again starts over", async () => {
    const cli = organizationSafety({ "config set": ok({ changes: [] }) });
    renderWith(<Settings initialTab="safety" />, cli);
    await openEveryCheck();
    // Secret in tool result blocks although Recommended only watches it.
    await waitFor(() => expect(presetText()).toContain("Custom: you’ve changed some checks. Choose a preset to reset them."));
    expect(screen.getAllByRole("radio").map((r) => [r.textContent, r.getAttribute("aria-checked")])).toEqual([["Relaxed", "false"], ["Recommended", "false"], ["Lockdown", "false"]]);
    fireEvent.click(preset("Recommended"));
    expect(preset("Recommended").getAttribute("aria-checked")).toBe("true");
    expect(shownIn("Secret in what the agent got back")).toBe("Warn");
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(savesOf(cli)).toEqual([{ provider: "claude-code", changes: { "safety.preset": "recommended" } }]));
  });

  it("moves the checks to a newly picked level before it is saved, and a check changed after it makes the level Custom", async () => {
    renderWith(<Settings initialTab="safety" />, organizationSafety());
    await openEveryCheck();
    await waitFor(() => expect(shownIn("Personal data")).toBe("Warn"));
    fireEvent.click(preset("Lockdown"));
    expect(shownIn("Personal data")).toBe("Block");
    pick("Personal data", "Off");
    expect(shownIn("Personal data")).toBe("Off");
    expect(presetText()).toContain("Custom");
    fireEvent.click(preset("Relaxed"));
    expect(shownIn("Personal data")).toBe("Off");
  });

  it("shows the configured privacy mode without an obsolete detector exception", async () => {
    renderWith(<Settings initialTab="safety" />, organizationSafety());
    await openEveryCheck();
    const row = (await screen.findByRole("combobox", { name: "Personal data" })).closest('[data-slot="settings-item"]') as HTMLElement;
    expect(within(row).getByRole("combobox").textContent).toBe("Warn");
    expect(within(row).queryByRole("button", { name: /always blocked/ })).toBeNull();
  });

  it("locks the level set by the shell profile", async () => {
    const env = value("safety.preset", "lockdown", "env", { read_only: true, reason: "OPENBOX_SAFETY_*" });
    renderWith(<Settings initialTab="safety" />, organizationSafety({ "config get --provider claude-code": config("claude-code", { values: [env] }) }));
    await openEveryCheck();
    const lockdown = await screen.findByRole<HTMLButtonElement>("radio", { name: "Lockdown" });
    await waitFor(() => expect(lockdown.disabled).toBe(true));
    expect(screen.getByRole("region", { name: "Safety preset" }).textContent).toContain("Set by your shell profile");
  });

  it("saves one changed check", async () => {
    const cli = organizationSafety({ "config set": ok({ changes: [] }) });
    renderWith(<Settings initialTab="safety" />, cli);
    await openEveryCheck();
    await waitFor(() => expect(shownIn("Personal data")).toBe("Warn"));
    pick("Personal data", "Block");
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(savesOf(cli)).toEqual([{ provider: "claude-code", changes: { "safety.checks.personal_data": "enforce" } }]));
  });

  it("says how a check your own answers moved got its mode, and that choosing one yourself pins it", async () => {
    const shown = JSON.parse(safetyShow.lines[0]!) as { checks: Record<string, unknown>[] };
    const measured = "secret_in_tool_call steps back to monitor: 5 of 12 answers marked wrong in 30 days";
    const moved = { lines: [JSON.stringify({ ...shown, checks: shown.checks.map((c) => (c.check === "secret_in_tool_call" ? { ...c, mode: "monitor", source: "measured", locked: false, measured } : c)) })] };
    const cli = organizationSafety({ "safety show": moved, "config get --provider claude-code": config("claude-code", { values: [value("safety.checks.secret_in_tool_call", "monitor", "measured")] }), "config set": ok({ changes: [] }) });
    renderWith(<Settings initialTab="safety" />, cli);
    await openEveryCheck();
    const row = (await screen.findByRole("combobox", { name: "Secret in an agent action" })).closest('[data-slot="settings-item"]') as HTMLElement;
    const note = await within(row).findByText(`Changed by your answers: ${measured}. If you set it yourself, Catalyst won’t change it again.`);
    expect(note.getAttribute("data-slot")).toBe("measured-note");
    // The mode is still the row's to change, and no other check carries the note.
    expect((within(row).getByRole("combobox", { name: "Secret in an agent action" }) as HTMLButtonElement).disabled).toBe(false);
    expect(document.querySelectorAll('[data-slot="measured-note"]')).toHaveLength(1);
    // Choosing a mode yourself replaces the note while the choice waits to be saved, and saves as any other change.
    pick("Secret in an agent action", "Block");
    expect(row.querySelector('[data-slot="measured-note"]')).toBeNull();
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(savesOf(cli)).toEqual([{ provider: "claude-code", changes: { "safety.checks.secret_in_tool_call": "enforce" } }]));
  });

  it("turns a group of checks off with one switch, and on again at the preset's mode", async () => {
    const cli = organizationSafety({ "config set": ok({ changes: [] }) });
    renderWith(<Settings initialTab="safety" />, cli);
    const checks = await screen.findByRole("region", { name: "Checks" });
    await waitFor(() => expect(within(checks).getAllByRole("switch").map((s) => s.getAttribute("aria-label"))).toEqual(["Risky commands", "Hidden instructions", "Secret detection"]));
    const manipulation = within(checks).getByRole("switch", { name: "Hidden instructions" });
    expect(manipulation.getAttribute("aria-checked")).toBe("true");
    expect(checks.textContent).toContain("Warns when a file or web page tries to give your agent orders.");
    fireEvent.click(manipulation);
    expect(manipulation.getAttribute("aria-checked")).toBe("false");
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(savesOf(cli)).toEqual([{ provider: "claude-code", changes: { "safety.checks.threat_in_prompt": "off", "safety.checks.threat_in_tool_result": "off" } }]));
  });

  it("explains an empty list and offers to check again instead of showing a blank card", async () => {
    const cli = organizationSafety({ "config schema": { lines: [doc({ keys: KEYS.filter((k) => !k.key.startsWith("safety.")) })] } });
    renderWith(<Settings initialTab="safety" />, cli);
    expect(await screen.findByText("Safety checks aren’t available")).toBeTruthy();
    const before = cli.argsOf().filter((a) => a === "config schema").length;
    fireEvent.click(screen.getByRole("button", { name: "Check again" }));
    await waitFor(() => expect(cli.argsOf().filter((a) => a === "config schema").length).toBeGreaterThan(before));
  });
});

describe("Privacy", () => {
  const agents = ["claude-code", "codex", "muse"];

  it("explains local history and optional sharing for every capture state in Personal mode", async () => {
    renderWith(<Settings initialTab="privacy" />, settingsCli({ status: statusOf(agents) }));
    const card = await screen.findByRole("region", { name: "Your data" });
    await waitFor(() => expect(card.textContent).toContain("To understand your requests, Catalyst sends them to Anthropic through Claude Code, using your plan. Passwords and keys are hidden first."));
    expect(within(card).getByRole("switch", { name: "Save chat content" })).toBeTruthy();
    expect(within(card).getByRole("switch", { name: "Share app analytics" })).toBeTruthy();
    expect(screen.queryByRole("region", { name: /What leaves/ })).toBeNull();
    expect(screen.queryByText("Content")).toBeNull();
    expect(screen.queryByText("Metadata")).toBeNull();
  });

  it("keeps disclosures when a selected agent is still connected to an organization", async () => {
    const mixed = tools(agents).map(tool => ({ ...tool, mode: tool.provider === "muse" ? "cloud" : "standalone" }));
    renderWith(<Settings initialTab="privacy" />, settingsCli({ status: statusOf(agents, { tools: mixed }) }));
    const card = await screen.findByRole("region", { name: "What leaves this Mac" });
    expect(within(card).getAllByRole("button")).toHaveLength(3);
  });

  it("has Your data, History and What leaves this Mac", async () => {
    renderWith(<Settings initialTab="privacy" />, settingsCli({ status: statusOf(agents, { mode: "cloud" }) }));
    await screen.findByRole("region", { name: "What leaves this Mac" });
    expect(screen.getAllByRole("heading", { level: 2 }).map((h) => h.textContent)).toEqual(["Your data", "History", "What leaves this Mac"]);
    expect(screen.getByRole("region", { name: "History" }).textContent).toContain("Detailed records cover seven days. History on this Mac isn’t encrypted.");
  });

  it("holds a longer record keeping for the save bar, and saves it only on Save", async () => {
    const cli = settingsCli({ "config set": ok({ changes: [] }) });
    renderWith(<Settings initialTab="privacy" />, cli);
    await waitFor(() => expect(shownIn("Keep detailed records for")).toBe("1 week"));
    pick("Keep detailed records for", "1 month");
    expect(shownIn("Keep detailed records for")).toBe("1 month");
    expect(screen.queryByRole("alertdialog")).toBeNull();
    expect(savesOf(cli)).toEqual([]);
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(savesOf(cli)).toEqual([{ provider: "claude-code", changes: { retention_days: 30 } }]));
    await waitFor(() => expect(saveBar()).toBeNull());
  });

  it("confirms a shorter record keeping at Save: Cancel keeps it unsaved, Shorten saves it", async () => {
    const cli = settingsCli({ "config get --provider claude-code": config("claude-code", { values: [value("retention_days", 30)] }), "config set": ok({ changes: [] }) });
    renderWith(<Settings initialTab="privacy" />, cli);
    await waitFor(() => expect(shownIn("Keep detailed records for")).toBe("1 month"));
    pick("Keep detailed records for", "1 week");
    expect(screen.queryByRole("alertdialog")).toBeNull();
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    let confirm = await screen.findByRole("alertdialog", { name: "Keep records for less time?" });
    expect(confirm.textContent).toContain("Records older than 1 week will be deleted at the next cleanup");
    fireEvent.click(within(confirm).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("alertdialog")).toBeNull());
    expect(savesOf(cli)).toEqual([]);
    expect(shownIn("Keep detailed records for")).toBe("1 week");
    expect(within(saveBar()!).getByText("1 unsaved change")).toBeTruthy();

    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    confirm = await screen.findByRole("alertdialog", { name: "Keep records for less time?" });
    fireEvent.click(within(confirm).getByRole("button", { name: "Shorten" }));
    await waitFor(() => expect(savesOf(cli)).toEqual([{ provider: "claude-code", changes: { retention_days: 7 } }]));
  });

  it("records the analytics answer with the CLI only on Save", async () => {
    const cli = settingsCli({ "analytics enable": ok(), status: [statusOf(["claude-code", "codex"]), statusOf(["claude-code", "codex"], { analytics: { consent: "granted" } })] });
    renderWith(<Settings initialTab="privacy" />, cli);
    const toggle = await screen.findByRole<HTMLButtonElement>("switch", { name: "Share app analytics" });
    await waitFor(() => expect(toggle.disabled).toBe(false));
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    fireEvent.click(toggle);
    expect(toggle.getAttribute("aria-checked")).toBe("true");
    expect(cli.argsOf()).not.toContain("analytics enable");
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(cli.argsOf()).toContain("analytics enable"));
    expect(savesOf(cli)).toEqual([]);
    await waitFor(() => expect(saveBar()).toBeNull());
    await waitFor(() => expect(toggle.getAttribute("aria-checked")).toBe("true"));
    expect(screen.queryByText("A saved setting didn’t take effect")).toBeNull();
  });

  it("reads the analytics answer back and says so when it did not take", async () => {
    const cli = settingsCli({ "analytics enable": ok() });
    renderWith(<Settings initialTab="privacy" />, cli);
    const toggle = await screen.findByRole<HTMLButtonElement>("switch", { name: "Share app analytics" });
    await waitFor(() => expect(toggle.disabled).toBe(false));
    expect((toggle.closest('[data-slot="settings-item"]') as HTMLElement).textContent).toContain("Send optional usage statistics to help improve Catalyst.");
    fireEvent.click(toggle);
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    expect(await screen.findByText("Catalyst couldn’t confirm the change to Share app analytics. It’s still off.")).toBeTruthy();
    expect(toggle.getAttribute("aria-checked")).toBe("false");
  });

  it("keeps a refused analytics answer unsaved, with the reason in the save bar", async () => {
    renderWith(<Settings initialTab="privacy" />, settingsCli({ "analytics enable": fail("failed", "analytics could not be saved") }));
    const toggle = await screen.findByRole<HTMLButtonElement>("switch", { name: "Share app analytics" });
    await waitFor(() => expect(toggle.disabled).toBe(false));
    fireEvent.click(toggle);
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    expect((await within(saveBar()!).findByRole("alert")).textContent).toContain("analytics could not be saved");
    expect(within(saveBar()!).getByText("1 unsaved change")).toBeTruthy();
  });

  it("opens an agent's tab from its What Leaves This Mac row", async () => {
    renderWith(<Settings initialTab="privacy" />, settingsCli({ status: statusOf(agents, { mode: "cloud" }) }));
    const row = await within(await screen.findByRole("region", { name: "What leaves this Mac" })).findByRole("button", { name: /Codex/ });
    expect(row.textContent).toContain("Times and file names only");
    fireEvent.click(row);
    await waitFor(() => expect(screen.getByRole("tab", { name: "Codex" }).getAttribute("aria-selected")).toBe("true"));
  });
});

describe("Browser Chats", () => {
  it("shows no Browser Chats tab where it is upcoming, and a direct link lands on General", async () => {
    const cli = settingsCli();
    renderWith(<Settings initialTab="relay" showTab="relay" />, cli, fakePlatform(cli, { strings: windowsStrings, upcoming: new Set(["relay"]) }));
    await screen.findByRole("tab", { name: "Claude Code" });
    expect(screen.queryByRole("tab", { name: "Browser Chats" })).toBeNull();
    expect(screen.getByRole("tab", { name: "General" }).getAttribute("aria-selected")).toBe("true");
    expect(cli.argsOf().some((a) => a.startsWith("relay"))).toBe(false);
  });

  it("is outside this release: no tab while it is off", async () => {
    renderWith(<Settings />, settingsCli());
    await screen.findByRole("tab", { name: "Claude Code" });
    expect(screen.queryByRole("tab", { name: "Browser Chats" })).toBeNull();
  });

  it("holds the switch for the save bar, then asks and makes the change on Save", async () => {
    const providers = ["claude-code", "codex"];
    const cli = settingsCli({
      "relay enable": ok(),
      status: [statusOf(providers), statusOf(providers, { relay: { consent: "granted", active: true, available: true, providers } })],
    });
    renderWith(<Settings initialTab="relay" />, cli);
    const toggle = await screen.findByRole<HTMLButtonElement>("switch", { name: "Check Claude and ChatGPT chats in your browser and desktop apps" });
    await waitFor(() => expect(toggle.disabled).toBe(false));
    fireEvent.click(toggle);
    expect(toggle.getAttribute("aria-checked")).toBe("true");
    expect(screen.queryByRole("dialog")).toBeNull();
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    const ask = await screen.findByRole("dialog", { name: "Turn on browser chats?" });
    expect(cli.argsOf()).not.toContain("relay enable");
    fireEvent.click(within(ask).getByRole("button", { name: "Continue" }));
    await waitFor(() => expect(cli.argsOf()).toContain("relay enable"));
    expect(await screen.findByText("On", { selector: "[data-slot=badge], span, p" })).toBeTruthy();
    await waitFor(() => expect(saveBar()).toBeNull());
  });

  it("keeps the switch unsaved when its question is cancelled", async () => {
    const cli = settingsCli();
    renderWith(<Settings initialTab="relay" />, cli);
    const toggle = await screen.findByRole<HTMLButtonElement>("switch", { name: "Check Claude and ChatGPT chats in your browser and desktop apps" });
    await waitFor(() => expect(toggle.disabled).toBe(false));
    fireEvent.click(toggle);
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    fireEvent.click(within(await screen.findByRole("dialog", { name: "Turn on browser chats?" })).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(cli.argsOf().some((a) => a.startsWith("relay"))).toBe(false);
    expect(within(saveBar()!).getByText("1 unsaved change")).toBeTruthy();
    expect(toggle.getAttribute("aria-checked")).toBe("true");
  });
});

describe("Unfinished uninstall", () => {
  it("shows only the uninstall card, never an agent's settings form, while agents are still selected", async () => {
    markUninstallPending();
    try {
      renderWith(<Settings />, settingsCli());
      expect(await screen.findByRole("region", { name: "Remove Catalyst" })).toBeTruthy();
      expect(screen.getByRole("tab", { name: "Remove Catalyst" }).getAttribute("aria-selected")).toBe("true");
      await waitFor(() => expect(screen.queryByRole("switch", { name: "Record token usage" })).toBeNull());
      expect(screen.queryByRole("region", { name: "Your plan" })).toBeNull();
    } finally {
      clearUninstallPending();
    }
  });
});

describe("Agent Sync across agents", () => {
  const withMultiplayer = { lines: [doc({ keys: [...KEYS, bool("multiplayer")] })] };
  const mp = (on: boolean, extra: Record<string, unknown> = {}) => value("multiplayer", on, "user", extra);
  const multiplayerCli = (claude: boolean, codex: boolean, routes: Parameters<typeof fakeCli>[0] = {}) => settingsCli({
    "config schema": withMultiplayer,
    "config get --provider claude-code": config("claude-code", { values: [mp(claude)] }),
    "config get --provider codex": config("codex", { checker: ["same", "gpt-6-codex", "medium"], values: [mp(codex)] }),
    "config set": ok({ changes: [{ key: "multiplayer", applies: "immediate" }] }),
    ...routes,
  });
  const toggle = () => screen.findByRole("switch", { name: "Agent Sync" });

  it("saves a change to every selected agent, not only the first", async () => {
    const cli = multiplayerCli(true, true);
    renderWith(<Settings initialTab="general" />, cli);
    expect((await toggle()).getAttribute("aria-checked")).toBe("true");
    expect(screen.getByText(/Applies to every agent\./)).toBeTruthy();
    fireEvent.click(await toggle());
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(savesOf(cli)).toHaveLength(2));
    expect(savesOf(cli)).toEqual([
      { provider: "claude-code", changes: { multiplayer: false } },
      { provider: "codex", changes: { multiplayer: false } },
    ]);
    await waitFor(() => expect(saveBar()).toBeNull());
  });

  it("says Mixed when the agents differ, and saving either way sets every agent", async () => {
    const cli = multiplayerCli(true, false);
    renderWith(<Settings initialTab="general" />, cli);
    expect(await screen.findByText("Mixed: on for Claude Code, off for Codex. Saving sets it for every agent.")).toBeTruthy();
    const sw = await toggle();
    expect(sw.getAttribute("aria-checked")).toBe("false");
    expect(sw.getAttribute("aria-description")).toBe("Mixed");
    // On is Claude Code's saved value, and still a change while Codex is off.
    fireEvent.click(sw);
    expect(saveBar()).toBeTruthy();
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(savesOf(cli)).toHaveLength(2));
    expect(savesOf(cli).map((s) => [s.provider, s.changes.multiplayer])).toEqual([["claude-code", true], ["codex", true]]);
  });

  it("leaves an agent whose value is locked alone", async () => {
    const cli = multiplayerCli(true, true, {
      "config get --provider codex": config("codex", { checker: ["same", "gpt-6-codex", "medium"], values: [mp(true, { read_only: true, source: "managed" })] }),
    });
    renderWith(<Settings initialTab="general" />, cli);
    await screen.findByText(/Applies to every agent\./);
    fireEvent.click(await toggle());
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    await waitFor(() => expect(saveBar()).toBeNull());
    expect(savesOf(cli)).toEqual([{ provider: "claude-code", changes: { multiplayer: false } }]);
  });

  it("keeps the change and says which agent missed it when the second save fails", async () => {
    let n = 0;
    const cli = multiplayerCli(true, true, { "config set": () => (n++ === 0 ? ok({ changes: [] }) : fail("config_write_failed", "disk full")) });
    renderWith(<Settings initialTab="general" />, cli);
    await screen.findByText(/Applies to every agent\./);
    fireEvent.click(await toggle());
    fireEvent.click(within(saveBar()!).getByRole("button", { name: "Save" }));
    expect(await screen.findByText("Agent Sync was saved for Claude Code but not for Codex. Save again to try again.")).toBeTruthy();
    expect(saveBar()).toBeTruthy();
  });
});
