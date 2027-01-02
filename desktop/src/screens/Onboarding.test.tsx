// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, onTestFinished, vi } from "vitest";
import { readOnboardingProgress } from "../onboarding-progress";
import type { Platform, SetupPrerequisites, SetupState } from "../platform/types";
import { macosStrings } from "../platform/macos/strings";
import { windowsStrings } from "../platform/windows/strings";
import { doc, ev, fakeAgentDownloads, fakeCli, fakePlatform, ok, renderWith, sessionList } from "../testing/harness";
import { takeStartRequest } from "./workspace/start-request";
import Onboarding, { FIRST_ACTION_POLL_MS, FIRST_ACTION_WAIT_MS, type Step } from "./Onboarding";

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
function setup(initialStep: Step = "welcome", overrides: Partial<Platform> = {}, cli = fakeCli({}), props: { initialMode?: "standalone" | "org" } = {}) {
  const onFinish = vi.fn();
  let listener: (state: SetupState) => void = () => undefined;
  const platform = fakePlatform(cli, {
    setupPrerequisites: vi.fn(async () => structuredClone(prerequisites)),
    onSetupState: vi.fn(async (fn) => { listener = fn; return () => { listener = () => undefined; }; }),
    ...overrides,
  });
  const rendered = renderWith(<Onboarding initialStep={initialStep} onFinish={onFinish} {...props} />, cli, platform);
  return { ...rendered, cli, onFinish, platform, emit: (next: SetupState) => act(() => listener(next)) };
}
/** Setup's first screen, Choose your agents. */
const SCREEN1 = "Choose your agents";
/** The screen after it, before anything is installed. */
const APPROVAL = "Allow background checks?";
/** The steps at the top as a screen reader hears them. */
const progress = () => within(screen.getByRole("list", { name: "Setup progress" })).getAllByRole("listitem")
  .map((li) => `${/^\d?(.*?)( ?\(done\))?$/.exec(li.textContent ?? "")![1]}${li.textContent!.includes("(done)") ? " (done)" : ""}${li.getAttribute("aria-current") === "step" ? " (current)" : ""}`);
/** What sits beside Turn on Catalyst while it is off. */
const reason = () => document.querySelector('[data-slot="turn-on-reason"]')?.textContent ?? null;
/** From Choose your agents to Allow background checks, then Continue: the install starts. */
async function turnOnAndContinue(onApproval?: () => void) {
  await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
  fireEvent.click(button("Turn on Catalyst"));
  await heading(APPROVAL);
  onApproval?.();
  await waitFor(() => expect(button("Continue").disabled).toBe(false));
  fireEvent.click(button("Continue"));
}
/** Ticks `names` and unticks every other agent. */
async function only(...names: string[]) {
  for (const box of await screen.findAllByRole("checkbox", { name: /^Use with / })) {
    const want = names.some((n) => box.getAttribute("aria-label") === `Use with ${n}`);
    if ((box.getAttribute("aria-checked") === "true") !== want) fireEvent.click(box);
  }
}
async function chooseAgentAndModel() {
  await heading(SCREEN1);
  await only("Claude Code");
  pickModel("Claude Opus 5.5 · Claude Code");
}

describe("private beta welcome", () => {
  beforeEach(() => window.localStorage.clear());
  afterEach(() => vi.unstubAllEnvs());

  it("opens a beta build on the private beta welcome once, before Welcome, naming Send Feedback only when this build can send it", async () => {
    vi.stubEnv("VITE_OPENBOX_BETA", "1");
    const first = setup("welcome", { feedbackEnabled: vi.fn(async () => true) });
    await heading("Welcome to the private beta");
    expect(screen.getByText("PRIVATE BETA")).toBeTruthy();
    expect(await screen.findByText(/Help › Send feedback…/)).toBeTruthy();
    expect(screen.queryByRole("list", { name: "Setup progress" })).toBeNull();
    fireEvent.click(button("Let’s get set up"));
    await heading(SCREEN1);
    expect(first.platform.finishOnboarding).not.toHaveBeenCalled();
    first.unmount();
    // Passed once, it is not shown again.
    setup();
    expect(await heading(SCREEN1)).toBeTruthy();
  });

  it("leaves Send Feedback out when this build has nowhere to send it", async () => {
    vi.stubEnv("VITE_OPENBOX_BETA", "1");
    setup("welcome", { feedbackEnabled: vi.fn(async () => false) });
    await heading("Welcome to the private beta");
    await act(async () => {});
    expect(screen.queryByText(/Send Feedback/)).toBeNull();
  });

  it("is never shown on a build that is not the beta", async () => {
    setup();
    expect(await heading(SCREEN1)).toBeTruthy();
    expect(screen.queryByText("PRIVATE BETA")).toBeNull();
  });
});

