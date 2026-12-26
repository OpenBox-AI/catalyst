// @vitest-environment jsdom
import { createElement as h } from "react";
import { cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { Input } from "@/components/ui/input";
import { Button } from "../ui/controls";
import { DataTable, Page } from "../ui/layout";
import { Drawer, Spinner, StepList, Tabs } from "../ui/parts";
import { Toolbar, Window } from "../ui/window";
import Overview from "../screens/Overview";
// Group C: the session screens whose own markup carries the timeline and row intents.
import Session from "../screens/Session";
import Sessions, { DEFAULT_SESSIONS_LIST_STATE } from "../screens/Sessions";
import SessionTimeline from "../screens/SessionTimeline";
import { doc, fakeCli, renderWith, sessionList } from "../testing/harness";
import { action, activityDoc, captured, listDoc, turn } from "../testing/timeline-documents";

// The window runs from 720px to full screen. Every intent is asserted on rendered markup: jsdom
// computes no Tailwind, so the utilities a part carries are its layout contract. The token behind the
// page gutter is pinned in design-system-conformance.test.ts; the save bar's gutter in
// Settings.test.tsx; the sidebar's icon rail in a narrow window in Shell.test.tsx.

const classes = (el: Element | null | undefined) => (el?.getAttribute("class") ?? "").split(/\s+/).filter(Boolean);
const noop = () => undefined;

afterEach(cleanup);

// Group C fixtures: one session row, and the CLI's own timeline documents.
const SESSION_ROW = {
  session_id: "s-1", session_ref: `sref1_${"c".repeat(64)}`, tool: "codex", project_root: "/work/project", updated_at: "2026-11-13T09:00:00Z",
  goal: { source: "cli", text: "Reflow in a narrow window", status: "active", revision: 1 },
  active_constraints: 1, pending_extraction: false, pending_question: false, recent_blocks: 0, drifted: false,
};
/** The session timeline with its one action open in the detail modal. */
async function timelineWithDetail() {
  const item = action(1, "2026-11-18T16:16:00Z", "Bash", '{"command":"ls"}', "ok");
  const list = listDoc([turn([item])], [item]), detail = activityDoc(item, { input: captured("x".repeat(4000)) });
  const base = `timeline --session-ref ${list.session_ref}`;
  renderWith(h(SessionTimeline, { sessionRef: list.session_ref, provider: "claude-code" }), fakeCli({
    [`${base} --from-end`]: { lines: [JSON.stringify(list)] },
    [`${base} --snapshot ${list.snapshot} --activity-id ${item.activity_id}`]: { lines: [JSON.stringify(detail)] },
  }));
  fireEvent.click(await screen.findByRole("button", { name: /Ran/ }));
  await screen.findByRole("heading", { name: "Input and output" });
}

describe("responsive desktop layout", () => {
  it("opens the timeline detail as a modal that fits the window and scrolls its own body", async () => {
    await timelineWithDetail();
    const detail = screen.getByRole("dialog", { name: "Bash" });
    // The same size and radius as the app's Modal, never taller than the window.
    expect(classes(detail)).toEqual(expect.arrayContaining(["sm:max-w-160", "max-h-11/12", "rounded-2xl", "flex", "flex-col", "overflow-hidden"]));
    // The header stays put while the body scrolls.
    const [header, body] = [...detail.children];
    expect(classes(header)).toEqual(expect.arrayContaining(["border-b", "px-6", "py-4"]));
    expect(classes(body)).toEqual(expect.arrayContaining(["overflow-y-auto", "p-6", "min-w-0"]));
    // Nothing borrowed from the Activity screen's rows.
    expect(classes(detail).filter((c) => c.startsWith("activity-"))).toEqual([]);
  });

  it("keeps the session's tabs and search in the toolbar, what to show above the log, and only the log's region scrolling", async () => {
    const item = action(1, "2026-11-18T16:16:00Z", "Bash", '{"command":"ls"}', "ok");
    const list = listDoc([turn([item])], [item]);
    renderWith(h(Session, { sessionRef: list.session_ref, entry: { ...SESSION_ROW, session_ref: list.session_ref }, initialTab: "timeline", onBack: noop }), fakeCli({
      [`session show --session-ref ${list.session_ref}`]: { lines: [doc({ ...SESSION_ROW, session_ref: list.session_ref, prompt_revision: 1, constraints: [] })] },
      [`timeline --session-ref ${list.session_ref} --from-end`]: { lines: [JSON.stringify(list)] },
    }));
    await screen.findByRole("button", { name: /Ran/ });
    // The toolbar sits above the window's scrolling content and holds the session's tabs and search; what to
    // show is chosen above the log itself.
    const toolbar = document.querySelector<HTMLElement>('[data-slot="toolbar"]')!;
    const content = document.querySelector<HTMLElement>('[data-slot="window-content"]')!;
    expect(content.contains(toolbar)).toBe(false);
    expect(toolbar.contains(screen.getByRole("tablist", { name: "Chat view" }))).toBe(true);
    expect(content.contains(screen.getByRole("radiogroup", { name: "Show" }))).toBe(true);
    expect(toolbar.contains(screen.getByRole("searchbox", { name: "Search this chat" }))).toBe(true);
    // Under it, only the timeline's own region scrolls.
    const timeline = content.querySelector<HTMLElement>('section[aria-label="Session activity timeline"]')!;
    expect(classes(timeline)).toEqual(expect.arrayContaining(["flex", "flex-col", "flex-1", "min-h-0"]));
    const filter = timeline.querySelector('[data-slot="timeline-filter"]')!;
    expect(classes(filter)).toContain("px-(--page-gutter)");
    expect(classes(filter.firstElementChild)).toContain("w-full");
    expect(classes(filter.firstElementChild).filter((c) => c.startsWith("max-w-"))).toEqual([]);
    const region = timeline.querySelector('[data-slot="timeline-scroll"]')!;
    expect(classes(region)).toEqual(expect.arrayContaining(["relative", "flex-1", "min-h-64", "overflow-y-auto", "px-(--page-gutter)"]));
    expect(region.contains(timeline.querySelector('[data-slot="timeline-panels"]'))).toBe(true);
  });

  it("fills the page content width with one conversation column and wraps long captured content", async () => {
    await timelineWithDetail();
    const timeline = document.querySelector<HTMLElement>('section[aria-label="Session activity timeline"]')!;
    // Text breaks between words: an inherited wrap-anywhere would shrink every row to one character wide.
    expect(classes(timeline)).toEqual(expect.arrayContaining(["@container", "min-w-0", "wrap-break-word"]));
    expect(classes(timeline)).not.toContain("wrap-anywhere");
    const panels = timeline.querySelector('[data-slot="timeline-panels"]');
    expect(classes(panels)).toContain("min-w-0");
    expect(classes(panels)).not.toContain("grid");
    const column = panels?.firstElementChild;
    expect(classes(column)).toEqual(expect.arrayContaining(["w-full", "min-w-0"]));
    expect(classes(column).filter((c) => c.startsWith("max-w-"))).toEqual([]);
    const captured = [...document.querySelectorAll('[data-slot="captured-content"]')];
    expect(captured.length).toBeGreaterThan(0);
    for (const block of captured) expect(classes(block)).toEqual(expect.arrayContaining(["max-w-full", "whitespace-pre-wrap", "wrap-anywhere"]));
    // The open detail never reflows the conversation: the column is the same one after it closes.
    fireEvent.click(screen.getByRole("button", { name: "Close detail" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    expect(panels?.firstElementChild).toBe(column);
  });

  it("stops content at the design system's container width while full-bleed bands keep their edges", () => {
    render(h(Window, {
      toolbar: h(Toolbar<"a" | "b">, { title: "Settings", views: { label: "Settings", tabs: [["a", "A"], ["b", "B"]], current: "a", onChange: noop } }),
      children: h(Page, { "aria-label": "Page body" }, "Body"),
    }));
    // Bands run edge to edge (no max width) and inset their content by the gutter.
    const toolbar = screen.getByRole("banner");
    // The toolbar's first row: the title's column sits directly in it.
    const titleRow = toolbar.firstElementChild!;
    expect(titleRow.contains(screen.getByRole("heading", { name: "Settings" }))).toBe(true);
    const tabList = screen.getByRole("tablist", { name: "Settings" });
    const page = screen.getByLabelText("Page body");
    for (const band of [titleRow, tabList, page]) {
      expect(classes(band)).toContain("px-(--page-gutter)");
      expect(classes(band).filter((c) => c.startsWith("max-w-"))).toEqual([]);
    }
    expect(classes(toolbar)).toEqual(expect.arrayContaining(["border-b", "bg-page"]));
    // The list grows to its tabs (its rule spans every tab) and never narrower than the band.
    expect(classes(tabList)).toEqual(expect.arrayContaining(["min-w-full", "border-b"]));
    // On a long page the toolbar and its tabs stay in reach: only the content under them scrolls.
    const content = page.closest<HTMLElement>('[data-slot="window-content"]')!;
    expect(classes(content)).toEqual(expect.arrayContaining(["min-h-0", "flex-1", "overflow-auto"]));
    expect(content.contains(toolbar)).toBe(false);
  });

  it("lays out Overview for the window's 720px to full-screen range", async () => {
    renderWith(h(Overview), fakeCli({}));
    // The figures four across, two by two below a medium window; the cards side by side at 3:2, one column below a medium window.
    const figures = (await screen.findByText("Active chats")).closest('[data-slot="tile"]')?.parentElement;
    expect(classes(figures)).toEqual(expect.arrayContaining(["grid", "grid-cols-4", "@max-window-medium:grid-cols-2"]));
    const cards = (await screen.findByRole("heading", { name: "Recent chats" })).closest('[data-slot="card"]')?.parentElement?.parentElement;
    expect(classes(cards)).toEqual(expect.arrayContaining(["grid", "grid-cols-[minmax(0,3fr)_minmax(0,2fr)]", "@max-window-medium:grid-cols-1", "items-start"]));

    // Tabs never grow into the space the page body needs.
    const { container } = render(h(Tabs<"a">, { label: "View", tabs: [["a", "A"]], current: "a", onChange: noop }));
    expect(classes(container.firstElementChild)).toContain("flex-none");
  });

  it("scrolls a wide table sideways inside its container, and keeps a session row to one line in a narrow window", async () => {
    render(h(DataTable, { "aria-label": "Rows" }, h("tbody", null, h("tr", null, h("td", null, "Cell")))));
    const table = screen.getByRole("table", { name: "Rows" });
    expect(classes(table.parentElement)).toEqual(expect.arrayContaining(["w-full", "overflow-x-auto"]));
    expect(classes(table)).toContain("[&_td]:whitespace-normal");

    // Project labels and session goals truncate separately in the explorer.
    renderWith(h(Sessions, { state: DEFAULT_SESSIONS_LIST_STATE, onStateChange: noop, onOpen: noop }), fakeCli({ "session list": sessionList([SESSION_ROW]) }));
    const projects = within(screen.getByRole("navigation", { name: "Projects" }));
    const goal = await projects.findByText("Reflow in a narrow window");
    const row = goal.closest<HTMLElement>("[data-session-row]")!;
    // The row shares its line with the subagent disclosure, and fills the rest of it; min-w-0 lets its
    // text truncate instead of widening the explorer.
    expect(classes(row.parentElement)).toEqual(expect.arrayContaining(["flex", "min-w-0"]));
    expect(classes(row)).toEqual(expect.arrayContaining(["flex-1", "min-w-0"]));
    expect(classes(goal)).toEqual(expect.arrayContaining(["block", "truncate"]));
    expect(classes(projects.getByText("project"))).toContain("truncate");
    expect(classes(row.querySelector("time"))).toContain("tabular-nums");
    expect(classes(row.querySelector("time")!.parentElement)).toContain("truncate");
  });

  it("sizes a control beside a text field to the field's height, and removes nonessential motion", () => {
    render(h("div", null, h(Button, null, "Search"), h(Button, { size: "sm" }, "Small"), h(Input, { "aria-label": "Query" })));
    const height = (el: Element) => classes(el).find((c) => /^h-\d+$/.test(c));
    const md = screen.getByRole("button", { name: "Search" });
    expect(md.getAttribute("data-size")).toBe("default");
    expect(height(md)).toBe(height(screen.getByRole("textbox", { name: "Query" })));
    expect(screen.getByRole("button", { name: "Small" }).getAttribute("data-size")).toBe("sm");
    cleanup();

    // The kit's spinners and the drawer stop moving when the system asks for reduced motion.
    const { container } = render(h("div", null,
      h(Spinner),
      h(StepList, { events: [{ schema_version: 1, event: "step", name: "Install", status: "running" }] }),
    ));
    expect(classes(container.querySelector("svg"))).toContain("motion-reduce:animate-none");
    expect(classes(container.querySelector('[data-status="running"] span svg'))).toContain("motion-reduce:animate-none");
    render(h(Drawer, { label: "Rule", head: "Editing", onClose: noop, children: "Body" }));
    expect(classes(screen.getByRole("dialog", { name: "Rule" }))).toEqual(expect.arrayContaining(["motion-reduce:data-[state=open]:animate-none", "motion-reduce:data-[state=closed]:animate-none"]));
  });
});
