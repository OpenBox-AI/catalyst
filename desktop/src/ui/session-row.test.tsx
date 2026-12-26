// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { SessionListEntry } from "../cli/types";
import { SessionRow } from "./session-row";

afterEach(cleanup);

const session = (over: Partial<SessionListEntry> = {}): SessionListEntry => ({
  session_id: "s1",
  session_ref: "sref1_x",
  tool: "codex",
  project_root: "/Users/dev/code/api",
  updated_at: "2026-11-20T09:00:00Z",
  goal: { text: "Fix login\nand the session tests", status: "active", revision: 1 },
  active_constraints: 2,
  pending_extraction: false,
  pending_question: false,
  ...over,
});

const classes = (el: Element | null | undefined) => (el?.getAttribute("class") ?? "").split(/\s+/).filter(Boolean);

describe("SessionRow", () => {
  it("shows the agent's mark, the goal's first line with the whole goal as its tooltip, and project · agent · Active under it", () => {
    const { container } = render(<SessionRow session={session()} onOpen={vi.fn()} />);
    const row = container.querySelector("[data-session-row]")!;
    expect(classes(row.querySelector('[aria-hidden="true"]'))).toContain("size-9");
    const goal = screen.getByText("Fix login");
    expect(goal.getAttribute("title")).toBe("Fix login\nand the session tests");
    expect(classes(goal)).toContain("truncate");
    expect(row.textContent).toContain("api · Codex · Active");
    expect(screen.getByText("On track")).toBeTruthy();
    // Goal and project are the developer's own words, marked for the word meter.
    expect([...row.querySelectorAll("[data-user-content]")].map((el) => el.textContent)).toEqual(["Fix login", "api"]);
  });

  it("says Goal not read yet when there is none", () => {
    render(<SessionRow session={session({ goal: { text: "", status: "active", revision: 0 } })} onOpen={vi.fn()} />);
    expect(screen.getByText("Goal not read yet")).toBeTruthy();
  });

  it("badges the state, and shows the time once the session is no longer active", () => {
    const { container, rerender } = render(<SessionRow session={session({ pending_question: true })} onOpen={vi.fn()} />);
    expect(screen.getByText("Waiting for you")).toBeTruthy();
    expect(container.querySelector("time")).toBeNull();
    rerender(<SessionRow session={session({ goal: { text: "Fix login", status: "complete", revision: 1 } })} onOpen={vi.fn()} />);
    expect(screen.getByText("Done")).toBeTruthy();
    expect(container.querySelector("time")!.getAttribute("dateTime")).toBe("2026-11-20T09:00:00Z");
  });

  it("opens the session from Open, or a click or Return anywhere on the row, once each", () => {
    const onOpen = vi.fn();
    const { container } = render(<SessionRow session={session()} onOpen={onOpen} />);
    fireEvent.click(screen.getByRole("button", { name: "Open Fix login" }));
    expect(onOpen).toHaveBeenCalledTimes(1);
    const row = container.querySelector("[data-session-row]")!;
    fireEvent.click(row);
    fireEvent.keyDown(row, { key: "Enter" });
    expect(onOpen).toHaveBeenCalledTimes(3);
  });
});
