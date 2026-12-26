// @vitest-environment jsdom
import { cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { Platform } from "../platform/types";
import { fakeCli, fakePlatform, renderWith } from "../testing/harness";
import { openFailureOf, useOpenAgent } from "./open-agent";

function Harness({ provider = "claude-code" }: { provider?: string }) {
  const { open, error } = useOpenAgent(provider);
  return <><button type="button" onClick={() => void open()}>Open it</button>{error}</>;
}

function failWith(message: string, overrides: Partial<Platform> = {}) {
  const launch = vi.fn(async () => { throw message; });
  const chooseFolder = vi.fn(async () => "/Users/dev/work/checkout");
  const cli = fakeCli({});
  const platform = fakePlatform(cli, { chooseFolder, bundledSessions: { launch, status: vi.fn(), restart: vi.fn(), cancel: vi.fn() }, ...overrides } as Partial<Platform>);
  renderWith(<Harness />, cli, platform);
  fireEvent.click(screen.getByRole("button", { name: "Open it" }));
  return { launch, chooseFolder, platform };
}
const card = () => screen.findByText(/Couldn’t open Claude Code/).then((t) => t.closest('[data-slot="alert"]') ?? t.parentElement!.parentElement!);

afterEach(cleanup);

describe("opening an agent that can't open", () => {
  it("reads each of the app's messages as its own case", () => {
    expect(openFailureOf("Invalid coding session request.")).toBe("request");
    expect(openFailureOf("Choose an existing workspace folder.")).toBe("folder");
    expect(openFailureOf("Finish setup before opening a coding session.")).toBe("setup");
    expect(openFailureOf("The coding session did not match the requested provider and surface.")).toBe("changed");
    expect(openFailureOf("Terminal could not open the coding session.")).toBe("terminal");
    expect(openFailureOf("disk full")).toBe("other");
  });

  it("never shows the app's own words; says what happened, offers the fix, and explains with details to copy", async () => {
    const { launch } = failWith("Invalid coding session request.");
    await card();
    expect(screen.queryByText("Invalid coding session request.")).toBeNull();
    expect(screen.getByText("Something went wrong on our side, so Claude Code didn’t start. Nothing in your project changed.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "What happened?" }));
    const dialog = await screen.findByRole("dialog", { name: "What happened?" });
    expect(dialog.textContent).toContain("This is a problem in Catalyst, not something you did");
    const details = dialog.querySelector('[data-slot="open-agent-details"]')?.textContent ?? "";
    expect(details).toContain("Error: open-agent-rejected");
    expect(details).toContain("Folder: /Users/dev/work/checkout");
    expect(details).toContain("Message: Invalid coding session request.");
    expect(within(dialog).getByRole("button", { name: "Copy details" })).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "Done" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    // Try again opens the same folder without asking for it again.
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    await waitFor(() => expect(launch).toHaveBeenCalledTimes(2));
    expect(launch).toHaveBeenLastCalledWith("claude-code", "/Users/dev/work/checkout");
  });

  it("offers another folder when the chosen one is gone", async () => {
    const { chooseFolder } = failWith("Choose an existing workspace folder.");
    await card();
    expect(screen.getByText("The folder you chose isn’t there any more. It may have been moved or deleted.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Choose another folder" }));
    await waitFor(() => expect(chooseFolder).toHaveBeenCalledTimes(2));
  });

  it("offers Catalyst's verified copy when the agent changed since setup", async () => {
    const start = vi.fn(async () => ({}) as never);
    failWith("The coding session did not match the requested provider and surface.", { agentDownloads: { start, snapshots: vi.fn(async () => []), cancel: vi.fn(), subscribe: vi.fn(async () => () => undefined) } });
    await card();
    expect(screen.getByText("Claude Code on this Mac has changed since setup, so Catalyst can’t check it. Use Catalyst’s verified copy instead.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Download verified copy" }));
    await waitFor(() => expect(start).toHaveBeenCalledExactlyOnceWith("claude-code"));
    expect(await screen.findByText(/Downloading Catalyst’s checked copy of Claude Code/)).toBeTruthy();
  });

  it("says setup is still finishing, and that Terminal didn't open, each with Try again", async () => {
    failWith("Finish setup before opening a coding session.");
    expect((await screen.findByText("Catalyst is still finishing setup. Try again in a few seconds."))).toBeTruthy();
    expect(screen.getByRole("button", { name: "Try again" })).toBeTruthy();
    cleanup();
    failWith("Terminal could not open the coding session.");
    expect(await screen.findByText("Terminal didn’t open, so Claude Code couldn’t start. Check that Terminal can run, then try again.")).toBeTruthy();
  });
});
