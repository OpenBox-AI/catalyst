// @vitest-environment jsdom
import { fireEvent, render, screen, within } from "@testing-library/react";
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
  const notice = await screen.findByRole("region", { name: "Managed protection update" });
  expect(screen.queryByRole("alertdialog")).toBeNull();
  fireEvent.click(within(notice).getByRole("button", { name: "Later" }));
  expect(screen.queryByRole("region", { name: "Managed protection update" })).toBeNull();
  expect(bridge.reconcile).not.toHaveBeenCalled();

  fireEvent.click(screen.getByRole("button", { name: "Update Protection" }));
  const retry = await screen.findByRole("region", { name: "Managed protection update" });
  expect(await within(retry).findByText("Administrator approval was declined.")).toBeTruthy();
  fireEvent.click(within(retry).getByRole("button", { name: "Update Protection" }));
  expect(await screen.findByText("Managed engine is up to date")).toBeTruthy();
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
  expect(screen.queryByRole("region", { name: "Managed protection update" })).toBeNull();
  expect(bridge.reconcile).not.toHaveBeenCalled();
});

it("keeps an interrupted update retryable and accepts only one request at a time", async () => {
  let finish: (value: Awaited<ReturnType<ManagedEngineBridge["reconcile"]>>) => void = () => undefined;
  const bridge: ManagedEngineBridge = {
    status: async () => ({ state: "available", message: "Administrator approval is required." }),
    reconcile: vi.fn<ManagedEngineBridge["reconcile"]>(() => new Promise((resolve) => { finish = resolve; })),
  };
  render(<ManagedEngine bridge={bridge}><ManagedEngineNotice /><ManagedEngineCard /></ManagedEngine>);
  const notice = await screen.findByRole("region", { name: "Managed protection update" });
  const update = within(notice).getByRole("button", { name: "Update Protection" });
  fireEvent.click(update);
  fireEvent.click(update);
  expect(bridge.reconcile).toHaveBeenCalledOnce();
  finish({ state: "recovery", message: "OpenBox could not verify the installed engine." });
  expect(await within(notice).findByText("OpenBox could not verify the installed engine.")).toBeTruthy();
  expect(screen.queryByText(/up to date/i)).toBeNull();
  fireEvent.click(update);
  expect(bridge.reconcile).toHaveBeenCalledTimes(2);
});

it("shows outstanding components with the blocked explanation and only permits a check", async () => {
  const blocked: ManagedEngineStatus = {
    state: "blocked",
    message: "OpenBox could not verify approval continuity.",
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

  const listName = "Managed components that need attention";
  const notice = await screen.findByRole("region", { name: "Managed protection update" });
  const noticeList = within(notice).getByRole("list", { name: listName });
  expect(within(noticeList).getAllByRole("listitem").map((item) => item.textContent)).toEqual([
    "Managed hook engine · Update needed",
    "Codex managed hook · Missing",
    "Approval helper · Unverified",
  ]);
  expect(within(notice).getByText(blocked.message)).toBeTruthy();
  expect(screen.queryByRole("button", { name: "Update Protection" })).toBeNull();
  fireEvent.click(within(notice).getByRole("button", { name: "Later" }));
  expect(screen.queryByRole("region", { name: "Managed protection update" })).toBeNull();
  expect(screen.getByRole("list", { name: listName }).textContent).toBe(noticeList.textContent);

  fireEvent.click(screen.getByRole("button", { name: "Check again" }));
  const retry = await screen.findByRole("region", { name: "Managed protection update" });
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
  const notice = await screen.findByRole("region", { name: "Managed protection update" });
  expect(within(notice).getByText("Protection needs attention")).toBeTruthy();
  expect(within(notice).getByText("Approval helper · Unverified")).toBeTruthy();
  expect(screen.queryByText(/up to date/i)).toBeNull();
});

it("keeps transport errors in the Protection card at startup", async () => {
  const bridge: ManagedEngineBridge = {
    status: async () => { throw new Error("Status check unavailable."); },
    reconcile: vi.fn(),
  };
  render(<ManagedEngine bridge={bridge}><ManagedEngineNotice /><ManagedEngineCard /></ManagedEngine>);
  expect(await screen.findByText("Error: Status check unavailable.")).toBeTruthy();
  expect(screen.queryByRole("region", { name: "Managed protection update" })).toBeNull();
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
  const notice = await screen.findByRole("region", { name: "Managed protection update" });
  const recover = within(notice).getByRole("button", { name: "Recover Protection" });
  fireEvent.click(recover);
  const dialog = screen.getByRole("alertdialog", { name: "Recover managed protection?" });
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