describe("prerequisite-only onboarding", () => {
  beforeEach(() => window.localStorage.clear());

  it("uses Windows administrator approval and names this PC when an agent is missing", async () => {
    setup("welcome", { strings: windowsStrings, setupPrerequisites: vi.fn(async () => ready()) });
    expect(await screen.findByText(/Not installed on this PC/)).toBeTruthy();
    expect(screen.getByText(/saved on this PC, unencrypted\./)).toBeTruthy();
    expect(document.body.textContent).not.toMatch(/Your password|\bMac\b|macOS/);
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
    fireEvent.click(button("Turn on Catalyst"));
    await heading(APPROVAL);
    expect(screen.getByText("Windows will ask you for administrator approval.")).toBeTruthy();
    expect(document.body.textContent).not.toMatch(/Your password|\bMac\b|macOS/);
  });
  it("keeps Windows wording on Catalyst is on, with no Vault or Agent Sync page after it", async () => {
    const cli = fakeCli({ scan: { lines: [] } });
    cli.hold("scan");
    const { emit } = setup("welcome", { strings: windowsStrings, setupPrerequisites: vi.fn(async () => ready()) }, cli);
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
    emit({ phase: "complete", message: "Verified", mode: "standalone" });
    await heading("Catalyst is activated");
    expect(document.body.textContent).not.toMatch(/\bMac\b|macOS|Keychain|Touch ID/);
    expect(screen.queryByText(/Vault|Agent Sync/)).toBeNull();
    expect(within(footer()).getAllByRole("button").map((b) => b.textContent)).toEqual(["Go to Overview"]);
  });
  it.each(["agents", "done"] as const)("shows prerequisite restrictions before installation at %s", async (step) => {
    const { cli, platform } = setup(step, { setupPrerequisites: vi.fn(async () => ({ ...ready(), setup_blocked_reason: "The existing relay needs to be removed first." })) });
    expect(await screen.findByText("The existing relay needs to be removed first.")).toBeTruthy();
    expect(button(step === "agents" ? "Turn on Catalyst" : "Continue").disabled).toBe(true);
    expect(cli.calls).toEqual([]);
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
  });

  it("rejects a malformed setup restriction instead of treating it as readiness", async () => {
    const { platform } = setup("done", { setupPrerequisites: vi.fn(async () => ({ ...ready(), setup_blocked_reason: 42 } as unknown as SetupPrerequisites)) });
    expect(await screen.findByText("Catalyst couldn’t check this Mac is ready. Try again.")).toBeTruthy();
    expect(button("Continue").disabled).toBe(true);
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
  });

  it("downloads a missing agent, keeps Turn on Catalyst off until it is signed in, then turns on", async () => {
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
    const row = (name: string) => screen.getAllByText(name)[0]!.closest('[data-slot="setting-row"]') as HTMLElement;
    const choice = await screen.findByRole("checkbox", { name: "Use with Claude Code" });
    expect(choice.hasAttribute("disabled")).toBe(false);
    expect(await within(row("Claude Code")).findByText("Not installed on this Mac")).toBeTruthy();
    // The tick is the row's only control: no Download button beside it.
    expect(within(row("Claude Code")).queryByRole("button", { name: "Download Claude Code" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Sign in to Claude Code" })).toBeNull();
    fireEvent.click(choice);
    expect(downloads.bridge.start).toHaveBeenCalledExactlyOnceWith("claude-code");
    const progress = { provider: "claude-code", phase: "downloading" as const, received: 175_000_000, total: 350_000_000 };
    act(() => { downloads.emit(progress); });
    expect(screen.getByRole("progressbar").getAttribute("aria-valuenow")).toBe("50");

    // Nothing turns on until the chosen agent is downloaded and signed in, and the reason says so.
    expect(button("Turn on Catalyst").disabled).toBe(true);
    expect(reason()).toBe("Finish connecting Claude Code, or deselect it.");

    fireEvent.click(screen.getByRole("button", { name: "Cancel Claude Code download" }));
    expect(downloads.bridge.cancel).toHaveBeenCalledExactlyOnceWith("claude-code");
    // Ticking again starts it again, after a cancel or a failure.
    act(() => { downloads.emit({ ...progress, phase: "cancelled" as const }); });
    fireEvent.click(choice);
    fireEvent.click(choice);
    act(() => { downloads.emit({ ...progress, phase: "failed", error: "Check your connection and try again." }); });
    expect(await screen.findByText("Check your connection and try again.")).toBeTruthy();
    fireEvent.click(choice);
    fireEvent.click(choice);
    act(() => { installed = true; downloads.emit({ ...progress, phase: "ready", received: progress.total }); });

    fireEvent.click(await screen.findByRole("button", { name: "Sign in to Claude Code" }));
    expect(await within(row("Claude Code")).findByText("Signed in · Ready")).toBeTruthy();
    // The bundled model answers first; then Allow background checks says so before Continue.
    await turnOnAndContinue(() => expect(screen.getByText("Everything’s ready to turn on.")).toBeTruthy());
    await waitFor(() => expect(platform.finishOnboarding).toHaveBeenCalledWith(expect.objectContaining({ providers: ["claude-code"] })));
  });

  it("says where an unusable install is and why, without a version, and downloads the verified copy", async () => {
    const downloads = fakeAgentDownloads();
    const prereq = (): SetupPrerequisites => ({
      ...ready(),
      tools: ready().tools.map((tool) => ({
        ...tool, installed: false, selected: false, runtime_source: "bundled", sign_in: undefined,
        ...(tool.provider === "claude-code" ? { detected: { path: "/Users/dev/.local/bin/claude", version: "2.1.340",
          reason: "it is not signed by Q6L2SF6YDW, the publisher Catalyst pins" } } : {}),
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
    await screen.findByRole("checkbox", { name: "Use with Claude Code" });
    // One short line; where it is and why opens on request.
    expect(await within(row("Claude Code")).findByText("Can’t use the copy on this Mac")).toBeTruthy();
    expect(within(row("Claude Code")).queryByText(/We found Claude Code/)).toBeNull();
    // Why? answers in a dialog titled with the question, so the list never moves.
    fireEvent.click(within(row("Claude Code")).getByRole("button", { name: "Why?" }));
    const why = await screen.findByRole("dialog", { name: "Why can’t Catalyst use this copy of Claude Code?" });
    expect(within(why).getByText("We found Claude Code, but Catalyst can’t use this copy.")).toBeTruthy();
    expect(within(why).getByText("/Users/dev/.local/bin/claude: it is not signed by Q6L2SF6YDW, the publisher Catalyst pins.")).toBeTruthy();
    fireEvent.click(within(why).getByRole("button", { name: "Done" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    // An unverified install's version is never shown, even if one is sent.
    expect(within(row("Claude Code")).queryByText(/2\.1\.340/)).toBeNull();
    // The tick is the only way to download: no Download button in the row.
    expect(within(row("Claude Code")).queryByRole("button", { name: "Download Claude Code" })).toBeNull();
    // A malformed detection reads as nothing found.
    expect(within(row("Codex")).getByText("Not installed on this Mac")).toBeTruthy();
    expect(within(row("Codex")).getByRole("checkbox", { name: "Use with Codex" })).toBeTruthy();
  });

  it("uses the verified local agent without downloading a fallback", async () => {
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
    await screen.findByRole("checkbox", { name: "Use with Claude Code" });
    // Show the local version and sign-in status.
    expect(await within(row("Claude Code")).findByText("2.1.340")).toBeTruthy();
    expect(within(row("Claude Code")).getByText("Signed out")).toBeTruthy();
    expect(within(row("Claude Code")).queryByRole("button", { name: "Download Claude Code" })).toBeNull();
    expect(within(row("Claude Code")).getByRole("button", { name: "Sign in to Claude Code" })).toBeTruthy();
    // Setup offers one control per agent: no second copy to choose here (Settings has it).
    expect(within(row("Claude Code")).queryByRole("button", { name: /More options|Download fallback/ })).toBeNull();
    expect(downloads.bridge.start).not.toHaveBeenCalled();
  });

  it("connects a bundled provider and requires a model response before turning on", async () => {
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
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
    expect(cli.argsOf()[0]).toBe("lms login --provider claude-code --require-bundled");
    fireEvent.click(button("Turn on Catalyst"));
    const probe = await screen.findByText("Switch to subscription sign-in.");
    fireEvent.click(within(probe.closest('[data-slot="setting-row"]') as HTMLElement).getByRole("button", { name: "Check again" }));
    expect(await screen.findByText("We couldn’t confirm this uses your Claude plan. It may be billed to your API account instead.")).toBeTruthy();
    expect(button("Turn on Catalyst").disabled).toBe(false);
    expect(screen.getByRole("heading", { level: 1, name: SCREEN1 })).toBeTruthy();
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
    // Coming back to the window checks prerequisites again, as after signing in somewhere else.
    act(() => { window.dispatchEvent(new Event("focus")); });
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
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
    const input = await screen.findByLabelText<HTMLInputElement>("Claude sign-in code");
    expect(input.type).toBe("password");
    if (flow === "browser") {
      fireEvent.click(screen.getByRole("button", { name: "Open browser" }));
      expect(openUrl).toHaveBeenCalledWith(browserUrl);
      release();
    } else {
      fireEvent.click(screen.getByRole("button", { name: "Open code page" }));
      expect(openUrl).toHaveBeenCalledWith(codeUrl);
      fireEvent.change(input, { target: { value: "  sample-code#sample-state  " } });
      if (!input.form) throw new Error("Expected a sign-in code form");
      fireEvent.submit(input.form);
      expect(submitted).toHaveBeenCalledExactlyOnceWith("sample-code#sample-state");
      expect(input.value).toBe("");
    }
    await waitFor(() => expect(setupPrerequisites).toHaveBeenCalledTimes(2));
    expect(screen.queryByLabelText("Claude sign-in code")).toBeNull();
    // Sign-in can be cancelled, so the call carries the AbortSignal that cancels it.
    expect(cli.calls).toEqual([{ args: command.split(" "), signal: expect.any(AbortSignal) }]);
    if (flow === "browser") expect(submitted).not.toHaveBeenCalled();
  });

  it("discards a model result when its check is cancelled while running", async () => {
    const prior = ready();
    const bundled = { ...prior, tools: prior.tools.map((t) => ({ ...t, runtime_source: t.selected ? "bundled" : undefined })) };
    const command = "lms verify --provider claude-code --model claude-sonnet-5-5 --effort default --require-bundled";
    const cli = fakeCli({ [command]: { lines: [doc({ verified: true, auth_mode: "subscription", runtime_source: "bundled", provider: "claude-code", model: "claude-sonnet-5-5" })] } });
    const release = cli.hold(command);
    setup("settings", { setupPrerequisites: async () => bundled }, cli);
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
    fireEvent.click(button("Turn on Catalyst"));
    expect(await screen.findByRole("button", { name: /Checking the model/ })).toBeTruthy();
    // One loading state, on the button: no model-check row appears in the list while it runs.
    expect(screen.queryByText("Model check")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await act(async () => release());
    expect((await screen.findByRole<HTMLButtonElement>("button", { name: "Turn on Catalyst" })).disabled).toBe(false);
    expect(screen.getByRole("heading", { level: 1, name: SCREEN1 })).toBeTruthy();
  });
  it("walks Connect then Activate: chooses agents, asks for approval, and installs nothing until Continue", async () => {
    const cli = fakeCli({ scan: { lines: [] } });
    const { platform } = setup("welcome", {}, cli);
    await heading(SCREEN1);
    expect(screen.getByText("Compatible agents are preselected. You can change this later.")).toBeTruthy();
    const stepper = screen.getByRole("list", { name: "Setup progress" });
    const stepNames = within(stepper).getAllByRole("listitem").map((li) => li.textContent).filter(Boolean);
    expect(stepNames).toEqual(["1Choose agents", "2Allow checks", "3Turn on"]);
    expect(within(stepper).getByText("Choose agents").closest("li")?.getAttribute("aria-current")).toBe("step");
    // Every signed-in agent is ticked, and the recommended model is chosen.
    const claude = await screen.findByRole("checkbox", { name: "Use with Claude Code" });
    await waitFor(() => expect(claude.getAttribute("aria-checked")).toBe("true"));
    expect(screen.getByRole("checkbox", { name: "Use with Codex" }).getAttribute("aria-checked")).toBe("true");
    expect(screen.getByRole("checkbox", { name: "Use with Muse Code" }).getAttribute("aria-checked")).toBe("false");
    expect(screen.getByRole("combobox", { name: "Default model" }).textContent).toBe("Claude Sonnet 5.5 · Claude Code (recommended)");
    expect(reason()).toBeNull();
    // With nothing ticked, Turn on Catalyst stays pressable and says what is missing; pressing it
    // outlines the list and the model in red and goes nowhere.
    await only();
    await waitFor(() => expect(reason()).toBe("Choose at least one agent and a model."));
    expect(screen.getByRole("combobox", { name: "Default model" }).textContent).toBe("Tick an agent to see its models");
    expect(button("Turn on Catalyst").disabled).toBe(false);
    expect(screen.getByRole("combobox", { name: "Default model" }).getAttribute("aria-invalid")).toBeNull();
    fireEvent.click(button("Turn on Catalyst"));
    expect(reason()).toBe("Choose at least one agent and a model to turn on Catalyst.");
    expect(document.querySelector('[data-slot="turn-on-reason"]')!.className).toContain("text-tint-error-foreground");
    expect(screen.getByRole("combobox", { name: "Default model" }).getAttribute("aria-invalid")).toBe("true");
    expect(claude.closest('[data-slot="card"]')!.className).toContain("border-destructive");
    expect(screen.getByRole("heading", { level: 1, name: SCREEN1 })).toBeTruthy();
    // No question about an organization, analytics or notifications here.
    expect(screen.queryByRole("radio", { name: /Organization/ })).toBeNull();
    expect(screen.queryByLabelText("Organization")).toBeNull();
    expect(screen.queryByRole("switch")).toBeNull();
    expect(screen.queryByText(/analytics/i)).toBeNull();
    expect(screen.getByText(/Uses your Claude Code plan\. Prompts, replies and commands are saved on this Mac, unencrypted\./)).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "What is sent?" }));
    const sent = await screen.findByRole("dialog", { name: "What is sent?" });
    expect(within(sent).getByRole("region", { name: "What is sent" }).textContent).toContain("App analytics");
    // Saving chat content is on by default, so setup must never say that it is off.
    expect(sent.textContent).toMatch(/are saved here unless you turn off Save chat content/);
    expect(sent.textContent).toMatch(/aren’t encrypted/);
    fireEvent.click(within(sent).getByRole("button", { name: "Done" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await only("Claude Code", "Codex");
    expect(claude.closest('[data-slot="card"]')!.className).not.toContain("border-destructive");
    pickModel("Claude Opus 5.5 · Claude Code");
    const claudeRow = screen.getByRole("checkbox", { name: "Use with Claude Code" }).closest('[data-slot="setting-row"]') as HTMLElement;
    expect(within(claudeRow).getByText("Signed in · Ready")).toBeTruthy();
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
    expect(reason()).toBeNull();
    fireEvent.click(button("Turn on Catalyst"));
    // Allow background checks: what changes, before the administrator prompt, and nothing installed yet.
    await heading(APPROVAL);
    expect(screen.getByText("macOS will ask you for administrator approval.")).toBeTruthy();
    // Sharing starts on: one line says so, and where to turn it off, before anything is installed.
    expect(screen.getByText("Catalyst shares app analytics by default, never your code or prompts. To turn this off, go to Settings → Privacy → Share app analytics.")).toBeTruthy();
    expect(screen.getByText("Catalyst installs a background service and connects it to Claude Code and Codex. Checks continue when you close the app.")).toBeTruthy();
    expect(progress()).toEqual(["Choose agents (done)", "Allow checks (current)", "Turn on"]);
    fireEvent.click(screen.getByRole("button", { name: "What changes on this Mac?" }));
    const changesDialog = await screen.findByRole("dialog", { name: "What changes on this Mac?" });
    const changes = within(changesDialog).getByRole("region", { name: "What turning on changes" });
    expect(within(changes).getByText("A background helper")).toBeTruthy();
    expect(within(changes).getByText("A setting in Claude Code and Codex so Catalyst sees each action")).toBeTruthy();
    expect(within(changes).getByText("An approval prompt")).toBeTruthy();
    expect(changes.textContent).toContain("You can remove it from Settings › General.");
    // One heading: the dialog's.
    expect(within(changesDialog).queryByText(/What turning on changes on this/)).toBeNull();
    fireEvent.click(within(changesDialog).getByRole("button", { name: "Done" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(within(footer()).getAllByRole("button").map((b) => b.textContent)).toEqual(["Decline", "Continue"]);
    expect(cli.calls).toEqual([]);
    expect(platform.notifications.setEnabled).not.toHaveBeenCalled();
    expect(platform.track).not.toHaveBeenCalled();
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
    expect(readOnboardingProgress()).toBeNull();
    fireEvent.click(button("Continue"));
    await waitFor(() => expect(platform.finishOnboarding).toHaveBeenCalledExactlyOnceWith({ providers: ["claude-code", "codex"], mode: "standalone", default_model: { provider: "claude-code", model: "claude-opus-5-5", effort: "default" }, notifications: true, analytics: true }));
  });

  // On a Mac, Muse Code has no administrator-owned settings, so no line may promise that only an
  // administrator can change its setting. On Windows it has.
  const LOCKED = "Only an administrator can change it.";
  const KEPT = "Kept as they are. Catalyst adds its checks beside them.";
  const KEPT_OWN = "What you set stays as it is. Catalyst adds its checks beside it.";
  const setting = (names: string) => `A setting in ${names} so Catalyst sees each action`;
  const OWN = `${setting("Muse Code")}Added to your own settings. Muse Code has no administrator-owned settings on this Mac.`;
  it.each([
    ["Mac", macosStrings, ["Claude Code", "Codex"], [setting("Claude Code and Codex") + LOCKED], KEPT],
    ["Mac", macosStrings, ["Claude Code", "Codex", "Muse Code"], [setting("Claude Code and Codex") + LOCKED, OWN], KEPT_OWN],
    ["Mac", macosStrings, ["Muse Code"], [OWN], KEPT_OWN],
    ["PC", windowsStrings, ["Claude Code", "Codex", "Muse Code"], [setting("Claude Code, Codex and Muse Code") + LOCKED], KEPT],
    ["PC", windowsStrings, ["Muse Code"], [setting("Muse Code") + LOCKED], KEPT],
  ] as const)("says on a %s who can change each agent's setting, case %#", async (device, strings, agents, settings, kept) => {
    const model = agents.length > 1 ? ready().default_model! : { provider: "muse", model: "muse-example", effort: "default" };
    const all = (): SetupPrerequisites => ({ ...ready(), default_model: model, tools: ready().tools.map((t) => ({ ...t, installed: true, sign_in: "signed_in" as const })),
      checker_options: [...ready().checker_options!, { provider: "muse", available: true, models: [{ model: "muse-example", efforts: ["default"] }] }] });
    const { emit } = setup("welcome", { strings, setupPrerequisites: vi.fn(async () => all()), answerAdminAccess: vi.fn(async () => undefined), finishOnboarding: vi.fn(() => new Promise(() => undefined)) } as Partial<Platform>);
    await heading(SCREEN1);
    await only(...agents);
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
    fireEvent.click(button("Turn on Catalyst"));
    await heading(APPROVAL);
    const settingRows = (dialog: HTMLElement) => {
      const rows = [...within(dialog).getByRole("region", { name: "What turning on changes" }).querySelectorAll('[data-slot="setting-row"]')].map((r) => r.textContent);
      expect(rows).toHaveLength(settings.length + 3);
      expect(rows.slice(1, -2)).toEqual(settings);
      expect(rows.at(-1)).toBe(`Your agents’ own settings${kept}`);
    };
    const question = `What changes on this ${device}?`;
    fireEvent.click(screen.getByRole("button", { name: question }));
    const changes = await screen.findByRole("dialog", { name: question });
    settingRows(changes);
    fireEvent.click(within(changes).getByRole("button", { name: "Done" }));
    // The same list, where setup asks before the system's prompt.
    await waitFor(() => expect(button("Continue").disabled).toBe(false));
    fireEvent.click(button("Continue"));
    emit({ phase: "running", message: "", awaiting_admin: "hooks" });
    fireEvent.click(await screen.findByRole("button", { name: "Why does Catalyst need administrator access?" }));
    const why = await screen.findByRole("dialog", { name: "Why does Catalyst need administrator access?" });
    settingRows(why);
    const own = device === "Mac" && agents.some((a) => a === "Muse Code");
    expect(why.textContent!.includes("The setting in Muse Code is in your own settings, where other programs can change it.")).toBe(own);
    expect(why.textContent!.includes("so an agent can’t switch them off")).toBe(!own || agents.length > 1);
  });

  // A window reopened during setup does not know which agents that setup is for.
  it.each([
    [macosStrings, "Only an administrator can change it, except in Muse Code, where it is in your own settings.", KEPT_OWN],
    [windowsStrings, LOCKED, KEPT],
  ] as const)("names no agent in a setup it did not start, case %#", async (strings, who, kept) => {
    const { emit } = setup("welcome", { strings, setupPrerequisites: vi.fn(async () => ready()), answerAdminAccess: vi.fn(async () => undefined) } as Partial<Platform>);
    await heading(SCREEN1);
    emit({ phase: "running", message: "", awaiting_admin: "hooks" });
    fireEvent.click(await screen.findByRole("button", { name: "Why does Catalyst need administrator access?" }));
    const why = await screen.findByRole("dialog", { name: "Why does Catalyst need administrator access?" });
    const rows = [...why.querySelectorAll('[data-slot="setting-row"]')].map((r) => r.textContent);
    expect(rows[1]).toBe(`A setting in your agents so Catalyst sees each action${who}`);
    expect(rows).toHaveLength(4);
    expect(rows.at(-1)).toBe(`Your agents’ own settings${kept}`);
  });

  it("declines background checks without installing anything, then tries approval again or goes back to the agents", async () => {
    const { platform } = setup("welcome", { setupPrerequisites: vi.fn(async () => ready()) });
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
    fireEvent.click(button("Turn on Catalyst"));
    await heading(APPROVAL);
    fireEvent.click(button("Decline"));
    await heading("Catalyst is still not activated");
    expect(progress()).toEqual(["Choose agents (done)", "Allow checks (current)", "Turn on"]);
    expect(screen.getByText("Turning it on needs your Mac password.")).toBeTruthy();
    expect(screen.getByText("No background checks were enabled.")).toBeTruthy();
    expect(within(footer()).getAllByRole("button").map((b) => b.textContent)).toEqual(["Back to agents", "Get help", "Try again"]);
    fireEvent.click(button("Get help"));
    expect(screen.getByRole("region", { name: "Get help" })).toBeTruthy();
    fireEvent.click(button("Try again"));
    await heading(APPROVAL);
    fireEvent.click(button("Decline"));
    fireEvent.click(await screen.findByRole("button", { name: "Back to agents" }));
    await heading(SCREEN1);
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
  });

  it("leaves restoring a backup to Settings: Choose your agents offers no restore", async () => {
    const onOpenSettings = vi.fn();
    const cli = fakeCli({});
    const platform = fakePlatform(cli, { setupPrerequisites: vi.fn(async () => ready()) });
    renderWith(<Onboarding initialStep="welcome" onFinish={vi.fn()} onOpenSettings={onOpenSettings} />, cli, platform);
    await heading(SCREEN1);
    await waitFor(() => expect(button("Turn on Catalyst")).toBeTruthy());
    expect(screen.queryByRole("button", { name: "Restore a backup" })).toBeNull();
    expect(onOpenSettings).not.toHaveBeenCalled();
  });

  const session = (tool: string, id: number, updated_at: string) => ({ session_ref: `sref1_${String(id).padStart(64, "0")}`, session_id: `s${id}`, tool, project_root: "/p", updated_at, goal: { text: "", status: "active", revision: 0 }, active_constraints: 0, pending_extraction: false, pending_question: false, recent_blocks: 0, drifted: false });

  it.each([["claude-code", "Claude Code", "codex"], ["codex", "Codex", "muse"], ["muse", "Muse Code", "claude-code"]])(
    "waits for an action of %s after setup, whatever history says", async (tool, name, other) => {
      vi.useFakeTimers({ shouldAdvanceTime: true });
      onTestFinished(() => { vi.useRealTimers(); });
      const old = session(tool, 1, "2026-03-01T09:00:00Z");
      let sessions = [old];
      const cli = fakeCli({ "session list --all": () => sessionList(sessions) });
      const only = (): SetupPrerequisites => ({ ...ready(), tools: ready().tools.map((t) => ({ ...t, installed: true, sign_in: "signed_in", selected: t.provider === tool })) });
      const overrides = { setupPrerequisites: vi.fn(async () => only()), setupStatus: vi.fn(async (): Promise<SetupState> => ({ phase: "idle", message: "" })) };
      const first = setup("welcome", overrides, cli);
      await heading(SCREEN1);
      await waitFor(() => expect(screen.getByRole("checkbox", { name: `Use with ${other === "muse" ? "Muse Code" : other === "codex" ? "Codex" : "Claude Code"}` })).toBeTruthy());
      for (const box of screen.getAllByRole("checkbox", { name: /^Use with / })) {
        if ((box.getAttribute("aria-checked") === "true") !== (box.getAttribute("aria-label") === `Use with ${name}`)) fireEvent.click(box);
      }
      first.emit({ phase: "running", message: "" });
      first.emit({ phase: "complete", message: "Verified", mode: "standalone" });
      await heading("Catalyst is activated");
      const waiting = await screen.findByText(`Waiting for ${name}’s first action…`);
      // The waiting line sits under the agent's button, inside the Next step card.
      expect(screen.getByRole("region", { name: "See your first action" }).contains(waiting)).toBe(true);
      const poll = () => act(async () => { vi.advanceTimersByTime(FIRST_ACTION_POLL_MS); });
      // Another agent's new session says nothing about this one.
      sessions = [session(other, 2, new Date(Date.now() + 1000).toISOString()), old];
      await poll();
      expect(screen.queryByText(/^We can see/)).toBeNull();
      await act(async () => { vi.advanceTimersByTime(FIRST_ACTION_WAIT_MS); });
      expect(screen.getByText(`Nothing yet. Send a message in ${name}, or open the Workspace.`)).toBeTruthy();
      expect(screen.getByRole("button", { name: "Open Workspace" })).toBeTruthy();
      // A new session, or the older one with a new action.
      sessions = [session(tool, 3, new Date(Date.now() + 1000).toISOString()), old];
      await poll();
      expect(await screen.findByText(`We can see ${name}.`)).toBeTruthy();
    });

  it("counts an older chat's new action, also after the app is opened again on this screen", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    onTestFinished(() => { vi.useRealTimers(); });
    let sessions = [session("claude-code", 1, "2026-03-01T09:00:00Z")];
    const cli = fakeCli({ "session list --all": () => sessionList(sessions) });
    const complete: SetupState = { phase: "complete", message: "Verified", mode: "standalone" };
    const first = setup("welcome", { setupPrerequisites: vi.fn(async () => ready()) }, cli);
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
    first.emit(complete);
    await screen.findByText("Waiting for Claude Code’s first action…");
    const finished = Date.now();
    first.unmount();
    vi.setSystemTime(finished + 3_600_000);
    const again = () => setup("welcome", { setupPrerequisites: vi.fn(async () => ready()), setupStatus: vi.fn(async () => complete) }, cli);
    const second = again();
    await screen.findByText("Waiting for Claude Code’s first action…");
    await act(async () => { vi.advanceTimersByTime(FIRST_ACTION_POLL_MS); });
    expect(screen.queryByText(/^We can see/)).toBeNull();
    second.unmount();
    // It acted while the app was closed, after setup.
    sessions = [session("claude-code", 1, new Date(finished + 60_000).toISOString())];
    again();
    expect(await screen.findByText("We can see Claude Code.")).toBeTruthy();
  });

  it("after a minute without a first action, says what to do, with the Workspace a button away", async () => {
    vi.useFakeTimers({ shouldAdvanceTime: true });
    try {
      const cli = fakeCli({ scan: { lines: [] }, "session list --all": sessionList([]) });
      const { emit, onFinish } = setup("welcome", { setupPrerequisites: vi.fn(async () => ready()) }, cli);
      await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
      emit({ phase: "complete", message: "Verified", mode: "standalone" });
      await heading("Catalyst is activated");
      expect(FIRST_ACTION_WAIT_MS).toBe(60_000);
      await act(async () => { vi.advanceTimersByTime(FIRST_ACTION_WAIT_MS); });
      const late = await screen.findByText("Nothing yet. Send a message in Claude Code, or open the Workspace.");
      const next = screen.getByRole("region", { name: "See your first action" });
      expect(next.contains(late)).toBe(true);
      fireEvent.click(within(next).getByRole("button", { name: "Open Workspace" }));
      expect(onFinish).toHaveBeenCalledExactlyOnceWith("sessions", "standalone");
    } finally {
      vi.useRealTimers();
    }
  });

  it("stays on Catalyst is on until the developer moves on, starts no Security Check, and Go to Overview finishes", async () => {
    const cli = fakeCli({ scan: { lines: [] } });
    cli.hold("scan");
    const { emit, onFinish } = setup("welcome", { setupPrerequisites: vi.fn(async () => ready()) }, cli);
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
    emit({ phase: "complete", message: "Verified", mode: "standalone" });
    await heading("Catalyst is activated");
    expect(screen.getAllByText("(done)")).toHaveLength(3);
    expect(screen.getByText("It warns about risky actions and asks you when a decision is needed.")).toBeTruthy();
    expect(screen.queryByText(/You’re protected|Your agents are protected/)).toBeNull();
    const next = screen.getByRole("region", { name: "See your first action" });
    expect(within(next).getByText("Next step")).toBeTruthy();
    expect(within(next).getByText("Read the README and tell me how to run the tests.")).toBeTruthy();
    const running = screen.getByRole("region", { name: "What’s running" });
    expect(within(running).getByText("Checks are on for Claude Code and Codex.")).toBeTruthy();
    expect(within(running).queryByText("Security Check")).toBeNull();
    // No tick beside the title.
    expect(screen.getByRole("heading", { level: 1, name: "Catalyst is activated" }).parentElement?.querySelector("svg")).toBeNull();
    // Nothing moves on by itself: no jump to the check, no tour, no later setup page.
    await act(async () => { await new Promise((r) => setTimeout(r, 50)); });
    expect(onFinish).not.toHaveBeenCalled();
    expect(within(footer()).getAllByRole("button").map((b) => b.textContent)).toEqual(["Go to Overview"]);
    expect(cli.argsOf().filter((a) => a.startsWith("scan"))).toEqual([]);
    fireEvent.click(button("Go to Overview"));
    expect(onFinish).toHaveBeenCalledExactlyOnceWith(undefined, "standalone");
    expect(readOnboardingProgress()?.complete).toBe(true);
  });
  it("opens the agent in the Workspace, with it chosen and the first prompt written, never in Terminal", async () => {
    const launch = vi.fn(async () => null);
    const { emit, onFinish } = setup("welcome", { setupPrerequisites: vi.fn(async () => ready()),
      bundledSessions: { launch, status: vi.fn(), restart: vi.fn(), cancel: vi.fn() } } as Partial<Platform>);
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
    emit({ phase: "complete", message: "Verified", mode: "standalone" });
    await heading("Catalyst is activated");
    fireEvent.click(screen.getByRole("button", { name: "Open Claude Code" }));
    expect(onFinish).toHaveBeenCalledExactlyOnceWith("sessions", "standalone");
    expect(takeStartRequest()).toEqual({ provider: "claude-code", text: "Read the README and tell me how to run the tests." });
    expect(launch).not.toHaveBeenCalled();
  });
  it("opens the agent itself on a build whose Workspace can't run live chats, so the first chat is never a dead end", async () => {
    const launch = vi.fn(async () => null);
    const chooseFolder = vi.fn(async () => "/work/app");
    const workspaceAgentSupport = vi.fn(async (provider: string) => ({ provider, installed: true, version: "2.1.353", source: "external-verified", ok: false, missing: "trial" }));
    const { emit, onFinish } = setup("welcome", { setupPrerequisites: vi.fn(async () => ready()), workspaceAgentSupport, chooseFolder,
      bundledSessions: { launch, status: vi.fn(), restart: vi.fn(), cancel: vi.fn() } } as Partial<Platform>);
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
    emit({ phase: "complete", message: "Verified", mode: "standalone" });
    await heading("Catalyst is activated");
    fireEvent.click(await screen.findByRole("button", { name: "Open Claude Code" }));
    await waitFor(() => expect(launch).toHaveBeenCalledWith("claude-code", "/work/app"));
    expect(screen.queryByRole("region", { name: /can’t run in the Workspace yet/ })).toBeNull();
    expect(onFinish).not.toHaveBeenCalled();
  });
  it("checks the agent before Open: one the Workspace can't run says so on the spot and offers one that can", async () => {
    const workspaceAgentSupport = vi.fn(async (provider: string) => provider === "claude-code"
      ? { provider, installed: true, version: "2.1.353", source: "external-verified", ok: false, missing: "streaming JSON input" }
      : { provider, installed: true, version: "0.172.0", source: "bundled", ok: provider === "codex", missing: provider === "codex" ? null : "source" });
    const { emit, onFinish } = setup("welcome", { setupPrerequisites: vi.fn(async () => ready()), workspaceAgentSupport } as Partial<Platform>);
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
    emit({ phase: "complete", message: "Verified", mode: "standalone" });
    await heading("Catalyst is activated");
    const card = await screen.findByRole("region", { name: "Claude Code 2.1.353 can’t run in the Workspace yet" });
    expect(screen.queryByRole("button", { name: "Open Claude Code" })).toBeNull();
    expect(onFinish).not.toHaveBeenCalled();
    fireEvent.click(within(card).getByRole("button", { name: "Use Codex" }));
    expect(onFinish).toHaveBeenCalledExactlyOnceWith("sessions", "standalone");
    expect(takeStartRequest()).toEqual({ provider: "codex", text: "Read the README and tell me how to run the tests." });
  });
  it("asks in the app before the password prompt: Continue brings it up, Not now ends setup, Why? explains", async () => {
    const answerAdminAccess = vi.fn(async () => undefined);
    const { emit } = setup("done", { setupPrerequisites: vi.fn(async () => ready()), answerAdminAccess } as Partial<Platform>);
    await waitFor(() => expect(button("Continue").disabled).toBe(false));
    emit({ phase: "running", message: "Installing protection", progress: { done: 5, total: 7, label: "Installing protection" }, awaiting_admin: "hooks" });
    const dialog = await screen.findByRole("dialog", { name: "Allow administrator access" });
    expect(dialog.textContent).toContain("macOS asks for your password when you choose Continue.");
    expect(dialog.textContent).toContain("Later updates to these checks install by themselves.");
    fireEvent.click(within(dialog).getByRole("button", { name: "Why does Catalyst need administrator access?" }));
    const why = await screen.findByRole("dialog", { name: "Why does Catalyst need administrator access?" });
    expect(why.textContent).toContain("so an agent can’t switch them off");
    expect(why.textContent).toContain("Catalyst never sees or keeps it.");
    fireEvent.click(within(why).getByRole("button", { name: "Done" }));
    await waitFor(() => expect(screen.queryByRole("dialog", { name: "Why does Catalyst need administrator access?" })).toBeNull());
    expect(answerAdminAccess).not.toHaveBeenCalled();
    fireEvent.click(within(screen.getByRole("dialog", { name: "Allow administrator access" })).getByRole("button", { name: "Continue" }));
    expect(answerAdminAccess).toHaveBeenCalledExactlyOnceWith(true);
    emit({ phase: "running", message: "Installing protection", progress: { done: 5, total: 7, label: "Installing protection" } });
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    emit({ phase: "running", message: "Installing protection", progress: { done: 5, total: 7, label: "Installing protection" }, awaiting_admin: "hooks" });
    fireEvent.click(within(await screen.findByRole("dialog", { name: "Allow administrator access" })).getByRole("button", { name: "Not now" }));
    expect(answerAdminAccess).toHaveBeenLastCalledWith(false);
  });
  it("shows the local checks' download with its size and speed, then the stages, and the steps that ran only after a failure", async () => {
    const { emit } = setup("done", { setupPrerequisites: vi.fn(async () => ready()) });
    await waitFor(() => expect(button("Continue").disabled).toBe(false));
    const step = (name: string, status: string) => ({ schema_version: 1, event: "step", name, status });
    emit({ phase: "running", message: "Applying setup choices…", events: [step("hooks", "done"), step("lms", "running")], jev: { received: 100000000, total: 1270000000 }, progress: { done: 3, total: 8, label: "Preparing Claude Code" } });
    await heading("Preparing local checks");
    expect(screen.getByText("Catalyst downloads a small AI model that checks actions on your Mac. It runs locally.")).toBeTruthy();
    expect(screen.getByText("Downloading local checks")).toBeTruthy();
    expect(screen.getByText("100 MB of 1,270 MB")).toBeTruthy();
    expect(screen.getByRole("progressbar", { name: "Downloading local checks" })).toBeTruthy();
    const stages = screen.getByRole("list", { name: "Setup stages" });
    expect(within(stages).getAllByRole("listitem").map((li) => li.textContent)).toEqual(["Preparing local checks", "Connecting agents"]);
    expect(screen.getByText("Catalyst will tell you before it asks for your password.")).toBeTruthy();
    expect(screen.queryByRole("list", { name: "Progress" })).toBeNull();
    // Cancel setup is the one way out while it runs.
    expect(within(footer()).getAllByRole<HTMLButtonElement>("button").map((b) => b.textContent)).toEqual(["Cancel setup"]);
    await act(async () => { await new Promise((r) => setTimeout(r, 600)); });
    emit({ phase: "running", message: "Applying setup choices…", jev: { received: 300000000, total: 1270000000 }, progress: { done: 3, total: 8, label: "Preparing Claude Code" } });
    expect(await screen.findByText(/^About \d+(s| min) left$/)).toBeTruthy();
    expect(screen.getByText(/^\d+ MB\/s$/)).toBeTruthy();
    emit({ phase: "running", message: "Applying setup choices…", progress: { done: 5, total: 8, label: "Installing protection" } });
    await heading("Turning on Catalyst");
    expect(screen.getByText("Catalyst is connecting Claude Code and Codex.")).toBeTruthy();
    // An older build's stage name reads in today's words.
    expect(screen.getByText("Turning on checks")).toBeTruthy();
    expect(within(screen.getByRole("list", { name: "Setup stages" })).getByText("Connecting agents").closest("li")?.getAttribute("aria-current")).toBe("step");
    expect(screen.getByText("Stay here while Catalyst finishes.")).toBeTruthy();
    emit({ phase: "rolled_back", message: "Restored", error: "boom", events: [step("hooks", "done"), step("lms", "failed")] });
    await heading("Setup couldn’t finish");
    fireEvent.click(await screen.findByRole("button", { name: "Show what setup did" }));
    expect(screen.getByRole("list", { name: "Progress" })).toBeTruthy();
  });

  it("goes back to Choose your agents when Cancel setup stops a run", async () => {
    const cancelSetup = vi.fn<Platform["cancelSetup"]>(async () => ({ phase: "rolled_back", message: "Restored." }));
    const { emit } = setup("done", { setupPrerequisites: vi.fn(async () => ready()), cancelSetup });
    await waitFor(() => expect(button("Continue").disabled).toBe(false));
    emit({ phase: "running", message: "", progress: { done: 1, total: 8, label: "Installing OpenBox" } });
    fireEvent.click(await screen.findByRole("button", { name: "Cancel setup" }));
    await heading(SCREEN1);
    expect(cancelSetup).toHaveBeenCalledOnce();
  });

  it("names an agent that isn't installed, with its tick as the row's only control, instead of leaving it out", async () => {
    const setupPrerequisites = vi.fn(async () => ready());
    setup("admin", { setupPrerequisites });
    expect(await screen.findByText("Muse Code")).toBeTruthy();
    const row = screen.getByText("Not installed on this Mac").closest('[data-slot="setting-row"]') as HTMLElement;
    expect(within(row).getByRole("checkbox", { name: "Use with Muse Code" }).getAttribute("aria-checked")).toBe("false");
    expect(within(row).queryByRole("button", { name: /Check again|Download/ })).toBeNull();
    // Ticking it says what is still missing, and Turn on Catalyst waits.
    fireEvent.click(within(row).getByRole("checkbox", { name: "Use with Muse Code" }));
    await waitFor(() => expect(reason()).toBe("Finish connecting Muse Code, or deselect it."));
    expect(button("Turn on Catalyst").disabled).toBe(true);
  });
  it.each([
    ["engine_signature", "This copy of Catalyst can’t finish setup", "The administrator step made no changes on your Mac."],
    ["cancelled", "The password prompt was closed", "The administrator step made no changes on your Mac."],
    ["not_admin", "This account can’t approve the install", "The administrator step made no changes on your Mac."],
    ["apply_failed", "Catalyst’s checks couldn’t be installed", "Some changes may already be in place. Try again to finish."],
  ] as const)("words a %s administrator step in plain language and keeps the raw text behind details", async (kind, title, changed) => {
    const detail = "0:979: execution error: error: install_engine: refusing the engine (1)";
    const finishOnboarding = vi.fn<Platform["finishOnboarding"]>()
      .mockResolvedValueOnce({ phase: "rolled_back", message: "Restored", admin_failure: { ok: false, prompted: kind !== "engine_signature", kind, detail, may_have_applied: kind === "apply_failed" } })
      .mockResolvedValueOnce({ phase: "complete", message: "Done" });
    setup("done", { setupPrerequisites: vi.fn(async () => ready()), finishOnboarding });
    await waitFor(() => expect(button("Continue").disabled).toBe(false));
    fireEvent.click(button("Continue"));
    expect(await screen.findByText(title)).toBeTruthy();
    expect(screen.getByText(changed)).toBeTruthy();
    expect(screen.queryByText(detail)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Show technical details" }));
    expect(screen.getByText(detail)).toBeTruthy();
    // A closed prompt is Permission declined, tried again through Allow background checks; any other failure is tried again directly.
    if (kind === "cancelled") {
      await heading("Permission declined");
      fireEvent.click(button("Ask for approval again"));
      await heading(APPROVAL);
      fireEvent.click(button("Continue"));
    } else {
      await heading("Setup couldn’t finish");
      await waitFor(() => expect(button("Try again").disabled).toBe(false));
      fireEvent.click(button("Try again"));
    }
    await waitFor(() => expect(finishOnboarding).toHaveBeenCalledTimes(2));
  });

  it("words the administrator step for Windows: its prompt, this PC, and a declined prompt as cancelled", async () => {
    const withMuse = (): SetupPrerequisites => ({ ...ready(), tools: ready().tools.map((t) => t.provider === "muse" ? { ...t, installed: true, sign_in: "signed_in" as const } : t) });
    const { emit } = setup("admin", { strings: windowsStrings, setupPrerequisites: vi.fn(async () => withMuse()) });
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
    fireEvent.click(button("Turn on Catalyst"));
    await heading(APPROVAL);
    expect(screen.getByText("Windows will ask you for administrator approval.")).toBeTruthy();
    const noMacWording = () => expect(document.body.textContent).not.toMatch(/macOS|\bMac\b|\/Library|password once/);
    noMacWording();

    const turningOn = ["Choose agents (done)", "Allow checks (done)", "Turn on (current)"];
    emit({ phase: "running", message: "", progress: { done: 1, total: 8, label: "Checking prerequisites" } });
    await heading("Preparing local checks");
    expect(progress()).toEqual(turningOn);
    emit({ phase: "running", message: "", progress: { done: 5, total: 8, label: "Installing protection" } });
    expect(await screen.findByText(windowsStrings.adminStep.waiting)).toBeTruthy();
    await heading("Turning on Catalyst");
    expect(progress()).toEqual(turningOn);
    noMacWording();

    const detail = "the administrator step was declined, so OpenBox's hooks were not installed for claude-code. Nothing was changed; anything installed before keeps working. Run the same command again to retry";
    emit({ phase: "rolled_back", message: "Restored", admin_failure: { ok: false, prompted: true, kind: "cancelled", detail, may_have_applied: false } });
    await heading("Permission declined");
    expect(progress()).toEqual(["Choose agents (done)", "Allow checks (current)", "Turn on"]);
    const title = await screen.findByText("The administrator prompt was closed");
    expect(title.closest(".bg-secondary")).toBeTruthy();
    expect(title.closest(".bg-tint-warning")).toBeNull();
    expect(screen.getByText(windowsStrings.adminStep.cancelledBody)).toBeTruthy();
    expect(screen.getByText("The administrator step made no changes on your PC.")).toBeTruthy();
    expect(screen.queryByText("The administrator step couldn't start")).toBeNull();
    noMacWording();
  });

  it.each([
    ["not_admin", windowsStrings.adminStep.notAdmin],
    ["engine_signature", windowsStrings.adminStep.engineSignature],
    ["apply_failed", windowsStrings.adminStep.applyFailed],
  ] as const)("words a %s administrator step for Windows without macOS text", async (kind, body) => {
    const { emit } = setup("done", { strings: windowsStrings, setupPrerequisites: vi.fn(async () => ready()) });
    await waitFor(() => expect(button("Continue").disabled).toBe(false));
    emit({ phase: "rolled_back", message: "Restored", admin_failure: { ok: false, prompted: true, kind, detail: "raw", may_have_applied: false } });
    expect(await screen.findByText(body)).toBeTruthy();
    expect(document.body.textContent).not.toMatch(/macOS|\bMac\b|\/Library/);
  });

  it("keeps the macOS administrator step's words", async () => {
    const { emit } = setup("admin", { setupPrerequisites: vi.fn(async () => ready()) });
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
    fireEvent.click(button("Turn on Catalyst"));
    await heading(APPROVAL);
    expect(screen.getByText("macOS will ask you for administrator approval.")).toBeTruthy();
    emit({ phase: "running", message: "", progress: { done: 5, total: 8, label: "Installing protection" } });
    expect(await screen.findByText("Enter an administrator’s name and password in the macOS prompt.")).toBeTruthy();
    emit({ phase: "rolled_back", message: "Restored", admin_failure: { ok: false, prompted: true, kind: "cancelled", detail: "(-128)", may_have_applied: false } });
    expect(await screen.findByText("The password prompt was closed")).toBeTruthy();
    expect(screen.getByText(macosStrings.adminStep.cancelledBody)).toBeTruthy();
    expect(screen.getByText("The administrator step made no changes on your Mac.")).toBeTruthy();
  });

  it("words an administrator step that failed inside setup instead of showing osascript's text", async () => {
    const detail = "0:979: execution error: error: install_engine: refusing the engine: /Library/Application Support/OpenBox/bin/.openbox.tmp is not signed with the hardened runtime (codesign -o runtime) (1)";
    setup("done", { setupPrerequisites: vi.fn(async () => ready()), finishOnboarding: vi.fn(async (): Promise<SetupState> => ({ phase: "rolled_back", message: "Restored", error: `Setup couldn’t finish turning on Catalyst’s checks: ${detail}` })) });
    await waitFor(() => expect(button("Continue").disabled).toBe(false));
    fireEvent.click(button("Continue"));
    expect(await screen.findByText("This copy of Catalyst can’t finish setup")).toBeTruthy();
    expect(screen.queryByText(new RegExp("execution error"))).toBeNull();
  });

  it("abandons drafts without saving or installing and starts again on Choose agents", async () => {
    const first = setup("agents");
    await chooseAgentAndModel();
    first.unmount();
    expect(first.platform.finishOnboarding).not.toHaveBeenCalled();
    expect(first.cli.calls).toEqual([]);
    expect(window.localStorage.length).toBe(0);
    setup();
    expect(await heading(SCREEN1)).toBeTruthy();
  });

  it("keeps Turn on Catalyst off for a signed-out agent, says why, and looks again when the window comes back, without lms login", async () => {
    let signedIn = false;
    const { cli, platform } = setup("agents", { setupPrerequisites: vi.fn(async () => ({ ...ready(), tools: ready().tools.map((t) => t.provider === "claude-code" ? { ...t, sign_in: signedIn ? "signed_in" : "signed_out" } : t) })) });
    expect(await screen.findByText("Sign in to Claude Code, then come back here")).toBeTruthy();
    expect(screen.queryByRole("button", { name: /Sign in to/ })).toBeNull();
    // No way round it: the button stays off with the missing step beside it.
    await waitFor(() => expect(reason()).toBe("Finish connecting Claude Code, or deselect it."));
    expect(button("Turn on Catalyst").disabled).toBe(true);
    fireEvent.click(button("Turn on Catalyst"));
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
    signedIn = true;
    act(() => { window.dispatchEvent(new Event("focus")); });
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
    expect(platform.setupPrerequisites).toHaveBeenCalledTimes(2);
    expect(cli.calls).toEqual([]);
  });
  it("blocks an unknown sign-in state and an unavailable selected agent", async () => {
    const { platform } = setup("agents", { setupPrerequisites: vi.fn(async () => ({ ...ready(), tools: [{ ...ready().tools[0]!, sign_in: undefined }] })) });
    // Preselected, it says what to do rather than what is wrong.
    expect(await screen.findByText("Sign in to Claude Code, then come back here")).toBeTruthy();
    await waitFor(() => expect(reason()).toBe("Finish connecting Claude Code, or deselect it."));
    expect(button("Turn on Catalyst").disabled).toBe(true);
    fireEvent.click(button("Turn on Catalyst"));
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
  });
  it("keeps a draft model choice invalid when a recheck removes it", async () => {
    let available = true;
    setup("settings", { setupPrerequisites: vi.fn(async () => ({ ...ready(), checker_options: available ? prerequisites.checker_options : [] })) });
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
    available = false;
    act(() => { window.dispatchEvent(new Event("focus")); });
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(true));
    expect(screen.getByRole("combobox", { name: "Default model" }).textContent).toBe("Tick an agent to see its models");
  });

  it("asks for the organization only on a reconnect in organization mode, and installs nothing before Turn on Catalyst", async () => {
    const { platform, cli } = setup("agents", { setupPrerequisites: vi.fn(async () => ready()) }, fakeCli({}), { initialMode: "org" });
    const field = await screen.findByLabelText("Organization ID");
    await waitFor(() => expect(reason()).toBe("Enter your organization ID."));
    expect(button("Turn on Catalyst").disabled).toBe(true);
    fireEvent.change(field, { target: { value: " acme " } });
    expect(cli.calls).toEqual([]);
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
    await turnOnAndContinue();
    await waitFor(() => expect(platform.finishOnboarding).toHaveBeenCalledWith(expect.objectContaining({ mode: "org", organization: { backend_url: "https://api.openbox.ai", core_url: "https://core.openbox.ai", organization: "acme" } })));
  });
  it("validates self-hosted addresses on a reopened organization setup", async () => {
    setup("agents", { setupPrerequisites: vi.fn(async () => ready()) }, fakeCli({}), { initialMode: "org" });
    fireEvent.click(await screen.findByRole("checkbox", { name: "Self-hosted" }));
    expect(screen.getByText("Your administrator has these.")).toBeTruthy();
    fireEvent.change(screen.getByLabelText("Dashboard address"), { target: { value: "http://example.test" } });
    fireEvent.change(screen.getByLabelText("Policy server address"), { target: { value: "https://core.example.test" } });
    await waitFor(() => expect(reason()).toBe("Enter your organization ID."));
    expect(button("Turn on Catalyst").disabled).toBe(true);
    fireEvent.change(screen.getByLabelText("Dashboard address"), { target: { value: "https://example.test" } });
    await waitFor(() => expect(button("Turn on Catalyst").disabled).toBe(false));
    expect(screen.queryByLabelText("Control plane URL")).toBeNull();
  });
  it("serializes Done and marks complete only after the native result", async () => {
    let resolve!: (state: SetupState) => void;
    const finishOnboarding = vi.fn(() => new Promise<SetupState>((r) => { resolve = r; }));
    const { onFinish } = setup("done", { setupPrerequisites: vi.fn(async () => ready()), finishOnboarding });
    await waitFor(() => expect(button("Continue").disabled).toBe(false));
    const done = button("Continue");
    fireEvent.click(done);
    fireEvent.click(done);
    expect(await heading("Preparing local checks")).toBeTruthy();
    expect(finishOnboarding).toHaveBeenCalledTimes(1);
    expect(onFinish).not.toHaveBeenCalled();
    expect(readOnboardingProgress()).toBeNull();
    await act(async () => resolve({ phase: "complete", message: "Verified", mode: "standalone" }));
    expect(await heading("Catalyst is activated")).toBeTruthy();
    expect(onFinish).not.toHaveBeenCalled();
  });

  it("keeps failed and rolled-back installation incomplete and permits retry", async () => {
    const finishOnboarding = vi.fn<Platform["finishOnboarding"]>()
      .mockResolvedValueOnce({ phase: "rolled_back", message: "Restored", error: "Second provider failed" })
      .mockResolvedValueOnce({ phase: "complete", message: "Verified", mode: "standalone" });
    const { onFinish } = setup("done", { setupPrerequisites: vi.fn(async () => ready()), finishOnboarding });
    await waitFor(() => expect(button("Continue").disabled).toBe(false));
    fireEvent.click(button("Continue"));
    expect(await screen.findByText("Second provider failed")).toBeTruthy();
    expect(await heading("Setup couldn’t finish")).toBeTruthy();
    expect(readOnboardingProgress()).toBeNull();
    expect(onFinish).not.toHaveBeenCalled();
    expect(within(footer()).getAllByRole("button").map((b) => b.textContent)).toEqual(["Back to agents", "Try again"]);
    await waitFor(() => expect(button("Try again").disabled).toBe(false));
    fireEvent.click(button("Try again"));
    expect(await heading("Catalyst is activated")).toBeTruthy();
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
    await waitFor(() => expect(button("Try again").disabled).toBe(false));
    fireEvent.click(button("Try again"));
    expect(await screen.findByText("Sign in again to verify the model.")).toBeTruthy();
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Check again" }));
    expect(await screen.findByText("We couldn’t confirm this uses your Claude plan. It may be billed to your API account instead.")).toBeTruthy();
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
    fireEvent.click(button("Try again"));
    await waitFor(() => expect(platform.finishOnboarding).toHaveBeenCalledOnce());
  });

  it("names administrator-owned hooks a rollback left, never calls them restored, and removes them", async () => {
    const left: SetupState = {
      phase: "rolled_back",
      message: "Administrator-owned hooks for Claude Code are still installed: setup restored only your own settings. Choose Remove to take them out.",
      error: "The administrator prompt was cancelled, so this administrator step changed nothing.",
      admin_cleanup: ["claude-code"],
    };
    const removeSetupAdminHooks = vi.fn<Platform["removeSetupAdminHooks"]>(async () => ({ phase: "rolled_back", message: "Catalyst's administrator-owned hooks were removed. You can try setup again." }));
    setup("done", { setupPrerequisites: vi.fn(async () => ready()), finishOnboarding: vi.fn(async () => left), removeSetupAdminHooks });
    await waitFor(() => expect(button("Continue").disabled).toBe(false));
    fireEvent.click(button("Continue"));
    const note = await screen.findByRole("region", { name: "Checks left behind by setup" });
    expect(within(note).getByText("Catalyst’s checks for Claude Code are still installed")).toBeTruthy();
    expect(screen.queryByText(/were restored/)).toBeNull();
    fireEvent.click(within(note).getByRole("button", { name: "Remove checks" }));
    await waitFor(() => expect(removeSetupAdminHooks).toHaveBeenCalledTimes(1));
    expect(await screen.findByText("Catalyst's administrator-owned hooks were removed. You can try setup again.")).toBeTruthy();
    expect(screen.queryByRole("region", { name: "Checks left behind by setup" })).toBeNull();
  });

  it("offers only recovery when restoration remains unverified", async () => {
    const { platform, onFinish } = setup("welcome", { setupStatus: vi.fn<Platform["setupStatus"]>(async () => ({ phase: "recovery_required", message: "A settings file changed while setup was running." })) });
    expect(await heading("Setup was interrupted")).toBeTruthy();
    expect(screen.getByText("Catalyst will restore your last working settings.")).toBeTruthy();
    expect(screen.queryByText(/Check the previous installation/)).toBeNull();
    expect(screen.queryByRole("button", { name: "Turn on Catalyst" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Back" })).toBeNull();
    expect(readOnboardingProgress()).toBeNull();
    expect(screen.queryByText("Choose at least one agent.")).toBeNull();
    expect(screen.queryByText("Notifications")).toBeNull();
    fireEvent.click(button("Recover setup"));
    await heading("Setup couldn’t finish");
    expect(platform.retrySetupRecovery).toHaveBeenCalledTimes(1);
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
    expect(onFinish).not.toHaveBeenCalled();
  });

  it("reconnects to browser progress and delegates cancellation to native", async () => {
    const { platform, onFinish } = setup("welcome", { setupStatus: vi.fn<Platform["setupStatus"]>(async () => ({ phase: "awaiting_browser", message: "Sign in", browser: { url: "https://auth.example.test", code: "CODE-123" } })) });
    expect(await screen.findByText("CODE-123")).toBeTruthy();
    // The screen is about signing in, and says to come back; no internal model name.
    expect(screen.getByRole("heading", { level: 1 }).textContent).toMatch(/^Sign in to .+ in your browser$/);
    expect(screen.getByText("Come back here when you’re done.")).toBeTruthy();
    expect(document.body.textContent).not.toContain("Jev");
    fireEvent.click(button("Open browser"));
    expect(platform.openUrl).toHaveBeenCalledWith("https://auth.example.test");
    fireEvent.click(screen.getByRole("button", { name: "Cancel setup" }));
    await heading(SCREEN1);
    expect(platform.cancelSetup).toHaveBeenCalledTimes(1);
    expect(onFinish).not.toHaveBeenCalled();
  });

  it("does not report rollback when the native result channel disconnects", async () => {
    const setupStatus = vi.fn<Platform["setupStatus"]>()
      .mockResolvedValueOnce({ phase: "idle", message: "" })
      .mockRejectedValueOnce(new Error("Disconnected"));
    setup("done", { setupPrerequisites: vi.fn(async () => ready()), setupStatus, finishOnboarding: vi.fn(async () => { throw new Error("Disconnected"); }) });
    await waitFor(() => expect(button("Continue").disabled).toBe(false));
    fireEvent.click(button("Continue"));
    await heading("Setup was interrupted");
    expect(screen.queryByText(/Changes from this attempt were restored/)).toBeNull();
    expect(readOnboardingProgress()).toBeNull();
  });

  it("recovers a completed native transaction without running installation again", async () => {
    const { platform, onFinish } = setup("welcome", { setupStatus: vi.fn<Platform["setupStatus"]>(async () => ({ phase: "complete", message: "Verified", mode: "org" })) });
    expect(await heading("Catalyst is activated")).toBeTruthy();
    expect(platform.finishOnboarding).not.toHaveBeenCalled();
    expect(onFinish).not.toHaveBeenCalled();
  });

  it("finishes straight away when setup was reopened to switch who Catalyst is for", async () => {
    const { onFinish, emit } = setup("agents", { setupPrerequisites: vi.fn(async () => ready()) });
    await screen.findByRole("checkbox", { name: "Use with Claude Code" });
    emit({ phase: "complete", message: "Verified", mode: "org" });
    await waitFor(() => expect(onFinish).toHaveBeenCalledExactlyOnceWith(undefined, "org"));
  });
});
