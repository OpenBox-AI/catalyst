// @vitest-environment jsdom
import { act, fireEvent, render, screen } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import type { StartupUpgradeBridge, StartupUpgradeState } from "../platform/types";
import StartupUpgrade from "./StartupUpgrade";

it("shows one recovery action and mounts the app after retry succeeds", async () => {
  const bridge: StartupUpgradeBridge = {
    status: vi.fn<StartupUpgradeBridge["status"]>(async () => ({ phase: "blocked", message: "Could not install the command-line helper." })),
    retry: vi.fn<StartupUpgradeBridge["retry"]>(async () => ({ phase: "ready", message: "" })),
    subscribe: vi.fn(async () => () => undefined),
  };
  render(<StartupUpgrade bridge={bridge}><h1>Settings</h1></StartupUpgrade>);

  expect(screen.queryByRole("heading", { name: "Settings" })).toBeNull();
  expect((await screen.findByRole("alert")).textContent).toContain("Could not install the command-line helper.");
  fireEvent.click(screen.getByRole("button", { name: "Retry update" }));
  expect(await screen.findByRole("heading", { name: "Settings" })).toBeTruthy();
  expect(bridge.retry).toHaveBeenCalledOnce();
});

it("tells the user to reopen Catalyst when it was opened from an agent session", async () => {
  const message = "Catalyst was opened from a coding agent’s session, so it won’t change anything. Quit Catalyst and open it from the Dock or Finder.";
  const bridge: StartupUpgradeBridge = {
    status: vi.fn<StartupUpgradeBridge["status"]>(async () => ({ phase: "blocked", message, reason: "governed_session" })),
    retry: vi.fn(),
    subscribe: vi.fn(async () => () => undefined),
  };
  render(<StartupUpgrade bridge={bridge}><h1>Settings</h1></StartupUpgrade>);

  const alert = await screen.findByRole("alert");
  expect(alert.textContent).toContain(message);
  expect(screen.getByRole("heading", { name: "Reopen Catalyst yourself" })).toBeTruthy();
  expect(screen.queryByText("Catalyst Couldn’t Finish Updating")).toBeNull();
  expect(screen.queryByText(/backup recovery/)).toBeNull();
  expect(screen.queryByRole("button")).toBeNull();
  expect(screen.queryByRole("heading", { name: "Settings" })).toBeNull();
});

it("uses the latest native event if a startup snapshot is still in flight", async () => {
  let publish: ((state: StartupUpgradeState) => void) | undefined;
  let resolveStatus: ((state: StartupUpgradeState) => void) | undefined;
  const unsubscribe = vi.fn();
  const bridge: StartupUpgradeBridge = {
    status: vi.fn(() => new Promise<StartupUpgradeState>((resolve) => { resolveStatus = resolve; })),
    retry: vi.fn(),
    subscribe: vi.fn(async (listener) => {
      publish = listener;
      return unsubscribe;
    }),
  };
  const view = render(<StartupUpgrade bridge={bridge}><h1>Protection</h1></StartupUpgrade>);
  await act(async () => {});
  act(() => { publish?.({ phase: "ready", message: "" }); });
  await act(async () => { resolveStatus?.({ phase: "checking", message: "Checking" }); });
  expect(screen.getByRole("heading", { name: "Protection" })).toBeTruthy();
  view.unmount();
  expect(unsubscribe).toHaveBeenCalledOnce();
});

it("opens after the retry returns ready even if progress arrived first", async () => {
  let publish!: (state: StartupUpgradeState) => void;
  let finishRetry!: (state: StartupUpgradeState) => void;
  const bridge: StartupUpgradeBridge = {
    status: vi.fn<StartupUpgradeBridge["status"]>(async () => ({ phase: "blocked", message: "Could not start protection." })),
    retry: vi.fn(() => new Promise<StartupUpgradeState>((resolve) => { finishRetry = resolve; })),
    subscribe: vi.fn(async (listener) => {
      publish = listener;
      return () => undefined;
    }),
  };
  render(<StartupUpgrade bridge={bridge}><h1>Overview</h1></StartupUpgrade>);
  fireEvent.click(await screen.findByRole("button", { name: "Retry update" }));
  act(() => publish({ phase: "upgrading", message: "Getting protection ready…" }));
  await act(async () => finishRetry({ phase: "ready", message: "" }));
  expect(screen.getByRole("heading", { name: "Overview" })).toBeTruthy();
});

