// @vitest-environment jsdom
import { act, fireEvent, render, screen, within } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import type { ManagedEngineBridge, ManagedEngineStatus } from "../platform/types";
import { ManagedEngine, ManagedEngineCard, ManagedEngineNotice } from "./ManagedEngine";

it("reopens an available update from Protection and retries after decline", async () => {
  const bridge: ManagedEngineBridge = {
    status: async () => ({ state: "available", message: "Administrator approval is required." }),
    reconcile: vi.fn<ManagedEngineBridge["reconcile"]>()
      .mockResolvedValueOnce({ state: "available", message: "Administrator approval was declined." })
      .mockResolvedValueOnce({ state: "current", message: "" }),
  };
  render(<ManagedEngine bridge={bridge}><ManagedEngineNotice /><ManagedEngineCard /></ManagedEngine>);
  const notice = await screen.findByRole("region", { name: "Catalyst update" });
  expect(screen.queryByRole("alertdialog")).toBeNull();
  fireEvent.click(within(notice).getByRole("button", { name: "Later" }));
  expect(screen.queryByRole("region", { name: "Catalyst update" })).toBeNull();
  expect(bridge.reconcile).not.toHaveBeenCalled();

  fireEvent.click(screen.getByRole("button", { name: "Update checks" }));
  const retry = await screen.findByRole("region", { name: "Catalyst update" });
  expect(await within(retry).findByText("Administrator approval was declined.")).toBeTruthy();
  fireEvent.click(within(retry).getByRole("button", { name: "Update checks" }));
  expect(await screen.findByText("Catalyst is up to date")).toBeTruthy();
  expect(screen.getByText("Up to date")).toBeTruthy();
  expect(bridge.reconcile).toHaveBeenCalledTimes(2);
  expect(bridge.reconcile).toHaveBeenCalledWith(true);
});

it("opens a current installation without asking for approval", async () => {
  const bridge: ManagedEngineBridge = {
    status: async () => ({ state: "current", message: "" }),
    reconcile: vi.fn(),
  };
  render(<ManagedEngine bridge={bridge}><ManagedEngineNotice /><ManagedEngineCard /></ManagedEngine>);
  expect(await screen.findByText("Up to date")).toBeTruthy();
  expect(screen.queryByRole("region", { name: "Catalyst update" })).toBeNull();
  expect(bridge.reconcile).not.toHaveBeenCalled();
});

it("keeps an interrupted update retryable and accepts only one request at a time", async () => {
  let finish: (value: Awaited<ReturnType<ManagedEngineBridge["reconcile"]>>) => void = () => undefined;
  const bridge: ManagedEngineBridge = {
    status: async () => ({ state: "available", message: "Administrator approval is required." }),
    reconcile: vi.fn<ManagedEngineBridge["reconcile"]>(() => new Promise((resolve) => { finish = resolve; })),
  };
  render(<ManagedEngine bridge={bridge}><ManagedEngineNotice /><ManagedEngineCard /></ManagedEngine>);
  const notice = await screen.findByRole("region", { name: "Catalyst update" });
  const update = within(notice).getByRole("button", { name: "Update checks" });
  fireEvent.click(update);
  fireEvent.click(update);
  expect(bridge.reconcile).toHaveBeenCalledOnce();
  finish({ state: "recovery", message: "Catalyst could not verify the installed engine." });
  expect(await within(notice).findByText("Catalyst could not verify the installed engine.")).toBeTruthy();
  expect(screen.queryByText(/up to date/i)).toBeNull();
  fireEvent.click(update);
  expect(bridge.reconcile).toHaveBeenCalledTimes(2);
});

it("shows outstanding components with the blocked explanation and only permits a check", async () => {
  const blocked: ManagedEngineStatus = {
    state: "blocked",
    message: "Catalyst could not verify approval continuity.",
    components: [
      { name: "Managed hook engine", state: "stale" },
      { name: "Codex managed hook", state: "missing" },
      { name: "Approval helper", state: "unverified" },
      { name: "Claude Code managed hook", state: "current" },
    ],
  };
  const bridge: ManagedEngineBridge = {
    status: async () => blocked,
    reconcile: vi.fn<ManagedEngineBridge["reconcile"]>().mockResolvedValue(blocked),
  };
  render(<ManagedEngine bridge={bridge}><ManagedEngineNotice /><ManagedEngineCard /></ManagedEngine>);

  const listName = "Catalyst parts that need attention";
  const notice = await screen.findByRole("region", { name: "Catalyst update" });
  const noticeList = within(notice).getByRole("list", { name: listName });
  expect(within(noticeList).getAllByRole("listitem").map((item) => item.textContent)).toEqual([
    "Managed hook engine · Update needed",
    "Codex managed hook · Missing",
    "Approval helper · Couldn’t check",
  ]);
  expect(within(notice).getByText(blocked.message)).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Update checks" })).toBeNull();
  fireEvent.click(within(notice).getByRole("button", { name: "Later" }));
  expect(screen.queryByRole("region", { name: "Catalyst update" })).toBeNull();
  expect(screen.getByRole("list", { name: listName }).textContent).toBe(noticeList.textContent);

  fireEvent.click(screen.getByRole("button", { name: "Check again" }));
  const retry = await screen.findByRole("region", { name: "Catalyst update" });
  expect(await within(retry).findByText(blocked.message)).toBeTruthy();
  expect(bridge.reconcile).toHaveBeenCalledExactlyOnceWith(false);
});

