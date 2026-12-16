// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { fakeCli, renderWith } from "../testing/harness";
import { Badge } from "./parts";
import { ShellContext, type ShellApi, Toolbar, Window } from "./window";

afterEach(cleanup);

const classes = (el: Element | null | undefined) => (el?.getAttribute("class") ?? "").split(/\s+/).filter(Boolean);

const shell = (over: Partial<ShellApi> = {}): ShellApi => ({
  section: "sessions",
  navigate: vi.fn(),
  openSession: vi.fn(),
  openSettings: vi.fn(),
  openRule: vi.fn(),
  sidebarHidden: false,
  toggleSidebar: vi.fn(),
  guardLeave: vi.fn(),
  ...over,
});

describe("Toolbar", () => {
  it("is a 52px window-drag strip with the title in the heading font, truncated", () => {
    const { container } = render(<Toolbar title="Sessions" />);
    const bar = container.querySelector('[data-slot="toolbar"]')!;
    expect(bar.tagName).toBe("HEADER");
    // "deep": a press anywhere in the toolbar moves the window (the title included); its controls still click.
    expect(bar.getAttribute("data-tauri-drag-region")).toBe("deep");
    expect(classes(bar.firstElementChild)).toEqual(expect.arrayContaining(["h-13", "px-(--page-gutter)"]));
    const title = screen.getByRole("heading", { level: 1, name: "Sessions" });
    expect(classes(title)).toEqual(expect.arrayContaining(["font-heading", "truncate"]));
    expect(container.querySelector('[data-slot="toolbar-subtitle"]')).toBeNull();
    expect(screen.queryByRole("button", { name: "Back" })).toBeNull();
    expect(screen.queryByRole("tablist")).toBeNull();
  });

  it("leads with Back and an icon, holds a one-line muted subtitle, and puts the screen's controls at the trailing edge", () => {
    const onBack = vi.fn();
    const { container } = render(
      <Toolbar title="api" subtitle="Last activity 09:00" icon={<span data-testid="logo" />} onBack={onBack}>
        <Badge>Released</Badge>
      </Toolbar>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Back" }));
    expect(onBack).toHaveBeenCalledOnce();
    const subtitle = container.querySelector('[data-slot="toolbar-subtitle"]')!;
    expect(subtitle.textContent).toBe("Last activity 09:00");
    expect(classes(subtitle)).toEqual(expect.arrayContaining(["truncate", "text-xs", "text-muted-foreground"]));
    const row = container.querySelector('[data-slot="toolbar"]')!.firstElementChild!;
    const order = [...row.children].map((el) => (el.matches("button") ? "back" : el.getAttribute("data-testid") ?? (el.querySelector("h1") ? "title" : "trailing")));
    expect(order).toEqual(["back", "logo", "title", "trailing"]);
    expect(within(row.lastElementChild as HTMLElement).getByText("Released")).toBeTruthy();
  });

  it("puts a section's views on their own row of underline tabs under it", () => {
    const onChange = vi.fn();
    render(<Toolbar title="Protection" views={{ label: "Protection view", tabs: [["agents", "Agents"], ["scan", "Scan"], ["diagnostics", "Diagnostics"]], current: "agents", onChange }} />);
    const tabs = screen.getByRole("tablist", { name: "Protection view" });
    expect(within(tabs).getAllByRole("tab").map((t) => t.textContent)).toEqual(["Agents", "Scan", "Diagnostics"]);
    expect(within(tabs).getByRole("tab", { name: "Agents" }).getAttribute("aria-selected")).toBe("true");
    fireEvent.click(within(tabs).getByRole("tab", { name: "Scan" }));
    expect(onChange).toHaveBeenCalledWith("scan");
  });
});

describe("window permissions", () => {
  it("lets the main window's drag regions move it, and a double-click zoom it", async () => {
    const { readFileSync } = await import("node:fs");
    const { join } = await import("node:path");
    const capability = JSON.parse(readFileSync(join(process.cwd(), "src-tauri/capabilities/default.json"), "utf8")) as { windows: string[]; permissions: unknown[] };
    expect(capability.windows).toContain("main");
    expect(capability.permissions).toEqual(expect.arrayContaining(["core:window:allow-start-dragging", "core:window:allow-internal-toggle-maximize"]));
  });
});

describe("Window", () => {
  it("renders the toolbar, then the screen in a region that scrolls under it", () => {
    const { container } = render(<Window toolbar={<Toolbar title="Rules" />}><p>Body</p></Window>);
    const root = container.querySelector('[data-slot="window"]')!;
    expect(root.firstElementChild?.querySelector('[data-slot="toolbar"]')).not.toBeNull();
    const content = root.querySelector('[data-slot="window-content"]')!;
    expect(within(content as HTMLElement).getByText("Body")).toBeTruthy();
    expect(classes(content)).toEqual(expect.arrayContaining(["min-h-0", "flex-1", "overflow-auto"]));
  });

  it("offers Show Sidebar at the toolbar's leading edge, after the window controls, only while the sidebar is hidden", () => {
    const api = shell({ sidebarHidden: true });
    const { container, rerender } = renderWith(<ShellContext.Provider value={api}><Window toolbar={<Toolbar title="Rules" />}>x</Window></ShellContext.Provider>, fakeCli({}));
    const show = screen.getByRole("button", { name: "Show Sidebar" });
    expect(show.title).toBe("Show Sidebar (⌃⌘S)");
    const lead = show.parentElement!;
    // Room for the traffic lights the system draws over the window's corner.
    expect(classes(lead)).toContain("pl-20");
    expect(lead.getAttribute("data-tauri-drag-region")).toBe("deep");
    expect(lead.compareDocumentPosition(container.querySelector('[data-slot="toolbar"]')!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    fireEvent.click(show);
    expect(api.toggleSidebar).toHaveBeenCalledOnce();
    rerender(<ShellContext.Provider value={shell()}><Window toolbar={<Toolbar title="Rules" />}>x</Window></ShellContext.Provider>);
    expect(screen.queryByRole("button", { name: "Show Sidebar" })).toBeNull();
  });

  it("works outside the app window, as a screen's own test renders it", () => {
    render(<Window toolbar={<Toolbar title="Rules" />}>x</Window>);
    expect(screen.queryByRole("button", { name: "Show Sidebar" })).toBeNull();
  });
});