it("keeps Overview unmounted while launch-time protection is settling", async () => {
  let publish: ((state: StartupUpgradeState) => void) | undefined;
  const bridge: StartupUpgradeBridge = {
    status: vi.fn(async (): Promise<StartupUpgradeState> => ({
      phase: "preparing_protection",
      message: "Checking Catalyst protection…",
    })),
    retry: vi.fn(),
    subscribe: vi.fn(async (listener) => {
      publish = listener;
      return () => undefined;
    }),
  };
  const loadOverview = vi.fn();
  function Overview() {
    loadOverview();
    return <h1>Overview</h1>;
  }
  render(<StartupUpgrade bridge={bridge}><Overview /></StartupUpgrade>);

  expect(await screen.findByText("Checking Catalyst protection…")).toBeTruthy();
  expect(screen.queryByRole("alert")).toBeNull();
  expect(loadOverview).not.toHaveBeenCalled();

  act(() => { publish?.({ phase: "ready", message: "" }); });
  expect(screen.getByRole("heading", { name: "Overview" })).toBeTruthy();
});

it("keeps showing progress while slower protection checks finish without a retry", async () => {
  vi.useFakeTimers();
  let publish!: (state: StartupUpgradeState) => void;
  const bridge: StartupUpgradeBridge = {
    status: vi.fn<StartupUpgradeBridge["status"]>(async () => ({ phase: "checking", message: "Checking your Catalyst setup…" })),
    retry: vi.fn(),
    subscribe: vi.fn(async (listener) => {
      publish = listener;
      return () => undefined;
    }),
  };
  const view = render(<StartupUpgrade bridge={bridge}><h1>Overview</h1></StartupUpgrade>);
  try {
    await act(async () => {});
    act(() => vi.advanceTimersByTime(12_000));
    act(() => publish({ phase: "upgrading", message: "Getting protection ready…" }));
    expect(screen.getByRole("status").textContent).toContain("Getting protection ready…");
    act(() => vi.advanceTimersByTime(18_000));
    expect(screen.getByRole("status").textContent).toContain("This is taking longer than usual.");
    expect(screen.queryByRole("heading", { name: "Overview" })).toBeNull();

    act(() => publish({ phase: "ready", message: "" }));
    expect(screen.getByRole("heading", { name: "Overview" })).toBeTruthy();
    expect(bridge.retry).not.toHaveBeenCalled();
  } finally {
    view.unmount();
    vi.useRealTimers();
  }
});

it("stops loading at 60 seconds and waits until retry is safe", async () => {
  vi.useFakeTimers();
  let publish!: (state: StartupUpgradeState) => void;
  const bridge: StartupUpgradeBridge = {
    status: vi.fn(() => new Promise<StartupUpgradeState>(() => {})),
    retry: vi.fn<StartupUpgradeBridge["retry"]>(async () => ({ phase: "ready", message: "" })),
    subscribe: vi.fn(async (listener) => {
      publish = listener;
      return () => undefined;
    }),
  };
  const view = render(<StartupUpgrade bridge={bridge}><h1>Overview</h1></StartupUpgrade>);
  try {
    await act(async () => {});
    act(() => vi.advanceTimersByTime(59_999));
    expect(screen.getByRole("status")).toBeTruthy();
    expect(view.container.querySelector("svg.animate-spin")).toBeTruthy();
    act(() => vi.advanceTimersByTime(1));
    expect(screen.getByRole("alert").textContent).toContain("Catalyst needs more time");
    expect(view.container.querySelector("svg.animate-spin")).toBeNull();
    expect(screen.queryByRole("heading", { name: "Overview" })).toBeNull();
    act(() => publish({ phase: "preparing_protection", message: "Verifying protection…" }));
    expect(view.container.querySelector("svg.animate-spin")).toBeNull();

    const timedOut: StartupUpgradeState = {
      phase: "blocked",
      reason: "startup_timeout",
      message: "Catalyst is finishing its current check.",
      retry_pending: true,
    };
    act(() => publish(timedOut));
    const retry = screen.getByRole<HTMLButtonElement>("button", { name: "Try again" });
    expect(retry.disabled).toBe(true);
    fireEvent.click(retry);
    expect(bridge.retry).not.toHaveBeenCalled();
    act(() => publish({ ...timedOut, retry_pending: false }));
    await act(async () => fireEvent.click(retry));
    expect(bridge.retry).toHaveBeenCalledOnce();
    expect(screen.getByRole("heading", { name: "Overview" })).toBeTruthy();
  } finally {
    view.unmount();
    vi.useRealTimers();
  }
});
