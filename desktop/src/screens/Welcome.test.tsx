// @vitest-environment jsdom
import { fireEvent, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { STATUS, doc, fakeCli, fakePlatform, renderWith } from "../testing/harness";
import Welcome, { BetaWelcome, ModeChoice, SetupPage, SetupProgress } from "./Welcome";

describe("Welcome", () => {
  it("shows setup as its three screens, choosing agents first, and runs no scan", async () => {
    const cli = fakeCli({ status: { lines: [doc({ ...STATUS, tools: [] })] } });
    renderWith(<Welcome />, cli);
    const list = await screen.findByRole("list", { name: "Setup" });
    expect(within(list).getAllByRole("listitem").map((item) => item.textContent)).toEqual([
      "1Choose your agentsClaude Code, Codex or Muse Code, signed in. Review what Catalyst will install. Administrator approval comes when installation starts.",
      "2Allow background checksCatalyst prepares its local checks and connects to each agent, with administrator approval once.",
      "3Catalyst is onStart a chat in your agent and watch Catalyst check what it does.",
    ]);
    expect(screen.queryByRole("radio")).toBeNull();
    expect(cli.argsOf()).not.toContain("scan");
  });

  it("does not depend on an installed CLI or trigger status maintenance", async () => {
    const cli = fakeCli({});
    renderWith(<Welcome />, cli);
    expect(await screen.findByText("Choose your agents")).toBeTruthy();
    expect(cli.calls).toEqual([]);
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("keeps installer actions out of setup pages", () => {
    const cli = fakeCli({});
    const platform = fakePlatform(cli);
    renderWith(<SetupPage title="Welcome" actions={<button>Continue</button>}>Prerequisites</SetupPage>, cli, platform);
    expect(platform.installStatus).not.toHaveBeenCalled();
    expect(platform.onInstallStatus).not.toHaveBeenCalled();
    expect(platform.useBundledCli).not.toHaveBeenCalled();
  });
});

describe("ModeChoice", () => {
  it("asks Just Me or My Organization as one switch, saying what the chosen one means", async () => {
    const onMode = vi.fn();
    renderWith(<ModeChoice mode="standalone" onMode={onMode} />, fakeCli({}));
    const group = await screen.findByRole("radiogroup", { name: "Who Catalyst is for" });
    const personal = within(group).getByRole("radio", { name: "Just me" });
    const org = within(group).getByRole("radio", { name: "My organization" });
    expect(personal.getAttribute("aria-checked")).toBe("true");
    expect(screen.getByText("Your history stays on this Mac. Catalyst uses your own AI plan to understand your prompts.")).toBeTruthy();
    fireEvent.click(org);
    expect(onMode).toHaveBeenCalledWith("org");
  });
});

describe("BetaWelcome", () => {
  it("says what to expect from the private beta, and where feedback goes only when it can be sent", () => {
    const { rerender } = renderWith(<BetaWelcome feedback={false} />, fakeCli({}));
    expect(screen.getByText("We ship often")).toBeTruthy();
    expect(screen.getByText("Expect rough edges")).toBeTruthy();
    expect(screen.getByText("You shape it")).toBeTruthy();
    expect(screen.queryByText(/Send feedback/)).toBeNull();
    rerender(<BetaWelcome feedback />);
    expect(screen.getByText(/Help › Send feedback…/)).toBeTruthy();
  });
});

describe("SetupPage", () => {
  it("puts the wordmark and title on top, and Back with its secondary link left of the primary in the footer", () => {
    renderWith(
      <SetupPage title="Choose your agents" stage={1} onBack={() => undefined} secondary={<button type="button">Restore a backup</button>} actions={<button type="button">Turn on Catalyst</button>}>
        <p>Body</p>
      </SetupPage>,
      fakeCli({}),
    );
    expect(screen.getByRole("img", { name: "Catalyst" })).toBeTruthy();
    expect(screen.getByRole("heading", { level: 1, name: "Choose your agents" })).toBeTruthy();
    const footer = screen.getByRole("contentinfo");
    expect(within(footer).getAllByRole("button").map((b) => b.textContent)).toEqual(["Back", "Restore a backup", "Turn on Catalyst"]);
  });

  it("shows the step done, the current step and the step still to come", () => {
    renderWith(<SetupPage title="Choose your agents" stage={1} actions={<button type="button">Turn on Catalyst</button>}>body</SetupPage>, fakeCli({}));
    const stepper = screen.getByRole("list", { name: "Setup progress" });
    const steps = within(stepper).getAllByRole("listitem").filter((li) => li.textContent);
    expect(steps.map((li) => li.textContent)).toEqual(["Choose agents(done)", "2Allow checks", "3Turn on"]);
    expect(steps.map((li) => li.getAttribute("aria-current"))).toEqual([null, "step", null]);
  });

  it("marks every step done once Catalyst is on", () => {
    renderWith(<SetupPage title="Catalyst is on" stage={3} actions={<button type="button">Go to Overview</button>}>body</SetupPage>, fakeCli({}));
    expect(screen.getAllByText("(done)")).toHaveLength(3);
  });

  it("names the left button for what it does", () => {
    renderWith(<SetupPage title="Allow background checks?" onBack={() => undefined} backLabel="Decline" actions={<button type="button">Continue</button>}>body</SetupPage>, fakeCli({}));
    expect(within(screen.getByRole("contentinfo")).getAllByRole("button").map((b) => b.textContent)).toEqual(["Decline", "Continue"]);
  });

  it("shows a progress card's percentage, or what replaces it", () => {
    renderWith(<SetupProgress label="Installing Catalyst" value={0.4} />, fakeCli({}));
    expect(screen.getByText("Installing Catalyst")).toBeTruthy();
    expect(screen.getByText("40%")).toBeTruthy();
    renderWith(<SetupProgress label="Downloading Jev" value={0.5} trailing="About 15s left" action={<strong>42 MB/s</strong>}>636 MB of 1,270 MB</SetupProgress>, fakeCli({}));
    expect(screen.getByText("About 15s left")).toBeTruthy();
    expect(screen.getByText("636 MB of 1,270 MB")).toBeTruthy();
    expect(screen.getByText("42 MB/s")).toBeTruthy();
    expect(screen.queryByText("50%")).toBeNull();
  });

  it("keeps the title bar to the stepper, with the small wordmark over the title", () => {
    renderWith(<SetupPage title="Choose your agents" stage={1} actions={<button type="button">Done</button>}>body</SetupPage>, fakeCli({}));
    const header = document.querySelector("header")!;
    expect(within(header).queryByRole("img", { name: "Catalyst" })).toBeNull();
    expect(within(header).getByRole("list", { name: "Setup progress" })).toBeTruthy();
    expect(document.querySelector('[data-slot="setup-wordmark"]')?.querySelector('[aria-label="Catalyst"]')).toBeTruthy();
  });

  it("shows the large wordmark, the private beta badge and a centred title on a hero screen, and no small wordmark", () => {
    renderWith(<SetupPage hero title="Welcome to the private beta" actions={<button type="button">Done</button>}>body</SetupPage>, fakeCli({}));
    expect(screen.getByText("PRIVATE BETA")).toBeTruthy();
    const title = screen.getByRole("heading", { level: 1, name: "Welcome to the private beta" });
    expect(title.className).toContain("text-center");
    expect(title.parentElement!.className).toContain("justify-center");
    expect(screen.getAllByRole("img", { name: "Catalyst" })).toHaveLength(1);
    expect(document.querySelector('[data-slot="setup-wordmark"]')).toBeNull();
    // Its one way on is centred, not at the trailing edge.
    expect(screen.getByRole("button", { name: "Done" }).parentElement!.className).toContain("mx-auto");
  });

  it("shows no stepper and no Back where setup has none", () => {
    renderWith(<SetupPage title="Welcome to Catalyst" actions={<button type="button">Done</button>}>body</SetupPage>, fakeCli({}));
    expect(screen.queryByRole("list", { name: "Setup progress" })).toBeNull();
    expect(screen.queryByRole("button", { name: "Back" })).toBeNull();
  });
});
