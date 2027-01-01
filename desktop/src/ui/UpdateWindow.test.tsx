// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { Platform, UpdatePhase } from "../platform/types";
import { fakeCli, fakePlatform, renderWith } from "../testing/harness";
import UpdateWindow from "./UpdateWindow";

function show(phase: UpdatePhase, over: Partial<Platform> = {}) {
  const cli = fakeCli({});
  let push: (p: UpdatePhase) => void = () => undefined;
  const platform = fakePlatform(cli, {
    updatePhase: vi.fn(async () => phase),
    onUpdatePhase: vi.fn((listener: (p: UpdatePhase) => void) => {
      push = listener;
      return () => undefined;
    }),
    ...over,
  });
  const view = renderWith(<UpdateWindow />, cli, platform);
  return { ...view, platform, push: (p: UpdatePhase) => act(() => push(p)) };
}

const available: UpdatePhase = { phase: "available", current: "0.2.0", version: "0.3.0" };

describe("UpdateWindow", () => {
  it("shows nothing while idle", async () => {
    const { container, platform } = show({ phase: "idle" });
    await waitFor(() => expect(platform.updatePhase).toHaveBeenCalled());
    expect(container.textContent).toBe("");
  });

  it("offers a new version with the three answers", async () => {
    const { platform } = show(available);
    expect(await screen.findByText("A new version of Catalyst is available")).toBeTruthy();
    expect(screen.getByRole("dialog", { name: "Software update" }).getAttribute("aria-modal")).toBe("true");
    expect(screen.getByRole("heading", { name: "A new version of Catalyst is available" })).toBeTruthy();
    expect(screen.getByText("Catalyst 0.3.0 is available. You have version 0.2.0. Do you want to install the new update?")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Update now" }));
    await waitFor(() => expect(platform.updateChoose).toHaveBeenCalledWith("install"));
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    fireEvent.click(screen.getByRole("button", { name: "Skip this version" }));
    await waitFor(() => expect(platform.updateChoose).toHaveBeenCalledWith("later"));
    expect(platform.updateChoose).toHaveBeenCalledWith("skip");
  });

  it("shows download progress and can cancel it", async () => {
    const { platform } = show({ phase: "downloading", version: "0.3.0", downloaded: 12_300_000, total: 87_600_000 });
    expect(await screen.findByText("Downloading Catalyst 0.3.0…")).toBeTruthy();
    expect(screen.getByText("12.3 MB of 87.6 MB")).toBeTruthy();
    expect(screen.getByRole("progressbar").getAttribute("aria-valuenow")).toBe("14");
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(platform.updateClose).toHaveBeenCalled());
  });

  it("treats Escape on the offer as Cancel", async () => {
    const { platform } = show(available);
    fireEvent.keyDown(await screen.findByRole("dialog", { name: "Software update" }), { key: "Escape" });
    await waitFor(() => expect(platform.updateChoose).toHaveBeenCalledWith("later"));
    expect(platform.updateChoose).toHaveBeenCalledOnce();
  });

  it("goes from the download to the install without another question", async () => {
    const { push } = show({ phase: "downloading", version: "0.3.0", downloaded: 1, total: 2 });
    await screen.findByText("Downloading Catalyst 0.3.0…");
    push({ phase: "installing", version: "0.3.0" });
    expect(await screen.findByText("Installing Catalyst 0.3.0…")).toBeTruthy();
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("says what holds the install back and lets the person start it", async () => {
    const { push, platform } = show(available);
    await screen.findByText("A new version of Catalyst is available");
    push({ phase: "downloading", version: "0.3.0", downloaded: 0, total: null });
    expect(await screen.findByText("0.0 MB")).toBeTruthy();
    expect(screen.getByRole("progressbar").getAttribute("aria-valuenow")).toBeNull();
    push({ phase: "ready", version: "0.3.0", reason: "Close active Workspace sessions before installing the update." });
    expect(await screen.findByText("Close active Workspace sessions before installing the update.")).toBeTruthy();
    fireEvent.click(await screen.findByRole("button", { name: "Install and relaunch" }));
    await waitFor(() => expect(platform.updateInstall).toHaveBeenCalled());
    push({ phase: "installing", version: "0.3.0" });
    expect(await screen.findByText("Installing Catalyst 0.3.0…")).toBeTruthy();
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("answers a manual check that finds nothing, and closes on OK", async () => {
    const { platform } = show({ phase: "up_to_date", current: "0.3.0" });
    expect(await screen.findByRole("heading", { name: "Catalyst is up to date" })).toBeTruthy();
    expect(screen.getByText("Version 0.3.0")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "OK" }));
    await waitFor(() => expect(platform.updateClose).toHaveBeenCalled());
  });

  it("opens from the menu as Checking for updates… until the app's own check answers, without starting another", async () => {
    const cli = fakeCli({});
    let push: (p: UpdatePhase) => void = () => undefined;
    const platform = fakePlatform(cli, { onUpdatePhase: vi.fn((listener: (p: UpdatePhase) => void) => { push = listener; return () => undefined; }) });
    const onDone = vi.fn();
    renderWith(<UpdateWindow requested onDone={onDone} />, cli, platform);
    expect(await screen.findByRole("heading", { name: "Checking for updates…" })).toBeTruthy();
    expect(screen.getByRole("dialog", { name: "Software update" })).toBeTruthy();
    expect(platform.updateChoose).not.toHaveBeenCalled();
    act(() => push({ phase: "up_to_date", current: "0.3.0" }));
    expect(await screen.findByRole("heading", { name: "Catalyst is up to date" })).toBeTruthy();
    // The request is answered: the native phase drives the window from here.
    expect(onDone).toHaveBeenCalled();
  });

  it("closes a menu request that is still waiting with Cancel", async () => {
    const onDone = vi.fn();
    const cli = fakeCli({});
    const { platform } = renderWith(<UpdateWindow requested onDone={onDone} />, cli, fakePlatform(cli));
    fireEvent.click(await screen.findByRole("button", { name: "Cancel" }));
    expect(onDone).toHaveBeenCalledOnce();
    await waitFor(() => expect(platform.updateClose).toHaveBeenCalled());
  });

  it("says why an update failed", async () => {
    show({ phase: "failed", message: "The update could not be downloaded: signature mismatch" });
    expect(await screen.findByText("Couldn’t update Catalyst")).toBeTruthy();
    expect(screen.getByText(/signature mismatch/)).toBeTruthy();
  });

  it("shows a refused answer instead of failing silently", async () => {
    show(available, {
      updateChoose: vi.fn(async () => {
        throw new Error("no update is on offer");
      }),
    });
    fireEvent.click(await screen.findByRole("button", { name: "Update now" }));
    expect((await screen.findByRole("alert")).textContent).toContain("no update is on offer");
  });
});
