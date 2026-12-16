// @vitest-environment jsdom
import { fireEvent, screen, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { GettingStarted } from "../getting-started";
import { fakeCli, renderWith } from "../testing/harness";
import { GettingStartedCard, SessionTourOffer } from "./GettingStarted";

const STARTED: GettingStarted = { started: true, dismissed: false, sessionTour: "not_offered", scanned: false, toured: [] };
const SESSION = { session_id: "s1", session_ref: "sref1", tool: "claude-code", project_root: "/r/acme-api", updated_at: "2026-11-25T10:00:00Z", goal: { text: "Add retry with backoff", status: "active", revision: 1 }, active_constraints: 0, pending_extraction: false, pending_question: false };

describe("GettingStartedCard", () => {
  it("counts protected as done, gives the command that starts the agent, and holds the tour until a session shows up", () => {
    const actions = { onSessionTour: vi.fn(), onScan: vi.fn() };
    renderWith(<GettingStartedCard state={STARTED} protectedAgents={["claude-code"]} sessions={[]} actions={actions} />, fakeCli({}));
    const card = screen.getByRole("region", { name: "Getting Started" });
    expect(within(card).getByText("1 of 4")).toBeTruthy();
    expect(within(card).getByText("cd your-project && claude")).toBeTruthy();
    expect(within(card).getByText("Protect your agents").textContent).toContain(", done");
    expect(within(card).getByRole<HTMLButtonElement>("button", { name: "Show Me" }).disabled).toBe(true);
    fireEvent.click(within(card).getByRole("button", { name: "Scan" }));
    expect(actions.onScan).toHaveBeenCalledOnce();
  });

  it("opens the tour on the first session once there is one, and goes away once everything is done", () => {
    const actions = { onSessionTour: vi.fn(), onScan: vi.fn() };
    const { unmount } = renderWith(<GettingStartedCard state={STARTED} protectedAgents={["codex"]} sessions={[SESSION]} actions={actions} />, fakeCli({}));
    expect(screen.getByText("2 of 4")).toBeTruthy();
    expect(screen.queryByText("cd your-project && codex")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Show Me" }));
    expect(actions.onSessionTour).toHaveBeenCalledWith(SESSION);
    unmount();
    renderWith(<GettingStartedCard state={{ ...STARTED, sessionTour: "done", scanned: true }} protectedAgents={["codex"]} sessions={[SESSION]} actions={actions} />, fakeCli({}));
    expect(screen.queryByRole("region", { name: "Getting Started" })).toBeNull();
  });
});

describe("SessionTourOffer", () => {
  it("names the session it offers to tour, and answers Later or Show Me", () => {
    const onShow = vi.fn();
    const onLater = vi.fn();
    renderWith(<SessionTourOffer session={SESSION} onShow={onShow} onLater={onLater} />, fakeCli({}));
    const offer = screen.getByRole("region", { name: "Your first session" });
    expect(within(offer).getByText("Add retry with backoff")).toBeTruthy();
    expect(within(offer).getByText("acme-api")).toBeTruthy();
    fireEvent.click(within(offer).getByRole("button", { name: "Later" }));
    fireEvent.click(within(offer).getByRole("button", { name: "Show Me" }));
    expect(onLater).toHaveBeenCalledOnce();
    expect(onShow).toHaveBeenCalledOnce();
  });
});
