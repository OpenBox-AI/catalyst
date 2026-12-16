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
  it("shows the agent's small logo, the goal's first line with the whole goal as its tooltip, and the project and rules under it", () => {
    const { container } = render(<SessionRow session={session()} onOpen={vi.fn()} />);
    const row = container.querySelector("[data-session-row]")!;
    expect(row).not.toBeNull();
    const logo = row.querySelector('[aria-hidden="true"]');
    expect(classes(logo)).toContain("size-7");
    const goal = screen.getByText("Fix login");
    expect(goal.getAttribute("title")).toBe("Fix login\nand the session tests");
    expect(classes(goal)).toContain("truncate");
    expect(row.textContent).toContain("api, Codex · 2 rules");
    // The agent's name is for VoiceOver only; the logo shows it on screen.
    expect(classes(screen.getByText(", Codex"))).toContain("sr-only");
    // Goal and project are the developer's own words, marked for the word meter.
    expect([...row.querySelectorAll("[data-user-content]")].map((el) => el.textContent)).toEqual(["Fix login", "api"]);
  });

  it("says No goal yet, one rule in the singular, and nothing about rules when there are none", () => {
    const { container, rerender } = render(<SessionRow session={session({ goal: { text: "", status: "active", revision: 0 }, active_constraints: 1 })} onOpen={vi.fn()} />);
    expect(screen.getByText("No goal yet")).toBeTruthy();
    expect(container.textContent).toContain("· 1 rule");
    expect(container.textContent).not.toContain("1 rules");
    rerender(<SessionRow session={session({ active_constraints: 0 })} onOpen={vi.fn()} />);
    expect(container.textContent).not.toContain("rule");
  });

  it("badges only a state that is not the default, then the time, right-aligned in tabular figures", () => {
    const { container, rerender } = render(<SessionRow session={session()} onOpen={vi.fn()} />);
    expect(container.querySelector('[data-slot="badge"]')).toBeNull();
    const time = container.querySelector("time")!;
    expect(time.getAttribute("dateTime")).toBe("2026-11-20T09:00:00Z");
    expect(classes(time)).toEqual(expect.arrayContaining(["w-16", "text-right", "tabular-nums"]));
    rerender(<SessionRow session={session({ pending_question: true })} onOpen={vi.fn()} />);
    expect(screen.getByText("Waiting on You")).toBeTruthy();
  });

  it("opens the session on a click or Return anywhere on the row", () => {
    const onOpen = vi.fn();
    render(<SessionRow session={session()} onOpen={onOpen} />);
    const row = screen.getByRole("button", { name: /Fix login/ });
    fireEvent.click(row);
    fireEvent.keyDown(row, { key: "Enter" });
    expect(onOpen).toHaveBeenCalledTimes(2);
  });
});