it("withholds the current label when a component still needs attention", async () => {
  const bridge: ManagedEngineBridge = {
    status: async () => ({
      state: "current",
      message: "",
      components: [{ name: "Approval helper", state: "unverified" }],
    }),
    reconcile: vi.fn(),
  };
  render(<ManagedEngine bridge={bridge}><ManagedEngineNotice /><ManagedEngineCard /></ManagedEngine>);
  const notice = await screen.findByRole("region", { name: "Catalyst update" });
  expect(within(notice).getByText("Catalyst needs attention")).toBeTruthy();
  expect(within(notice).getByText("Approval helper · Couldn’t check")).toBeTruthy();
  expect(screen.queryByText(/up to date/i)).toBeNull();
});

it("keeps transport errors in the Protection card at startup", async () => {
  const bridge: ManagedEngineBridge = {
    status: async () => { throw new Error("Status check unavailable."); },
    reconcile: vi.fn(),
  };
  render(<ManagedEngine bridge={bridge}><ManagedEngineNotice /><ManagedEngineCard /></ManagedEngine>);
  expect(await screen.findByText("Error: Status check unavailable.")).toBeTruthy();
  expect(screen.queryByRole("region", { name: "Catalyst update" })).toBeNull();
  expect(screen.getByRole("button", { name: "Check again" })).toBeTruthy();
});

it("explains recovery impact before requesting native approval and permits a retry", async () => {
  const recovery: ManagedEngineStatus = {
    state: "recovery",
    message: "The approval key needs to be replaced.",
    recovery_impact: "Decisions signed with the old key need approval again.",
  };
  const bridge: ManagedEngineBridge = {
    status: async () => recovery,
    reconcile: vi.fn<ManagedEngineBridge["reconcile"]>()
      .mockResolvedValueOnce({ ...recovery, message: "Administrator approval was declined." })
      .mockResolvedValueOnce({ state: "current", message: "" }),
  };
  render(<ManagedEngine bridge={bridge}><ManagedEngineNotice /><ManagedEngineCard /></ManagedEngine>);
  const notice = await screen.findByRole("region", { name: "Catalyst update" });
  const recover = within(notice).getByRole("button", { name: "Repair checks" });
  fireEvent.click(recover);
  const dialog = screen.getByRole("alertdialog", { name: "Repair Catalyst?" });
  expect(within(dialog).getByText(recovery.recovery_impact!)).toBeTruthy();
  expect(bridge.reconcile).not.toHaveBeenCalled();
  fireEvent.click(within(dialog).getByRole("button", { name: "Cancel" }));
  expect(screen.queryByRole("alertdialog")).toBeNull();
  expect(bridge.reconcile).not.toHaveBeenCalled();

  fireEvent.click(recover);
  fireEvent.click(screen.getByRole("button", { name: "Continue to administrator approval" }));
  expect(await within(notice).findByText("Administrator approval was declined.")).toBeTruthy();
  expect(screen.queryByText("Up to date")).toBeNull();
  expect(bridge.reconcile).toHaveBeenCalledExactlyOnceWith(false, true);

  fireEvent.click(recover);
  fireEvent.click(screen.getByRole("button", { name: "Continue to administrator approval" }));
  expect(await screen.findByText("Up to date")).toBeTruthy();
});

it("updates in the background without a notice, and offers the update only if that fails", async () => {
  const stale: ManagedEngineStatus["components"] = [{ name: "openbox", state: "stale" }];
  let publish: (status: ManagedEngineStatus) => void = () => undefined;
  const unsubscribe = vi.fn();
  const bridge: ManagedEngineBridge = {
    status: async () => ({ state: "updating", message: "Updating Catalyst’s checks…", components: stale }),
    reconcile: vi.fn(),
    subscribe: async (listener) => { publish = listener; return unsubscribe; },
  };
  const { unmount } = render(<ManagedEngine bridge={bridge}><ManagedEngineNotice /><ManagedEngineCard /></ManagedEngine>);
  expect(await screen.findByText("Updating")).toBeTruthy();
  expect(screen.queryByRole("region", { name: "Catalyst update" })).toBeNull();
  expect(screen.queryByRole("button")).toBeNull();

  act(() => publish({ state: "current", message: "" }));
  expect(screen.getByText("Up to date")).toBeTruthy();
  expect(screen.queryByRole("region", { name: "Catalyst update" })).toBeNull();

  act(() => publish({ state: "available", message: "Approve the update to finish it.", components: stale }));
  const notice = screen.getByRole("region", { name: "Catalyst update" });
  expect(within(notice).getByRole("button", { name: "Update checks" })).toBeTruthy();
  expect(bridge.reconcile).not.toHaveBeenCalled();
  unmount();
  expect(unsubscribe).toHaveBeenCalledOnce();
});

it("keeps the background result when it arrives before the first status", async () => {
  let answer: (status: ManagedEngineStatus) => void = () => undefined;
  const bridge: ManagedEngineBridge = {
    status: () => new Promise((resolve) => { answer = resolve; }),
    reconcile: vi.fn(),
    subscribe: async (listener) => { listener({ state: "current", message: "" }); return () => undefined; },
  };
  render(<ManagedEngine bridge={bridge}><ManagedEngineNotice /><ManagedEngineCard /></ManagedEngine>);
  expect(await screen.findByText("Up to date")).toBeTruthy();
  await act(async () => answer({ state: "updating", message: "" }));
  expect(screen.getByText("Up to date")).toBeTruthy();
});
