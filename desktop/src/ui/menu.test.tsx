// @vitest-environment jsdom
import { type ReactNode, useState } from "react";
import { act, cleanup, render } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { MenuHubContext, type MenuStatePart, createMenuHub, shortcutCommand, useMenuCommand, useMenuState } from "./menu";

afterEach(cleanup);

function setup() {
  const published: MenuStatePart[] = [];
  const hub = createMenuHub((part) => published.push(part));
  const wrap = (ui: ReactNode) => <MenuHubContext.Provider value={hub}>{ui}</MenuHubContext.Provider>;
  return { hub, published, wrap };
}

function Listener({ id, onCommand }: { id: string; onCommand: (arg: string) => void }) {
  useMenuCommand(id, onCommand);
  return null;
}

describe("useMenuCommand", () => {
  it("hands a screen the menu ids it owns, exactly, or every id under a prefix with the rest of the id", () => {
    const { hub, wrap } = setup();
    const release = vi.fn();
    const column = vi.fn();
    render(wrap(<><Listener id="session:release" onCommand={release} /><Listener id="finops-column:" onCommand={column} /></>));
    act(() => hub.dispatch("session:release"));
    act(() => hub.dispatch("finops-column:Cache Hits"));
    act(() => hub.dispatch("session:edit-goal"));
    expect(release).toHaveBeenCalledExactlyOnceWith("");
    expect(column).toHaveBeenCalledExactlyOnceWith("Cache Hits");
  });

  it("stops listening when the screen goes, and always calls the screen's latest handler", () => {
    const { hub, wrap } = setup();
    const first = vi.fn();
    const second = vi.fn();
    const view = render(wrap(<Listener id="recheck-rules" onCommand={first} />));
    view.rerender(wrap(<Listener id="recheck-rules" onCommand={second} />));
    act(() => hub.dispatch("recheck-rules"));
    expect(first).not.toHaveBeenCalled();
    expect(second).toHaveBeenCalledOnce();
    view.unmount();
    act(() => hub.dispatch("recheck-rules"));
    expect(second).toHaveBeenCalledOnce();
  });

  it("keeps a command no screen took yet for the screen that opens next, once, unless the window moves on", () => {
    const { hub, wrap } = setup();
    const newRule = vi.fn();
    act(() => hub.dispatch("new-rule"));
    const view = render(wrap(<Listener id="new-rule" onCommand={newRule} />));
    expect(newRule).toHaveBeenCalledOnce();
    view.unmount();
    render(wrap(<Listener id="new-rule" onCommand={newRule} />));
    expect(newRule).toHaveBeenCalledOnce();
    cleanup();
    act(() => hub.dispatch("new-rule"));
    hub.clearPending();
    render(wrap(<Listener id="new-rule" onCommand={newRule} />));
    expect(newRule).toHaveBeenCalledOnce();
  });

  it("does nothing outside the app window", () => {
    expect(() => render(<Listener id="new-rule" onCommand={vi.fn()} />)).not.toThrow();
  });
});

describe("useMenuState", () => {
  it("publishes what a screen tells the menu, and takes it back when the screen goes", () => {
    const { published, wrap } = setup();
    function FinOps({ columns }: { columns: { name: string; checked: boolean }[] }) {
      useMenuState({ finopsColumns: columns });
      return null;
    }
    const view = render(wrap(<FinOps columns={[{ name: "Commits", checked: true }]} />));
    expect(published.at(-1)).toEqual({ finopsColumns: [{ name: "Commits", checked: true }] });
    const count = published.length;
    // The same columns again, as a new array, are not a change.
    view.rerender(wrap(<FinOps columns={[{ name: "Commits", checked: true }]} />));
    expect(published).toHaveLength(count);
    view.rerender(wrap(<FinOps columns={[{ name: "Commits", checked: false }]} />));
    expect(published.at(-1)).toEqual({ finopsColumns: [{ name: "Commits", checked: false }] });
    view.unmount();
    expect(published.at(-1)).toEqual({});
  });

  it("merges what two parts of the window publish", () => {
    const { published, wrap } = setup();
    function Part({ part }: { part: MenuStatePart }) {
      useMenuState(part);
      return null;
    }
    function Both() {
      const [released] = useState(true);
      return <><Part part={{ sessionOpen: true }} /><Part part={{ sessionReleased: released }} /></>;
    }
    render(wrap(<Both />));
    expect(published.at(-1)).toEqual({ sessionOpen: true, sessionReleased: true });
  });
});

describe("shortcutCommand", () => {
  const key = (k: string, mods: Partial<Record<"metaKey" | "ctrlKey" | "altKey" | "shiftKey", boolean>> = {}) => shortcutCommand({ key: k, metaKey: false, ctrlKey: false, altKey: false, shiftKey: false, ...mods });

  it("maps the menu's shortcuts to its ids, for a window with no native menu", () => {
    expect(["1", "2", "3", "4", "5", "6", "7", "8", "9", "0"].map((n) => key(n, { metaKey: true }))).toEqual([
      "section:overview", "section:attention", "section:sessions", "section:activity", "section:finops", "section:rules", "section:protection", "section:resources", "section:storage", "section:vault",
    ]);
    expect(key(",", { metaKey: true })).toBe("settings");
    expect(key("f", { metaKey: true })).toBe("find");
    expect(key("r", { metaKey: true })).toBe("refresh");
    expect(key("n", { metaKey: true })).toBe("new-rule");
    expect(key("o", { metaKey: true })).toBe("choose-repository");
    expect(key("s", { metaKey: true, ctrlKey: true })).toBe("toggle-sidebar");
    expect(key("S", { metaKey: true, ctrlKey: true })).toBe("toggle-sidebar");
  });

  it("leaves every other key alone", () => {
    expect(key("1")).toBeNull();
    expect(key("s", { metaKey: true })).toBeNull();
    expect(key("f", { metaKey: true, ctrlKey: true })).toBeNull();
    expect(key("n", { metaKey: true, shiftKey: true })).toBeNull();
    expect(key("r", { metaKey: true, altKey: true })).toBeNull();
    expect(key("c", { metaKey: true })).toBeNull();
  });
});
