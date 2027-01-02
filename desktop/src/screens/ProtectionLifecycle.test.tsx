// @vitest-environment jsdom
import { act, fireEvent, screen } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { fakeCli, renderWith } from "../testing/harness";
import { PausedBanner, PausedCallout, ProtectionLifecycle } from "./ProtectionLifecycle";
import type { ProtectionLifecycleBridge, ProtectionLifecycleState } from "../platform/types";

it("reflects tray changes and resumes through the shared lifecycle action", async () => {
  let emit: (state: ProtectionLifecycleState) => void = () => undefined;
  const active = { phase: "active", eligible: true, busy: false, message: "", reason: "" } as const;
  const bridge: ProtectionLifecycleBridge = {
    status: async () => active,
    subscribe: async (listener) => {
      emit = listener;
      return () => undefined;
    },
    change: vi.fn(async () => active),
  };
  renderWith(<ProtectionLifecycle bridge={bridge} />, fakeCli({}));
  await screen.findByRole("button", { name: "Pause" });
  act(() => emit({ ...active, phase: "paused" }));
  fireEvent.click(screen.getByRole("button", { name: "Resume" }));
  expect(bridge.change).toHaveBeenCalledWith("resume");
  await screen.findByRole("button", { name: "Pause" });
});

it("keeps the retry controls available after interrupted pause", async () => {
  const bridge: ProtectionLifecycleBridge = {
    status: async () => ({
      phase: "pausing", eligible: true, busy: false,
      message: "Administrator approval did not complete.", reason: "",
    }),
    subscribe: async () => () => undefined,
    change: vi.fn(),
  };
  renderWith(<ProtectionLifecycle bridge={bridge} />, fakeCli({}));
  expect(await screen.findByText("Administrator approval did not complete.")).toBeTruthy();
  expect(screen.getByRole("button", { name: "Try pausing again" })).toHaveProperty("disabled", false);
  expect(screen.getByRole("button", { name: "Resume" })).toHaveProperty("disabled", false);
});

it("shows the paused banner with Overview's wording, and nothing where the page shows its own", async () => {
  const paused = { phase: "paused", eligible: true, busy: false, message: "", reason: "" } as const;
  const bridge: ProtectionLifecycleBridge = {
    status: async () => paused,
    subscribe: async () => () => undefined,
    change: vi.fn(async () => ({ ...paused, phase: "active" as const })),
  };
  const { unmount } = renderWith(<PausedBanner bridge={bridge} />, fakeCli({}));
  expect(await screen.findByText("Agents aren’t being checked. Actions run without Catalyst until you resume.")).toBeTruthy();
  expect(screen.getByText("Catalyst is paused")).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: "Resume" }));
  expect(bridge.change).toHaveBeenCalledWith("resume");
  unmount();
  renderWith(<PausedBanner bridge={bridge} hidden />, fakeCli({}));
  await act(async () => { await Promise.resolve(); });
  expect(screen.queryByText("Catalyst is paused")).toBeNull();
});

// What the host answers when Resume fails: a normal status, with the reason in `message`.
const reason = "Catalyst can't read ~/.claude/settings.json. Fix the file, then resume again.";

it.each(["resuming", "recovery_required"] as const)("keeps the banner with the reason when Resume leaves %s", async (phase) => {
  const paused = { phase: "paused", eligible: true, busy: false, message: "", reason: "" } as const;
  const answers: ProtectionLifecycleState[] = [{ ...paused, phase, message: reason }, { ...paused, phase: "active" }];
  let answer: (state: ProtectionLifecycleState) => void = () => undefined;
  const bridge: ProtectionLifecycleBridge = {
    status: async () => paused,
    subscribe: async () => () => undefined,
    change: vi.fn(() => new Promise<ProtectionLifecycleState>((resolve) => { answer = resolve; })),
  };
  renderWith(<PausedBanner bridge={bridge} />, fakeCli({}));
  fireEvent.click(await screen.findByRole("button", { name: "Resume" }));
  // Still there while it runs, with nothing to press twice.
  expect(screen.getByRole("button", { name: /Resume/ })).toHaveProperty("disabled", true);
  await act(async () => answer(answers[0]!));
  const banner = screen.getByRole("region", { name: "Catalyst couldn’t resume" });
  expect(banner.textContent).toContain("Some agents may still run without checks.");
  expect(banner.textContent).toContain(reason);
  fireEvent.click(screen.getByRole("button", { name: "Try resuming again" }));
  expect(screen.getByRole("region", { name: "Resuming Catalyst…" })).toBeTruthy();
  expect(screen.queryByText(reason)).toBeNull();
  await act(async () => answer(answers[1]!));
  expect(screen.queryByRole("region")).toBeNull();
  expect(bridge.change).toHaveBeenCalledTimes(2);
});

it("shows the banner after the app restarts on an unfinished Resume, and not for an unfinished Pause", async () => {
  const host = (phase: ProtectionLifecycleState["phase"]): ProtectionLifecycleBridge => ({
    status: async () => ({ phase, eligible: true, busy: false, message: "", reason: "" }),
    subscribe: async () => () => undefined,
    change: vi.fn(),
  });
  const { unmount } = renderWith(<PausedBanner bridge={host("resuming")} />, fakeCli({}));
  expect(await screen.findByText("Catalyst couldn’t resume")).toBeTruthy();
  unmount();
  renderWith(<PausedBanner bridge={host("pausing")} />, fakeCli({}));
  await act(async () => { await Promise.resolve(); });
  expect(screen.queryByRole("region")).toBeNull();
});

it("doesn't call a state it couldn't read a failed Resume, and waits for the host before it says one failed", async () => {
  const unread = { phase: "recovery_required", eligible: false, busy: false, message: "Catalyst could not verify the operation.", reason: "" } as const;
  const bridge: ProtectionLifecycleBridge = { status: async () => unread, subscribe: async () => () => undefined, change: vi.fn() };
  const { unmount } = renderWith(<PausedBanner bridge={bridge} />, fakeCli({}));
  const banner = await screen.findByRole("region", { name: "Catalyst needs your attention" });
  expect(banner.textContent).toContain("Catalyst couldn’t confirm that your agents are being checked.");
  expect(banner.textContent).toContain(unread.message);
  unmount();
  let answer: (state: ProtectionLifecycleState) => void = () => undefined;
  const slow: ProtectionLifecycleBridge = { ...bridge, status: () => new Promise((resolve) => { answer = resolve; }) };
  renderWith(<PausedCallout bridge={slow} phase="resuming" />, fakeCli({}));
  await act(async () => { await Promise.resolve(); });
  expect(screen.getByRole("region", { name: "Catalyst hasn’t resumed yet" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "Resume" })).toHaveProperty("disabled", true);
  await act(async () => answer({ ...unread, phase: "resuming", busy: true, message: "Resuming…" }));
  expect(screen.getByRole("region", { name: "Resuming Catalyst…" })).toBeTruthy();
});
