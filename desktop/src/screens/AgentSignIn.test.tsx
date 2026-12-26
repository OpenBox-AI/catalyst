// @vitest-environment jsdom
import { fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { beforeEach, describe, expect, it, vi } from "vitest";
import { AppProvider, STATUS_SUMMARY_ARGS, useDocument } from "../app-context";
import type { CliTransport } from "../cli/bridge";
import { isStatus, signInOf } from "../cli/types";
import { checkedBridge } from "../testing/allow-list";
import { fakeCli, fakePlatform } from "../testing/harness";
import { resetState, setUpMachine, transport, type MockState, type Provider } from "../web/sim/cli";
import { useAgentSignIn, useRecheckOnFocus } from "./AgentSignIn";

/** One agent's row as the screens build it: its sign-in state from `status`, reloaded on success. */
function AgentRow({ provider }: { provider: Provider }) {
  const status = useDocument(STATUS_SUMMARY_ARGS, isStatus);
  const tool = status.doc?.tools.find((t) => t.provider === provider);
  const account = useAgentSignIn({ provider, state: signInOf(tool?.sign_in), onSignedIn: status.reload });
  return (
    <section aria-label={provider}>
      {account.control}
      {account.panel}
    </section>
  );
}

/** The simulated CLI, with each cancel signal it is handed kept for the test to read. */
function simulated(over: Partial<MockState>) {
  resetState({ ...setUpMachine(), ...over });
  const signals: AbortSignal[] = [];
  const recording: CliTransport = {
    run(args, stdin, onLine, signal) {
      if (signal) signals.push(signal);
      return transport.run(args, stdin, onLine, signal);
    },
  };
  const platform = fakePlatform(fakeCli({}));
  return { signals, platform, bridge: checkedBridge(recording) };
}

function show(provider: Provider, over: Partial<MockState>) {
  const sim = simulated(over);
  const view = render(
    <AppProvider runCli={sim.bridge.runCli} platform={sim.platform}>
      <AgentRow provider={provider} />
    </AppProvider>,
  );
  const row = () => screen.getByRole("region", { name: provider });
  return { ...sim, ...view, row };
}

describe("Agent sign-in", () => {
  beforeEach(() => window.localStorage.clear());

  it("shows the page while the browser holds the sign-in, then flips to Signed in with no Scan Again", async () => {
    const { row, platform } = show("codex", { signedOut: ["codex"], signInDelayMs: 400 });
    expect(await within(row()).findByText("Signed out")).toBeTruthy();
    fireEvent.click(within(row()).getByRole("button", { name: "Sign in to Codex" }));
    expect(await within(row()).findByText("https://auth.example.test/codex/authorize")).toBeTruthy();
    expect(within(row()).getByText("Waiting for the sign-in in your browser…")).toBeTruthy();
    expect(within(row()).getByText("Signing in")).toBeTruthy();
    fireEvent.click(within(row()).getByRole("button", { name: "Open browser" }));
    expect(platform.openUrl).toHaveBeenCalledWith("https://auth.example.test/codex/authorize");
    expect(within(row()).getByRole("button", { name: "Cancel" })).toBeTruthy();
    expect(await within(row()).findByText("Signed in", {}, { timeout: 3000 })).toBeTruthy();
    expect(within(row()).queryByRole("button", { name: "Cancel" })).toBeNull();
    expect(within(row()).queryByRole("alert")).toBeNull();
  });

  it("shows Muse's code to confirm in the browser", async () => {
    const { row } = show("muse", { signedOut: ["muse"], signInDelayMs: 10_000 });
    fireEvent.click(await within(row()).findByRole("button", { name: "Sign in to Muse Code" }));
    expect(await within(row()).findByText("LTRP-PDFR")).toBeTruthy();
    expect(within(row()).getByText("https://auth.example.test/device/")).toBeTruthy();
  });

  it("says the sign-in didn't finish, keeps the exit status under Details, and offers Sign in… again", async () => {
    const { row } = show("codex", { signedOut: ["codex"], signInDelayMs: 50, signInOutcome: "fail" });
    fireEvent.click(await within(row()).findByRole("button", { name: "Sign in to Codex" }));
    const alert = await within(row()).findByRole("alert", {}, { timeout: 3000 });
    expect(within(alert).getByText("Codex didn’t finish signing in")).toBeTruthy();
    expect(within(alert).getByText("Try again.")).toBeTruthy();
    fireEvent.click(within(alert).getByRole("button", { name: "Details" }));
    expect(await within(alert).findByText("codex did not finish signing in (exit status 1): the sign-in was denied in the browser")).toBeTruthy();
    expect(within(row()).getByText("Signed out")).toBeTruthy();
    expect(within(row()).getByRole("button", { name: "Sign in to Codex" })).toBeTruthy();
  });

  it("cancels the waiting sign-in, says so, and restores the button", async () => {
    const { row, signals } = show("codex", { signedOut: ["codex"], signInDelayMs: 60_000 });
    fireEvent.click(await within(row()).findByRole("button", { name: "Sign in to Codex" }));
    fireEvent.click(await within(row()).findByRole("button", { name: "Cancel" }));
    expect((await within(row()).findByRole("alert")).textContent).toContain("The sign-in was canceled.");
    expect(signals.at(-1)?.aborted).toBe(true);
    expect(within(row()).getByText("Signed out")).toBeTruthy();
    expect(within(row()).getByRole("button", { name: "Sign in to Codex" })).toBeTruthy();
  });

  it("cancels a sign-in still waiting when the screen goes away", async () => {
    const { row, signals, unmount } = show("codex", { signedOut: ["codex"], signInDelayMs: 60_000 });
    fireEvent.click(await within(row()).findByRole("button", { name: "Sign in to Codex" }));
    await within(row()).findByText("https://auth.example.test/codex/authorize");
    const signal = signals.at(-1)!;
    expect(signal.aborted).toBe(false);
    unmount();
    expect(signal.aborted).toBe(true);
  });

  it("offers nothing for a tool whose sign-in is unknown", async () => {
    const { row } = show("codex", {});
    expect(await within(row()).findByText("Signed in")).toBeTruthy();
    expect(within(row()).queryByRole("button")).toBeNull();
  });
});

function Recheck({ active, reload }: { active: boolean; reload: () => void }) {
  useRecheckOnFocus(active, reload);
  return null;
}

describe("useRecheckOnFocus", () => {
  it("reloads when the window comes back to the front, only while active", async () => {
    const reload = vi.fn();
    const view = render(<Recheck active reload={reload} />);
    fireEvent.focus(window);
    expect(reload).toHaveBeenCalledTimes(1);
    view.rerender(<Recheck active={false} reload={reload} />);
    fireEvent.focus(window);
    expect(reload).toHaveBeenCalledTimes(1);
    view.rerender(<Recheck active reload={reload} />);
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "hidden" });
    document.dispatchEvent(new Event("visibilitychange"));
    expect(reload).toHaveBeenCalledTimes(1);
    Object.defineProperty(document, "visibilityState", { configurable: true, get: () => "visible" });
    document.dispatchEvent(new Event("visibilitychange"));
    await waitFor(() => expect(reload).toHaveBeenCalledTimes(2));
  });
});
