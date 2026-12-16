// @vitest-environment jsdom
import { act, fireEvent, screen } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import { fakeCli, renderWith } from "../testing/harness";
import { ProtectionLifecycle } from "./ProtectionLifecycle";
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
  await screen.findByRole("button", { name: "Pause OpenBox" });
  act(() => emit({ ...active, phase: "paused" }));
  fireEvent.click(screen.getByRole("button", { name: "Resume OpenBox" }));
  expect(bridge.change).toHaveBeenCalledWith("resume");
  await screen.findByRole("button", { name: "Pause OpenBox" });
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
  expect(screen.getByRole("button", { name: "Retry Pause" })).toHaveProperty("disabled", false);
  expect(screen.getByRole("button", { name: "Resume OpenBox" })).toHaveProperty("disabled", false);
});
