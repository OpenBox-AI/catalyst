// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { readOnboardingProgress } from "../onboarding-progress";
import type { Platform, SetupPrerequisites, SetupState } from "../platform/types";
import { windowsStrings } from "../platform/windows/strings";
import { doc, ev, fakeAgentDownloads, fakeCli, fakePlatform, ok, renderWith } from "../testing/harness";
import Onboarding, { type Step } from "./Onboarding";

const prerequisites: SetupPrerequisites = {
  tools: [
    { provider: "claude-code", installed: true, selected: false, governed: false, sign_in: "signed_in" },
    { provider: "codex", installed: true, selected: false, governed: false, sign_in: "signed_in" },
    { provider: "muse", installed: false, selected: false, governed: false },
  ],
  checker_options: [
    { provider: "claude-code", available: true, models: [{ model: "claude-sonnet-5-5", efforts: ["default", "high"] }, { model: "claude-opus-5-5", efforts: ["default"] }] },
    { provider: "codex", available: true, models: [{ model: "gpt-6-codex", efforts: ["medium"] }] },
  ],
};
const ready = (): SetupPrerequisites => ({ ...prerequisites, tools: prerequisites.tools.map((t) => ({ ...t, selected: t.provider === "claude-code" })), default_model: { provider: "claude-code", model: "claude-sonnet-5-5", effort: "default" } });
const footer = () => screen.getByRole("contentinfo");
const button = (name: string) => within(footer()).getByRole<HTMLButtonElement>("button", { name });
const heading = (name: string) => screen.findByRole("heading", { level: 1, name });
function pickModel(name: string) {
  fireEvent.pointerDown(screen.getByRole("combobox", { name: "Default model" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
  fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name }));
}
function setup(initialStep: Step = "welcome", overrides: Partial<Platform> = {}, cli = fakeCli({})) {
  const onFinish = vi.fn();
  let listener: (state: SetupState) => void = () => undefined;
  const platform = fakePlatform(cli, {
    setupPrerequisites: vi.fn(async () => structuredClone(prerequisites)),
    onSetupState: vi.fn(async (fn) => { listener = fn; return () => { listener = () => undefined; }; }),
    ...overrides,
  });
  const rendered = renderWith(<Onboarding initialStep={initialStep} onFinish={onFinish} />, cli, platform);
  return { ...rendered, cli, onFinish, platform, emit: (next: SetupState) => act(() => listener(next)) };
}
async function chooseAgentAndModel() {
  await heading("Which agents should OpenBox protect?");
  fireEvent.click(await screen.findByRole("checkbox", { name: "Protect Claude Code" }));
  fireEvent.click(button("Continue"));
  await heading("Turn on protection");
  pickModel("Claude Opus 5.5 · Claude Code");
}

describe("private beta welcome", () => {
  beforeEach(() => window.localStorage.clear());
  afterEach(() => vi.unstubAllEnvs());

  it("opens a beta build on the private beta welcome once, before Welcome, naming Send Feedback only when this build can send it", async () => {
    vi.stubEnv("VITE_OPENBOX_BETA", "1");
    const first = setup("welcome", { feedbackEnabled: vi.fn(async () => true) });
    await heading("Welcome to the OpenBox private beta");
    expect(screen.getByText("PRIVATE BETA")).toBeTruthy();
    expect(await screen.findByText(/Help › Send Feedback/)).toBeTruthy();
    expect(screen.queryByText(/Step \d of/)).toBeNull();
    fireEvent.click(button("Let’s Get Set Up"));
    await heading("Set up OpenBox Catalyst");
    expect(first.platform.finishOnboarding).not.toHaveBeenCalled();
    first.unmount();
    // Passed once, it is not shown again.
    setup();
    expect(await heading("Set up OpenBox Catalyst")).toBeTruthy();
  });

  it("leaves Send Feedback out when this build has nowhere to send it", async () => {
    vi.stubEnv("VITE_OPENBOX_BETA", "1");
    setup("welcome", { feedbackEnabled: vi.fn(async () => false) });
    await heading("Welcome to the OpenBox private beta");
    await act(async () => {});
    expect(screen.queryByText(/Send Feedback/)).toBeNull();
  });

  it("is never shown on a build that is not the beta", async () => {
    setup();
    expect(await heading("Set up OpenBox Catalyst")).toBeTruthy();
    expect(screen.queryByText("PRIVATE BETA")).toBeNull();
  });
});

