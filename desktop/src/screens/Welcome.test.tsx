// @vitest-environment jsdom
import { fireEvent, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { STATUS, doc, fakeCli, fakePlatform, renderWith } from "../testing/harness";
import Welcome, { BetaWelcome, ModeChoice, SetupPage, SetupProgress } from "./Welcome";

describe("Welcome", () => {
  it("shows setup as four milestones, agent selection first, and runs no scan", async () => {
    const cli = fakeCli({ status: { lines: [doc({ ...STATUS, tools: [] })] } });
    renderWith(<Welcome />, cli);
    const list = await screen.findByRole("list", { name: "Setup" });
    expect(within(list).getAllByRole("listitem").map((item) => item.textContent)).toEqual([
      "1Choose your agentsReview what OpenBox will install. Administrator approval comes when installation starts.",
      "2Connect your agentsClaude Code, Codex or Muse Code, whichever you use.",
      "3Turn on protection and run a first scanSee what your agents did recently, and what needs a rule.",
      "4Vault and MultiplayerOptional: keep secrets out of reach, and see parallel sessions side by side.",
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
    const group = await screen.findByRole("radiogroup", { name: "Who OpenBox is for" });
    const personal = within(group).getByRole("radio", { name: "Just Me" });
    const org = within(group).getByRole("radio", { name: "My Organization" });
    expect(personal.getAttribute("aria-checked")).toBe("true");
    expect(screen.getByText("Rules and records stay on this Mac.")).toBeTruthy();
    fireEvent.click(org);
    expect(onMode).toHaveBeenCalledWith("org");
  });
});

describe("BetaWelcome", () => {
  it("says what to expect from the private beta, and where feedback goes only when it can be sent", () => {
    const { rerender } = renderWith(<BetaWelcome feedback={false} />, fakeCli({}));
    expect(screen.getByText("PRIVATE BETA")).toBeTruthy();
    expect(screen.getByText("We ship often")).toBeTruthy();
    expect(screen.getByText("Expect rough edges")).toBeTruthy();
    expect(screen.getByText("You shape it")).toBeTruthy();
    expect(screen.queryByText(/Send Feedback/)).toBeNull();
    rerender(<BetaWelcome feedback />);
    expect(screen.getByText(/Help › Send Feedback/)).toBeTruthy();
  });
});

describe("SetupPage", () => {
  it("puts the app icon and title on top, and only Back and the primary in the footer, either side of the step", () => {
    renderWith(
      <SetupPage title="Help improve OpenBox" step={[3, 3]} onBack={() => undefined} actions={<button type="button">Continue</button>}>
        <p>Body</p>
      </SetupPage>,
      fakeCli({}),
    );
    expect(screen.getByRole("heading", { level: 1, name: "Help improve OpenBox" })).toBeTruthy();
    const footer = screen.getByRole("contentinfo");
    expect(within(footer).getAllByRole("button").map((b) => b.textContent)).toEqual(["Back", "Continue"]);
    expect(within(footer).getByText("Step 3 of 3")).toBeTruthy();
  });

  it("names the left button Cancel while the step runs something", () => {
    renderWith(<SetupPage title="Choose your agents" onBack={() => undefined} backLabel="Cancel" actions={<button type="button">Waiting</button>}>body</SetupPage>, fakeCli({}));
    expect(within(screen.getByRole("contentinfo")).getAllByRole("button").map((b) => b.textContent)).toEqual(["Cancel", "Waiting"]);
  });

  it("shows a progress card's percentage, or its stage count in place of one", () => {
    renderWith(<SetupProgress label="Installing OpenBox" value={0.4} />, fakeCli({}));
    expect(screen.getByText("Installing OpenBox")).toBeTruthy();
    expect(screen.getByText("40%")).toBeTruthy();
    renderWith(<SetupProgress label="Checking what they can do" value={0.75} trailing="Step 2 of 2" />, fakeCli({}));
    expect(screen.getByText("Step 2 of 2")).toBeTruthy();
    expect(screen.queryByText("75%")).toBeNull();
  });

  it("shows no step and no Back on the closing page", () => {
    renderWith(<SetupPage title="Protection is set up" actions={<button type="button">Done</button>}>body</SetupPage>, fakeCli({}));
    expect(screen.queryByText(/Step \d of/)).toBeNull();
    expect(screen.queryByRole("button", { name: "Back" })).toBeNull();
  });
});