describe("prerequisite-only onboarding", () => {
  beforeEach(() => window.localStorage.clear());

  it("uses Windows administrator approval and names this PC when an agent is missing", async () => {
    const welcome = setup("welcome", { strings: windowsStrings });
    expect(await screen.findByText(/Approve the Windows administrator prompt once/)).toBeTruthy();
    expect(document.body.textContent).not.toMatch(/Your password|\bMac\b|macOS/);
    welcome.unmount();
    setup("agents", { strings: windowsStrings });
    expect(await screen.findByText(/Not installed on this PC\. Install Muse Code/)).toBeTruthy();
  });

  it("keeps Windows wording through the first scan, optional Vault step and setup summary", async () => {
    const cli = fakeCli({
      scan: { lines: [] },
      "vault status": { lines: [doc({ accounts: [], grants: [], approvals: [] })] },
      "vault templates": { lines: [doc({ templates: [] })] },
    });
    const release = cli.hold("scan");
    setup("scan", { strings: windowsStrings }, cli);
    expect(await screen.findByText(/Results stay on this PC/)).toBeTruthy();
    fireEvent.click(button("Continue"));
    await heading("Keep keys out of your agents’ reach");
    expect(screen.getByText("Vault isn’t available on Windows.")).toBeTruthy();
    expect(document.body.textContent).not.toMatch(/\bMac\b|macOS|Keychain|Touch ID/);
    release();
    fireEvent.click(button("Continue"));
    await heading("Run agents side by side");
    fireEvent.click(button("Continue"));
    await heading("You’re protected");
    expect(screen.getByText("Vault isn’t available on Windows.")).toBeTruthy();
    expect(screen.getByText(/isn’t installed on this PC/)).toBeTruthy();
    expect(cli.argsOf()).not.toContain("vault account save");
  });

  it("disables both Windows Vault actions without asking for a key or calling Vault", async () => {
    const report = JSON.parse(readFileSync(join(__dirname, "../cli/__fixtures__/scan__findings.json.golden"), "utf8"));
    report.findings[0].category = "secrets";
    const cli = fakeCli({ scan: { lines: [doc(report)] } });
    setup("scan", { strings: windowsStrings, upcoming: new Set(["vault"]) }, cli);
    await screen.findByText("Secrets in files");
    fireEvent.click(button("Continue"));
    const actions = await screen.findAllByRole<HTMLButtonElement>("button", { name: "Add to Vault" });
    expect(actions).toHaveLength(2);
    for (const action of actions) {
      expect(action.disabled).toBe(true);
      fireEvent.click(action);
    }
    expect(screen.getByRole<HTMLButtonElement>("radio", { name: "Other API…" }).disabled).toBe(true);
    const field = screen.getByLabelText<HTMLInputElement>("API key");
    expect(field.disabled).toBe(true);
    fireEvent.keyDown(field, { key: "Enter" });
    fireEvent.focus(screen.getAllByRole("group", { name: "Add to Vault" })[0]!);
    expect((await screen.findByRole("tooltip")).textContent).toBe("Upcoming");
    fireEvent.click(button("Continue"));
    await heading("Run agents side by side");
    expect(cli.argsOf().some((a) => a.startsWith("vault"))).toBe(false);
  });

  it.each(["agents", "done"] as const)("shows prerequisite restrictions before installation at %s", async (step) => {
    const { cli, platform } = setup(step, { setupPrerequisites: vi.fn(async () => ({ ...ready(), setup_blocked_reason: "The existing relay needs to be removed first." })) });
    expect(await screen.findByText("The existing relay needs to be removed first.")).toBeTruthy();
    expect(button(step === "agents" ? "Continue" : "Protect My Agents").disabled).toBe(true);
    expect(cli.calls).toEqual([]);
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
  });

  it("rejects a malformed setup restriction instead of treating it as readiness", async () => {
    const { platform } = setup("done", { setupPrerequisites: vi.fn(async () => ({ ...ready(), setup_blocked_reason: 42 } as unknown as SetupPrerequisites)) });
    expect(await screen.findByText("Prerequisite checks returned an invalid setup restriction.")).toBeTruthy();
    expect(button("Protect My Agents").disabled).toBe(true);
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
  });

  it("downloads a missing agent, resumes its progress after navigation, connects and protects", async () => {
    let installed = false;
    let signedIn = false;
    const downloads = fakeAgentDownloads();
    const prereq = (): SetupPrerequisites => ({
      ...ready(),
      tools: ready().tools.map((tool) => ({
        ...tool, installed: installed && tool.provider === "claude-code", selected: false, runtime_source: "bundled",
        sign_in: installed && tool.provider === "claude-code" ? (signedIn ? "signed_in" : "signed_out") : undefined,
      })),
      checker_options: installed && signedIn ? ready().checker_options : [],
    });
    const cli = fakeCli({
      "setup runtime": (stdin) => {
        const ready = installed && JSON.parse(stdin ?? "{}").provider === "claude-code";
        return { lines: [doc({ installed: ready, version: "1.0", size: 350_000_000, state: ready ? "ready" : "missing" })] };
      },
      "lms login --provider claude-code --require-bundled": () => { signedIn = true; return ok(); },
      "lms verify --provider claude-code --model claude-sonnet-5-5 --effort default --require-bundled": {
        lines: [doc({ verified: true, auth_mode: "subscription", runtime_source: "bundled", provider: "claude-code", model: "claude-sonnet-5-5" })],
      },
    });
    const { platform } = setup("agents", { setupPrerequisites: vi.fn(async () => prereq()), agentDownloads: downloads.bridge }, cli);
    const row = (name: string) => screen.getByText(name).closest('[data-slot="setting-row"]') as HTMLElement;
    const choice = await screen.findByRole("checkbox", { name: "Protect Claude Code" });
    expect(choice.hasAttribute("disabled")).toBe(false);
    expect(await within(row("Claude Code")).findByText("350 MB")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Sign in to Claude Code" })).toBeNull();
    fireEvent.click(choice);
    expect(downloads.bridge.start).toHaveBeenCalledExactlyOnceWith("claude-code");
    const progress = { provider: "claude-code", phase: "downloading" as const, received: 175_000_000, total: 350_000_000 };
    act(() => { downloads.emit(progress); });
    expect(screen.getByRole("progressbar").getAttribute("aria-valuenow")).toBe("50");

    fireEvent.click(button("Continue"));
    await heading("Turn on protection");
    expect(button("Protect My Agents").disabled).toBe(true);
    fireEvent.click(button("Back"));
    expect((await screen.findByRole("progressbar")).getAttribute("aria-valuenow")).toBe("50");

    fireEvent.click(screen.getByRole("button", { name: "Cancel Claude Code download" }));
    expect(downloads.bridge.cancel).toHaveBeenCalledExactlyOnceWith("claude-code");
    fireEvent.click(await screen.findByRole("button", { name: "Download Claude Code" }));
    act(() => { downloads.emit({ ...progress, phase: "failed", error: "Check your connection and try again." }); });
    expect(await screen.findByText("Check your connection and try again.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Retry Claude Code" }));
    act(() => { installed = true; downloads.emit({ ...progress, phase: "ready", received: progress.total }); });

    fireEvent.click(await screen.findByRole("button", { name: "Sign in to Claude Code" }));
    expect(await within(row("Claude Code")).findByText("Signed in")).toBeTruthy();
    fireEvent.click(button("Continue"));
    await heading("Turn on protection");
    fireEvent.click(button("Protect My Agents"));
    fireEvent.click(await screen.findByRole("button", { name: "Confirm" }));
    await waitFor(() => expect(platform.finishOnboarding).toHaveBeenCalledWith(expect.objectContaining({ providers: ["claude-code"] })));
  });

  it("says where an unusable install is and why, without a version, and downloads the verified copy", async () => {
    const downloads = fakeAgentDownloads();
    const prereq = (): SetupPrerequisites => ({
      ...ready(),
      tools: ready().tools.map((tool) => ({
        ...tool, installed: false, selected: false, runtime_source: "bundled", sign_in: undefined,
        ...(tool.provider === "claude-code" ? { detected: { path: "/Users/dev/.local/bin/claude", version: "2.1.340",
          reason: "it is not signed by Q6L2SF6YDW, the publisher OpenBox pins" } } : {}),
        ...(tool.provider === "codex" ? { detected: { path: 42 } } : {}),
      })),
      checker_options: [],
    });
    const cli = fakeCli({
      "setup runtime": (stdin) => {
        const provider = JSON.parse(stdin ?? "{}").provider;
        return { lines: [doc({ installed: false, version: provider === "claude-code" ? "2.1.326" : "0.172.0", size: provider === "claude-code" ? 353_037_664 : 179_280_925, state: "missing" })] };
      },
    });
    setup("agents", { setupPrerequisites: vi.fn(async () => prereq()), agentDownloads: downloads.bridge }, cli);
    const row = (name: string) => screen.getByText(name).closest('[data-slot="setting-row"]') as HTMLElement;
    await screen.findByRole("checkbox", { name: "Protect Claude Code" });
    expect(await within(row("Claude Code")).findByText("OpenBox uses its own verified copy (2.1.326, 353 MB).")).toBeTruthy();
    expect(within(row("Claude Code")).getByText("Found Claude Code at /Users/dev/.local/bin/claude, but OpenBox can’t use it: it is not signed by Q6L2SF6YDW, the publisher OpenBox pins.")).toBeTruthy();
    // An unverified install's version is never shown, even if one is sent.
    expect(within(row("Claude Code")).queryByText(/2\.1\.340/)).toBeNull();
    expect(within(row("Claude Code")).getByRole("button", { name: "Download Claude Code" })).toBeTruthy();
    // A malformed detection reads as nothing found.
    expect(await within(row("Codex")).findByText("179 MB")).toBeTruthy();
  });

  it("uses a verified install of the developer's own and still offers OpenBox's verified copy", async () => {
    const downloads = fakeAgentDownloads();
    const prereq = (): SetupPrerequisites => ({
      ...ready(),
      tools: ready().tools.map((tool) => tool.provider === "claude-code"
        ? { ...tool, installed: true, selected: false, runtime_source: "external-verified", runtime_version: "2.1.340", sign_in: "signed_out",
          runtime_path: "/Users/dev/.local/share/claude/versions/2.1.340",
          detected: { path: "/Users/dev/.local/bin/claude", version: "2.1.340", verified: true } }
        : { ...tool, installed: false, selected: false, runtime_source: "bundled", sign_in: undefined }),
      checker_options: [],
    });
    const cli = fakeCli({
      "setup runtime": { lines: [doc({ installed: false, version: "2.1.326", size: 353_037_664, state: "missing" })] },
    });
    setup("agents", { setupPrerequisites: vi.fn(async () => prereq()), agentDownloads: downloads.bridge }, cli);
    const row = (name: string) => screen.getByText(name).closest('[data-slot="setting-row"]') as HTMLElement;
    await screen.findByRole("checkbox", { name: "Protect Claude Code" });
    expect(await within(row("Claude Code")).findByText("Using your installed Claude Code 2.1.340, signed by its publisher and verified by OpenBox.")).toBeTruthy();
    expect(within(row("Claude Code")).queryByRole("button", { name: "Download Claude Code" })).toBeNull();
    expect(within(row("Claude Code")).getByRole("button", { name: "Sign in to Claude Code" })).toBeTruthy();
    fireEvent.click(await within(row("Claude Code")).findByRole("button", { name: "Use OpenBox’s verified copy of Claude Code" }));
    expect(downloads.bridge.start).toHaveBeenCalledExactlyOnceWith("claude-code");
  });

  it("connects a bundled provider and requires a model response before continuing", async () => {
    const original = ready();
    const bundled = (signedIn: boolean): SetupPrerequisites => ({
      ...original,
      tools: original.tools.map((t) => t.provider === "claude-code" ? {
        ...t, selected: false, runtime_source: "bundled", runtime_version: "1.0",
        sign_in: signedIn ? "signed_in" : "signed_out",
      } : t),
    });
    const setupPrerequisites = vi.fn<Platform["setupPrerequisites"]>()
      .mockResolvedValueOnce(bundled(false))
      .mockResolvedValue(bundled(true));
    const cli = fakeCli({
      "lms login --provider claude-code --require-bundled": ok(),
      "lms verify --provider claude-code --model claude-sonnet-5-5 --effort default --require-bundled": [
        { lines: [doc({ verified: true, auth_mode: "api_key", runtime_source: "bundled", provider: "claude-code", model: "claude-sonnet-5-5", reason: "Switch to subscription sign-in." })] },
        { lines: [doc({ verified: true, auth_mode: "subscription", subscription_verified: false, runtime_source: "bundled", provider: "claude-code", model: "claude-sonnet-5-5" })] },
      ],
    });
    const { platform } = setup("agents", { setupPrerequisites }, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Sign in to Claude Code" }));
    await waitFor(() => expect(button("Continue").disabled).toBe(false));
    expect(cli.argsOf()[0]).toBe("lms login --provider claude-code --require-bundled");
    fireEvent.click(button("Continue"));
    fireEvent.click(button("Protect My Agents"));
    expect(await screen.findByText("Switch to subscription sign-in.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Check Again" }));
    expect(await screen.findByText("Subscription billing hasn’t been confirmed by the provider.")).toBeTruthy();
    expect(button("Confirm").disabled).toBe(false);
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
    // Coming back to the window checks prerequisites again, as after signing in somewhere else.
    act(() => { window.dispatchEvent(new Event("focus")); });
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(false));
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
  });

  it.each(["browser", "code"] as const)("finishes bundled Claude Code Connect using %s", async (flow) => {
    const command = "lms login --provider claude-code --require-bundled";
    const browserUrl = "https://auth.example.test/browser";
    const codeUrl = "https://auth.example.test/code";
    const openUrl = vi.fn<Platform["openUrl"]>().mockResolvedValue(undefined);
    const initial = ready();
    const bundled = (signedIn: boolean): SetupPrerequisites => ({
      ...initial,
      tools: initial.tools.map((tool) => tool.provider === "claude-code" ? {
        ...tool, runtime_source: "bundled", runtime_version: "1.0",
        sign_in: signedIn ? "signed_in" : "signed_out",
      } : tool),
    });
    const setupPrerequisites = vi.fn<Platform["setupPrerequisites"]>()
      .mockResolvedValueOnce(bundled(false))
      .mockResolvedValue(bundled(true));
    const cli = fakeCli({
      [command]: { lines: [
        ev("open_url", { url: browserUrl }),
        ev("paste_code", { url: codeUrl }),
      ] },
    });
    const release = cli.hold(command, "afterOutput");
    const submitted = vi.fn(async () => { release(); });
    const transport = cli.transport;
    setup("agents", { openUrl, setupPrerequisites }, {
      ...cli,
      transport: {
        run(args, stdin, onLine, signal, registerCodeSubmission) {
          const login = args.join(" ") === command;
          if (login) registerCodeSubmission?.(submitted);
          return transport.run(args, stdin, onLine, signal).then((exit) => {
            if (login) onLine(ok().lines[0]!);
            return exit;
          });
        },
      },
    });
    fireEvent.click(await screen.findByRole("button", { name: "Sign in to Claude Code" }));
    const input = await screen.findByLabelText<HTMLInputElement>("Claude Code authentication code");
    expect(input.type).toBe("password");
    if (flow === "browser") {
      fireEvent.click(screen.getByRole("button", { name: "Open Browser" }));
      expect(openUrl).toHaveBeenCalledWith(browserUrl);
      release();
    } else {
      fireEvent.click(screen.getByRole("button", { name: "Open Code Page" }));
      expect(openUrl).toHaveBeenCalledWith(codeUrl);
      fireEvent.change(input, { target: { value: "  sample-code#sample-state  " } });
      if (!input.form) throw new Error("Expected a sign-in code form");
      fireEvent.submit(input.form);
      expect(submitted).toHaveBeenCalledExactlyOnceWith("sample-code#sample-state");
      expect(input.value).toBe("");
    }
    await waitFor(() => expect(setupPrerequisites).toHaveBeenCalledTimes(2));
    expect(screen.queryByLabelText("Claude Code authentication code")).toBeNull();
    expect(cli.calls).toEqual([{ args: command.split(" ") }]);
    if (flow === "browser") expect(submitted).not.toHaveBeenCalled();
  });

  it("discards a model result if the setup step closes while the probe is running", async () => {
    const prior = ready();
    const bundled = { ...prior, tools: prior.tools.map((t) => ({ ...t, runtime_source: t.selected ? "bundled" : undefined })) };
    const command = "lms verify --provider claude-code --model claude-sonnet-5-5 --effort default --require-bundled";
    const cli = fakeCli({ [command]: { lines: [doc({ verified: true, auth_mode: "subscription", runtime_source: "bundled", provider: "claude-code", model: "claude-sonnet-5-5" })] } });
    const release = cli.hold(command);
    setup("settings", { setupPrerequisites: async () => bundled }, cli);
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(false));
    fireEvent.click(button("Protect My Agents"));
    expect(await screen.findByRole("button", { name: "Cancel Verification" })).toBeTruthy();
    fireEvent.click(button("Back"));
    await heading("Which agents should OpenBox protect?");
    await act(async () => release());
    fireEvent.click(button("Continue"));
    expect((await screen.findByRole<HTMLButtonElement>("button", { name: "Protect My Agents" })).disabled).toBe(false);
    expect(screen.queryByRole("button", { name: "Confirm" })).toBeNull();
  });

  it("defers installation until the final confirmation, then walks to the scan, Vault, Multiplayer and Ready", async () => {
    const { cli, platform, onFinish } = setup();
    await heading("Set up OpenBox Catalyst");
    expect(screen.queryByRole("button", { name: /Scan This/ })).toBeNull();
    fireEvent.click(button("Get Started"));
    await heading("Choose the agents to protect");
    expect(screen.getByText("Step 1 of 8")).toBeTruthy();
    const setupSteps = screen.getByRole("navigation", { name: "Setup steps" });
    expect(within(setupSteps).getByText("Choose agents")).toBeTruthy();
    expect(within(setupSteps).queryByText("Administrator access")).toBeNull();
    // Nothing is chosen for the developer: Continue waits for an agent.
    expect(button("Continue").disabled).toBe(true);
    fireEvent.click(await screen.findByRole("checkbox", { name: "Protect Claude Code" }));
    fireEvent.click(screen.getByRole("checkbox", { name: "Protect Codex" }));
    fireEvent.click(button("Continue"));
    await heading("Who is OpenBox for?");
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
    fireEvent.click(button("Continue"));
    await heading("Connect your agents");
    // Only the agents chosen earlier, and no choosing again.
    expect(screen.queryByRole("checkbox", { name: /Protect/ })).toBeNull();
    expect(screen.queryByText("Muse Code")).toBeNull();
    fireEvent.click(button("Continue"));
    await heading("Turn on protection");
    pickModel("Claude Opus 5.5 · Claude Code");
    expect(screen.getByRole("switch", { name: "Notifications" }).getAttribute("aria-checked")).toBe("true");
    expect(screen.getByRole("switch", { name: "App analytics" }).getAttribute("aria-checked")).toBe("false");
    fireEvent.click(screen.getByRole("switch", { name: "App analytics" }));
    expect(cli.calls).toEqual([]);
    expect(platform.notifications.setEnabled).not.toHaveBeenCalled();
    expect(platform.track).not.toHaveBeenCalled();
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
    expect(readOnboardingProgress()).toBeNull();
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(false));
    fireEvent.click(button("Protect My Agents"));
    await waitFor(() => expect(platform.finishOnboarding).toHaveBeenCalledExactlyOnceWith({ providers: ["claude-code", "codex"], mode: "standalone", default_model: { provider: "claude-code", model: "claude-opus-5-5", effort: "default" }, notifications: true, analytics: true }));
    // Protection on, a first run goes on to the scan rather than finishing.
    await screen.findByText("Step 5 of 8");
    expect(onFinish).not.toHaveBeenCalled();
    await waitFor(() => expect(button("Continue").disabled).toBe(false));
    fireEvent.click(button("Continue"));
    await heading("Keep keys out of your agents’ reach");
    // Optional steps have Back and Continue only: Continue moves on whether or not anything was added.
    expect(within(footer()).getAllByRole("button").map((b) => b.textContent)).toEqual(["Back", "Continue"]);
    fireEvent.click(button("Continue"));
    await heading("Run agents side by side");
    expect(within(footer()).getAllByRole("button").map((b) => b.textContent)).toEqual(["Back", "Continue"]);
    fireEvent.click(button("Continue"));
    await heading("You’re protected");
    expect(onFinish).not.toHaveBeenCalled();
    // An agent that wasn't installed is named as not protected, not left out.
    expect(screen.getByText(/^Muse Code isn’t protected$/)).toBeTruthy();
    expect(screen.getByText(/isn’t installed on this Mac\. Add it any time from Settings\./)).toBeTruthy();
    fireEvent.click(button("Open OpenBox"));
    expect(onFinish).toHaveBeenCalledExactlyOnceWith(undefined, "standalone");
    expect(readOnboardingProgress()?.complete).toBe(true);
  });

  it("adds a key to the Vault and turns Multiplayer off on the pages themselves, showing Just Me no Team plan", async () => {
    const cli = fakeCli({
      "vault status": { lines: [doc({ accounts: [], grants: [], approvals: [] })] },
      "vault templates": { lines: [doc({ templates: [{ id: "openai", name: "OpenAI", category: "ai", api_url: "https://api.openai.com/v1", key_env: "OPENAI_API_KEY", base_env: "OPENAI_BASE_URL" }] })] },
      "vault account save": { lines: [doc({ account: { name: "openai", kind: "apikey" } })] },
      "config set": { lines: [JSON.stringify({ schema_version: 1, event: "result", ok: true, changes: [] })] },
    });
    const { emit, onFinish } = setup("done", { setupPrerequisites: vi.fn(async () => ready()) }, cli);
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(false));
    emit({ phase: "complete", message: "Verified", mode: "standalone" });
    await screen.findByText("Step 5 of 8");
    fireEvent.click(button("Continue"));
    await heading("Keep keys out of your agents’ reach");
    expect(screen.queryByText("Team Vault")).toBeNull();
    fireEvent.change(await screen.findByLabelText(/API key$/), { target: { value: "sk-test" } });
    fireEvent.click(await screen.findByRole("button", { name: "Add to Vault" }));
    expect(await screen.findByText("Added just now")).toBeTruthy();
    const saved = cli.calls.find((c) => c.args.join(" ") === "vault account save");
    expect(JSON.parse(saved!.stdin!)).toMatchObject({ account: { name: "openai", kind: "apikey", api_url: "https://api.openai.com/v1", key_env: "OPENAI_API_KEY" }, material: { key: "sk-test" } });
    // The key is dropped from the form once it is saved.
    expect((screen.getByLabelText(/API key$/) as HTMLInputElement).value).toBe("");
    fireEvent.click(button("Continue"));
    await heading("Run agents side by side");
    expect(screen.queryByText("Team presence")).toBeNull();
    fireEvent.click(screen.getByRole("switch", { name: "Multiplayer" }));
    await waitFor(() => expect(cli.calls.some((c) => c.args.join(" ") === "config set" && JSON.parse(c.stdin!).changes.multiplayer === "false")).toBe(true));
    fireEvent.click(button("Continue"));
    await heading("You’re protected");
    expect(screen.getByText("openai stored in your Keychain")).toBeTruthy();
    expect(screen.getByText(/^Off\./)).toBeTruthy();
    fireEvent.click(button("Open OpenBox"));
    expect(onFinish).toHaveBeenCalledExactlyOnceWith(undefined, "standalone");
  });

  it("shows a running setup as one progress bar, and the steps that ran only after a failure", async () => {
    const { emit } = setup("done", { setupPrerequisites: vi.fn(async () => ready()) });
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(false));
    const step = (name: string, status: string) => ({ schema_version: 1, event: "step", name, status });
    emit({ phase: "running", message: "Applying setup choices…", events: [step("hooks", "done"), step("lms", "running")], jev: { received: 100000000, total: 529296864 }, progress: { done: 3, total: 8, label: "Preparing Claude Code" } });
    await heading("Protecting your agents");
    expect(screen.getByText("Preparing Claude Code")).toBeTruthy();
    expect(screen.getByText("Downloading Jev model · 100 of 530 MB")).toBeTruthy();
    expect(screen.getByText("38%")).toBeTruthy();
    expect(screen.queryByRole("list", { name: "Progress" })).toBeNull();
    // Back and Continue stay in place, unavailable while it runs; Cancel Setup is in the progress card.
    const footerButtons = within(footer()).getAllByRole<HTMLButtonElement>("button");
    expect(footerButtons.map((b) => [b.textContent, b.disabled])).toEqual([["Back", true], ["Continue", true]]);
    expect(within(document.querySelector<HTMLElement>("[data-slot=setup-progress]")!).getByRole("button", { name: "Cancel Setup" })).toBeTruthy();
    // A stage found on the way raises the total; the bar does not move backwards.
    emit({ phase: "running", message: "Applying setup choices…", progress: { done: 3, total: 9, label: "Saving your default model" } });
    expect(await screen.findByText("Saving your default model")).toBeTruthy();
    expect(screen.getByText("38%")).toBeTruthy();
    emit({ phase: "rolled_back", message: "Restored", error: "boom", events: [step("hooks", "done"), step("lms", "failed")] });
    fireEvent.click(await screen.findByRole("button", { name: "Show what setup did" }));
    expect(screen.getByRole("list", { name: "Progress" })).toBeTruthy();
  });

  it("names an agent that isn't installed, with a way to look again, instead of leaving it out", async () => {
    const setupPrerequisites = vi.fn(async () => ready());
    setup("admin", { setupPrerequisites });
    expect(await screen.findByText("Muse Code")).toBeTruthy();
    expect(screen.getByText("Not installed")).toBeTruthy();
    expect(screen.getByText(/Install Muse Code to protect it too/)).toBeTruthy();
    expect(screen.queryByRole("checkbox", { name: "Protect Muse Code" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Check Again" }));
    await waitFor(() => expect(setupPrerequisites).toHaveBeenCalledTimes(2));
  });

  it.each([
    ["engine_signature", "This copy of OpenBox can't install its engine", "The administrator step made no changes on your Mac."],
    ["cancelled", "The password prompt was closed", "The administrator step made no changes on your Mac."],
    ["not_admin", "This account can't approve the install", "The administrator step made no changes on your Mac."],
    ["apply_failed", "The engine couldn't be installed", "Some of it may have been installed; trying again finishes it."],
  ] as const)("words a %s administrator step in plain language and keeps the raw text behind details", async (kind, title, changed) => {
    const detail = "0:979: execution error: error: install_engine: refusing the engine (1)";
    const finishOnboarding = vi.fn<Platform["finishOnboarding"]>()
      .mockResolvedValueOnce({ phase: "rolled_back", message: "Restored", admin_failure: { ok: false, prompted: kind !== "engine_signature", kind, detail, may_have_applied: kind === "apply_failed" } })
      .mockResolvedValueOnce({ phase: "complete", message: "Done" });
    setup("done", { setupPrerequisites: vi.fn(async () => ready()), finishOnboarding });
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(false));
    fireEvent.click(button("Protect My Agents"));
    expect(await screen.findByText(title)).toBeTruthy();
    expect(screen.getByText(changed)).toBeTruthy();
    expect(screen.queryByText(detail)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Show Technical Details" }));
    expect(screen.getByText(detail)).toBeTruthy();
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(false));
    fireEvent.click(button("Protect My Agents"));
    await waitFor(() => expect(finishOnboarding).toHaveBeenCalledTimes(2));
  });

  it("words the administrator step for Windows: its prompt, its path, this PC, and a declined prompt as cancelled", async () => {
    const withMuse = (): SetupPrerequisites => ({ ...ready(), tools: ready().tools.map((t) => t.provider === "muse" ? { ...t, installed: true, sign_in: "signed_in" as const } : t) });
    const { emit } = setup("admin", { strings: windowsStrings, setupPrerequisites: vi.fn(async () => withMuse()) });
    await waitFor(() => expect(button("Continue").disabled).toBe(false));
    expect(screen.getByText("C:\\Program Files\\OpenBox\\openbox.exe")).toBeTruthy();
    expect(screen.getAllByText("Found on this PC")).toHaveLength(3);
    expect(screen.getByText("During installation, OpenBox asks for Windows administrator approval once for all selected agents.")).toBeTruthy();
    const noMacWording = () => expect(document.body.textContent).not.toMatch(/macOS|\bMac\b|\/Library|password once/);
    noMacWording();

    emit({ phase: "running", message: "", progress: { done: 5, total: 8, label: "Installing protection" } });
    expect(await screen.findByText(windowsStrings.adminStep.waiting)).toBeTruthy();
    noMacWording();

    const detail = "the administrator step was declined, so OpenBox's hooks were not installed for claude-code. Nothing was changed; anything installed before keeps working. Run the same command again to retry";
    emit({ phase: "rolled_back", message: "Restored", admin_failure: { ok: false, prompted: true, kind: "cancelled", detail, may_have_applied: false } });
    const title = await screen.findByText("The administrator prompt was closed");
    expect(title.closest(".bg-secondary")).toBeTruthy();
    expect(title.closest(".bg-tint-warning")).toBeNull();
    expect(screen.getByText("OpenBox needs an administrator's approval once, to put its engine where agents can't switch it off.")).toBeTruthy();
    expect(screen.getByText("The administrator step made no changes on your PC.")).toBeTruthy();
    expect(screen.queryByText("The administrator step couldn't start")).toBeNull();
    noMacWording();
  });

  it.each([
    ["not_admin", "Installing OpenBox's engine needs a Windows administrator, and this account isn't one."],
    ["engine_signature", "Its engine isn't signed the way Windows needs before OpenBox runs it with administrator rights. This is a problem with the download, not with your PC."],
    ["apply_failed", "Windows ran the administrator step, but it didn't finish."],
  ] as const)("words a %s administrator step for Windows without macOS text", async (kind, body) => {
    const { emit } = setup("done", { strings: windowsStrings, setupPrerequisites: vi.fn(async () => ready()) });
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(false));
    emit({ phase: "rolled_back", message: "Restored", admin_failure: { ok: false, prompted: true, kind, detail: "raw", may_have_applied: false } });
    expect(await screen.findByText(body)).toBeTruthy();
    expect(document.body.textContent).not.toMatch(/macOS|\bMac\b|\/Library/);
  });

  it("keeps the macOS administrator step's words and path", async () => {
    const { emit } = setup("admin", { setupPrerequisites: vi.fn(async () => ready()) });
    await waitFor(() => expect(button("Continue").disabled).toBe(false));
    expect(screen.getByText("/Library/Application Support/OpenBox/bin/openbox")).toBeTruthy();
    expect(screen.getAllByText("Found on this Mac")).toHaveLength(2);
    expect(screen.getByText("During installation, OpenBox asks for your Mac password once for all selected agents.")).toBeTruthy();
    emit({ phase: "running", message: "", progress: { done: 5, total: 8, label: "Installing protection" } });
    expect(await screen.findByText("Enter an administrator’s name and password in the macOS prompt.")).toBeTruthy();
    emit({ phase: "rolled_back", message: "Restored", admin_failure: { ok: false, prompted: true, kind: "cancelled", detail: "(-128)", may_have_applied: false } });
    expect(await screen.findByText("The password prompt was closed")).toBeTruthy();
    expect(screen.getByText("OpenBox needs an administrator's password once, to put its engine where agents can't switch it off.")).toBeTruthy();
    expect(screen.getByText("The administrator step made no changes on your Mac.")).toBeTruthy();
  });

  it("words an administrator step that failed inside setup instead of showing osascript's text", async () => {
    const detail = "0:979: execution error: error: install_engine: refusing the engine: /Library/Application Support/OpenBox/bin/.openbox.tmp is not signed with the hardened runtime (codesign -o runtime) (1)";
    setup("done", { setupPrerequisites: vi.fn(async () => ready()), finishOnboarding: vi.fn(async (): Promise<SetupState> => ({ phase: "rolled_back", message: "Restored", error: `The administrator step did not finish changing OpenBox's hooks: ${detail}` })) });
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(false));
    fireEvent.click(button("Protect My Agents"));
    expect(await screen.findByText("This copy of OpenBox can't install its engine")).toBeTruthy();
    expect(screen.queryByText(new RegExp("execution error"))).toBeNull();
  });

  it("abandons drafts without saving or installing and starts again on Welcome", async () => {
    const first = setup("agents");
    await chooseAgentAndModel();
    fireEvent.click(screen.getByRole("switch", { name: "Notifications" }));
    first.unmount();
    expect(first.platform.finishOnboarding).not.toHaveBeenCalled();
    expect(first.cli.calls).toEqual([]);
    expect(window.localStorage.length).toBe(0);
    setup();
    expect(await heading("Set up OpenBox Catalyst")).toBeTruthy();
  });

  it("refreshes signed-out agents on Continue without using lms login", async () => {
    let signedIn = false;
    const { cli, platform } = setup("agents", { setupPrerequisites: vi.fn(async () => ({ ...ready(), tools: ready().tools.map((t) => t.provider === "claude-code" ? { ...t, sign_in: signedIn ? "signed_in" : "signed_out" } : t) })) });
    expect(await screen.findByText("Sign in using Claude Code itself, then choose Continue.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Sign in to/ })).toBeNull();
    fireEvent.click(button("Continue"));
    expect(await screen.findByText("Sign in to Claude Code. Then choose Continue to check again.")).toBeTruthy();
    signedIn = true;
    fireEvent.click(button("Continue"));
    await heading("Turn on protection");
    expect(platform.setupPrerequisites).toHaveBeenCalledTimes(3);
    expect(cli.calls).toEqual([]);
  });

  it("blocks an unknown sign-in state and an unavailable selected agent", async () => {
    setup("agents", { setupPrerequisites: vi.fn(async () => ({ ...ready(), tools: [{ ...ready().tools[0]!, sign_in: undefined }] })) });
    expect(await screen.findByText("Not verified")).toBeTruthy();
    fireEvent.click(button("Continue"));
    expect(await screen.findByText("Finish connecting your agents")).toBeTruthy();
    expect(screen.queryByRole("heading", { name: "Turn on protection" })).toBeNull();
  });

  it("keeps a draft model choice invalid when a recheck removes it", async () => {
    let available = true;
    setup("settings", { setupPrerequisites: vi.fn(async () => ({ ...ready(), checker_options: available ? prerequisites.checker_options : [] })) });
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(false));
    available = false;
    act(() => { window.dispatchEvent(new Event("focus")); });
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(true));
    expect(screen.getByRole("combobox", { name: "Default model" }).textContent).toBe("No Models Found");
  });

  it("collects organization details without auth before Done", async () => {
    const { platform, cli } = setup("account", { setupPrerequisites: vi.fn(async () => ready()) });
    fireEvent.click(await screen.findByRole("radio", { name: /Organization/ }));
    expect(button("Continue").disabled).toBe(true);
    fireEvent.change(screen.getByLabelText("Organization"), { target: { value: " acme " } });
    fireEvent.click(button("Continue"));
    await heading("Which agents should OpenBox protect?");
    fireEvent.click(button("Continue"));
    await heading("Turn on protection");
    expect(cli.calls).toEqual([]);
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(false));
    fireEvent.click(button("Protect My Agents"));
    await waitFor(() => expect(platform.finishOnboarding).toHaveBeenCalledWith(expect.objectContaining({ mode: "org", organization: { backend_url: "https://api.openbox.ai", core_url: "https://core.openbox.ai", organization: "acme" } })));
  });

  it("validates self-hosted URLs on a reopened agents step and preserves fields when going back", async () => {
    setup("agents", { setupPrerequisites: vi.fn(async () => ready()) });
    fireEvent.click(await screen.findByRole("radio", { name: /Organization/ }));
    fireEvent.click(await screen.findByRole("checkbox", { name: "Self-hosted" }));
    fireEvent.change(screen.getByLabelText("Control plane URL"), { target: { value: "http://example.test" } });
    fireEvent.change(screen.getByLabelText("Data plane URL"), { target: { value: "https://core.example.test" } });
    expect(button("Continue").disabled).toBe(true);
    fireEvent.change(screen.getByLabelText("Control plane URL"), { target: { value: "https://example.test" } });
    await waitFor(() => expect(button("Continue").disabled).toBe(false));
    fireEvent.click(button("Continue"));
    await heading("Turn on protection");
    fireEvent.click(button("Back"));
    await heading("Which agents should OpenBox protect?");
    expect(screen.getByLabelText<HTMLInputElement>("Control plane URL").value).toBe("https://example.test");
  });

  it("serializes Done and marks complete only after the native result", async () => {
    let resolve!: (state: SetupState) => void;
    const finishOnboarding = vi.fn(() => new Promise<SetupState>((r) => { resolve = r; }));
    const { onFinish } = setup("done", { setupPrerequisites: vi.fn(async () => ready()), finishOnboarding });
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(false));
    const done = button("Protect My Agents");
    fireEvent.click(done);
    fireEvent.click(done);
    expect(await heading("Protecting your agents")).toBeTruthy();
    expect(finishOnboarding).toHaveBeenCalledTimes(1);
    expect(onFinish).not.toHaveBeenCalled();
    expect(readOnboardingProgress()).toBeNull();
    await act(async () => resolve({ phase: "complete", message: "Verified", mode: "standalone" }));
    expect(await screen.findByText("Step 5 of 8")).toBeTruthy();
    expect(onFinish).not.toHaveBeenCalled();
  });

  it("keeps failed and rolled-back installation incomplete and permits retry", async () => {
    const finishOnboarding = vi.fn<Platform["finishOnboarding"]>()
      .mockResolvedValueOnce({ phase: "rolled_back", message: "Restored", error: "Second provider failed" })
      .mockResolvedValueOnce({ phase: "complete", message: "Verified", mode: "standalone" });
    const { onFinish } = setup("done", { setupPrerequisites: vi.fn(async () => ready()), finishOnboarding });
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(false));
    fireEvent.click(button("Protect My Agents"));
    expect(await screen.findByText("Second provider failed")).toBeTruthy();
    expect(readOnboardingProgress()).toBeNull();
    expect(onFinish).not.toHaveBeenCalled();
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(false));
    fireEvent.click(button("Protect My Agents"));
    expect(await screen.findByText("Step 5 of 8")).toBeTruthy();
    expect(finishOnboarding).toHaveBeenCalledTimes(2);
  });

  it("shows the bundled model check and waits for confirmation when retrying setup", async () => {
    const prior = ready();
    const bundled = { ...prior, tools: prior.tools.map((tool) => tool.selected ? { ...tool, runtime_source: "bundled" as const } : tool) };
    const verify = "lms verify --provider claude-code --model claude-sonnet-5-5 --effort default --require-bundled";
    const cli = fakeCli({
      [verify]: [
        { lines: [doc({ verified: false, reason: "Sign in again to verify the model." })] },
        { lines: [doc({ verified: true, auth_mode: "subscription", runtime_source: "bundled", provider: "claude-code", model: "claude-sonnet-5-5" })] },
      ],
    });
    const { platform } = setup("done", {
      setupPrerequisites: async () => bundled,
      setupStatus: async () => ({ phase: "rolled_back", message: "Setup was restored." }),
    }, cli);
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(false));
    fireEvent.click(button("Protect My Agents"));
    expect(await screen.findByText("Sign in again to verify the model.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Confirm" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Check Again" }));
    expect(await screen.findByText("Subscription billing hasn’t been confirmed by the provider.")).toBeTruthy();
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
    fireEvent.click(button("Confirm"));
    await waitFor(() => expect(platform.finishOnboarding).toHaveBeenCalledOnce());
  });

  it("names administrator-owned hooks a rollback left, never calls them restored, and removes them", async () => {
    const left: SetupState = {
      phase: "rolled_back",
      message: "Administrator-owned hooks for Claude Code are still installed: setup restored only your own settings. Choose Remove to take them out.",
      error: "The administrator prompt was cancelled, so this administrator step changed nothing.",
      admin_cleanup: ["claude-code"],
    };
    const removeSetupAdminHooks = vi.fn<Platform["removeSetupAdminHooks"]>(async () => ({ phase: "rolled_back", message: "OpenBox's administrator-owned hooks were removed. You can try setup again." }));
    setup("done", { setupPrerequisites: vi.fn(async () => ready()), finishOnboarding: vi.fn(async () => left), removeSetupAdminHooks });
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(false));
    fireEvent.click(button("Protect My Agents"));
    const note = await screen.findByRole("region", { name: "Administrator-owned hooks left by setup" });
    expect(within(note).getByText("Administrator-owned hooks for Claude Code are still installed")).toBeTruthy();
    expect(screen.queryByText(/were restored/)).toBeNull();
    fireEvent.click(within(note).getByRole("button", { name: "Remove Hooks" }));
    await waitFor(() => expect(removeSetupAdminHooks).toHaveBeenCalledTimes(1));
    expect(await screen.findByText("OpenBox's administrator-owned hooks were removed. You can try setup again.")).toBeTruthy();
    expect(screen.queryByRole("region", { name: "Administrator-owned hooks left by setup" })).toBeNull();
  });

  it("offers only recovery when restoration remains unverified", async () => {
    const { platform, onFinish } = setup("welcome", { setupStatus: vi.fn<Platform["setupStatus"]>(async () => ({ phase: "recovery_required", message: "A settings file changed while setup was running." })) });
    expect(await heading("Setup needs recovery")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Protect My Agents" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Back" })).toBeNull();
    expect(readOnboardingProgress()).toBeNull();
    expect(screen.queryByText("Choose at least one agent.")).toBeNull();
    expect(screen.queryByText("Notifications")).toBeNull();
    fireEvent.click(button("Retry Recovery"));
    await heading("Ready to protect your agents");
    expect(platform.retrySetupRecovery).toHaveBeenCalledTimes(1);
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
    expect(onFinish).not.toHaveBeenCalled();
  });

  it("reconnects to browser progress and delegates cancellation to native", async () => {
    const { platform, onFinish } = setup("welcome", { setupStatus: vi.fn<Platform["setupStatus"]>(async () => ({ phase: "awaiting_browser", message: "Sign in", browser: { url: "https://auth.example.test", code: "CODE-123" } })) });
    expect(await screen.findByText("CODE-123")).toBeTruthy();
    fireEvent.click(button("Open Browser"));
    expect(platform.openUrl).toHaveBeenCalledWith("https://auth.example.test");
    fireEvent.click(screen.getByRole("button", { name: "Cancel Setup" }));
    await heading("Ready to protect your agents");
    expect(platform.cancelSetup).toHaveBeenCalledTimes(1);
    expect(onFinish).not.toHaveBeenCalled();
  });

  it("does not report rollback when the native result channel disconnects", async () => {
    const setupStatus = vi.fn<Platform["setupStatus"]>()
      .mockResolvedValueOnce({ phase: "idle", message: "" })
      .mockRejectedValueOnce(new Error("Disconnected"));
    setup("done", { setupPrerequisites: vi.fn(async () => ready()), setupStatus, finishOnboarding: vi.fn(async () => { throw new Error("Disconnected"); }) });
    await waitFor(() => expect(button("Protect My Agents").disabled).toBe(false));
    fireEvent.click(button("Protect My Agents"));
    await heading("Setup needs recovery");
    expect(screen.queryByText(/Changes from this attempt were restored/)).toBeNull();
    expect(readOnboardingProgress()).toBeNull();
  });

  it("recovers a completed native transaction without running installation again", async () => {
    const { platform, onFinish } = setup("welcome", { setupStatus: vi.fn<Platform["setupStatus"]>(async () => ({ phase: "complete", message: "Verified", mode: "org" })) });
    expect(await screen.findByText("Step 5 of 8")).toBeTruthy();
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
    expect(onFinish).not.toHaveBeenCalled();
  });

  it("finishes straight away when setup was reopened to switch who OpenBox is for", async () => {
    const { onFinish, emit } = setup("agents", { setupPrerequisites: vi.fn(async () => ready()) });
    await screen.findByRole("checkbox", { name: "Protect Claude Code" });
    emit({ phase: "complete", message: "Verified", mode: "org" });
    await waitFor(() => expect(onFinish).toHaveBeenCalledExactlyOnceWith(undefined, "org"));
  });
});
