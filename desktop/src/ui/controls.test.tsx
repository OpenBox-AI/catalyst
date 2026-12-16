// @vitest-environment jsdom
import { useState } from "react";
import { act, cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { PopUp, RowMenu, SearchField } from "./controls";

afterEach(() => {
  cleanup();
  vi.useRealTimers();
});

const classes = (el: Element | null | undefined) => (el?.getAttribute("class") ?? "").split(/\s+/).filter(Boolean);

/** Radix opens a pop-up or menu on a primary-button press. */
function press(trigger: HTMLElement) {
  fireEvent.pointerDown(trigger, { button: 0, ctrlKey: false, pointerType: "mouse" });
}

describe("SearchField", () => {
  it("is a search field named and labelled Search that ⌘F can find", () => {
    render(<SearchField value="" onChange={vi.fn()} />);
    const field = screen.getByRole("searchbox", { name: "Search" }) as HTMLInputElement;
    expect(field.placeholder).toBe("Search");
    expect(field.hasAttribute("data-search")).toBe(true);
  });

  it("reports what is typed once typing pauses for 250ms, not on every key", () => {
    vi.useFakeTimers();
    const onChange = vi.fn();
    render(<SearchField value="" onChange={onChange} />);
    const field = screen.getByRole("searchbox", { name: "Search" }) as HTMLInputElement;
    fireEvent.change(field, { target: { value: "gi" } });
    act(() => vi.advanceTimersByTime(100));
    fireEvent.change(field, { target: { value: "git" } });
    expect(field.value).toBe("git");
    act(() => vi.advanceTimersByTime(249));
    expect(onChange).not.toHaveBeenCalled();
    act(() => vi.advanceTimersByTime(1));
    expect(onChange).toHaveBeenCalledOnce();
    expect(onChange).toHaveBeenCalledWith("git");
  });

  it("clears at once, and follows a value the screen resets", () => {
    vi.useFakeTimers();
    function Host() {
      const [q, setQ] = useState("push");
      return (
        <>
          <SearchField value={q} onChange={setQ} />
          <span data-testid="q">{q}</span>
          <span role="button" tabIndex={0} onClick={() => setQ("")}>Reset</span>
        </>
      );
    }
    render(<Host />);
    const field = screen.getByRole("searchbox", { name: "Search" }) as HTMLInputElement;
    expect(field.value).toBe("push");
    fireEvent.change(field, { target: { value: "" } });
    expect(screen.getByTestId("q").textContent).toBe("");
    fireEvent.change(field, { target: { value: "x" } });
    act(() => vi.advanceTimersByTime(250));
    expect(screen.getByTestId("q").textContent).toBe("x");
    fireEvent.click(screen.getByRole("button", { name: "Reset" }));
    expect(field.value).toBe("");
  });

  it("is 224px wide, 128px in a narrow window, and folds to its magnifier there only when asked", () => {
    const { container, rerender } = render(<SearchField value="" onChange={vi.fn()} />);
    const box = () => container.firstElementChild;
    expect(classes(box())).toEqual(expect.arrayContaining(["w-56", "@max-window-narrow:w-32"]));
    rerender(<SearchField value="" onChange={vi.fn()} fold />);
    // Folded, the box is wide enough for the field itself (36px: its icon's 32px padding and its border,
    // with no right padding), so it never runs into the control beside it.
    expect(classes(box())).toEqual(expect.arrayContaining(["w-56", "@max-window-narrow:w-9", "@max-window-narrow:focus-within:w-40"]));
    expect(classes(container.querySelector("input"))).toContain("@max-window-narrow:not-focus:pr-0");
    // A folded field holding a search stays open, with its padding.
    rerender(<SearchField value="git" onChange={vi.fn()} fold />);
    expect(classes(box())).toContain("@max-window-narrow:w-40");
    expect(classes(container.querySelector("input"))).not.toContain("@max-window-narrow:not-focus:pr-0");
  });
});

describe("PopUp", () => {
  it("is a small pop-up button named by its label, showing the chosen item", () => {
    render(<PopUp label="Agent" value="codex" onChange={vi.fn()} items={[{ value: "all", label: "All Agents" }, { value: "codex", label: "Codex" }]} />);
    const trigger = screen.getByRole("combobox", { name: "Agent" });
    expect(trigger.textContent).toBe("Codex");
    expect(trigger.getAttribute("data-size")).toBe("sm");
  });

  it("reports a chosen item, and a last item after a separator calls onOther instead", () => {
    const onChange = vi.fn();
    const onOther = vi.fn();
    render(<PopUp label="Repository" value="api" onChange={onChange} items={["api", "web"]} other="Add Repository…" onOther={onOther} />);
    press(screen.getByRole("combobox", { name: "Repository" }));
    const list = screen.getByRole("listbox");
    expect(within(list).getAllByRole("option").map((o) => o.textContent)).toEqual(["api", "web", "Add Repository…"]);
    expect(list.querySelector('[data-slot="select-separator"]')).not.toBeNull();
    fireEvent.click(within(list).getByRole("option", { name: "web" }));
    expect(onChange).toHaveBeenCalledWith("web");
    press(screen.getByRole("combobox", { name: "Repository" }));
    fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "Add Repository…" }));
    expect(onOther).toHaveBeenCalledOnce();
    expect(onChange).toHaveBeenCalledTimes(1);
  });
});

describe("RowMenu", () => {
  it("is a ⋯ button whose menu holds actions, shortcuts, separators and destructive items", () => {
    const rename = vi.fn();
    const remove = vi.fn();
    const row = vi.fn();
    render(
      <div onClick={row}>
        <RowMenu label="Rule Actions" items={[{ label: "Rename…", shortcut: "⌘E", onSelect: rename }, { label: "Disabled", disabled: true }, "-", { label: "Delete…", destructive: true, onSelect: remove }]} />
      </div>,
    );
    const trigger = screen.getByRole("button", { name: "Rule Actions" });
    press(trigger);
    expect(row).not.toHaveBeenCalled();
    const menu = screen.getByRole("menu");
    const items = within(menu).getAllByRole("menuitem");
    expect(items.map((i) => i.textContent)).toEqual(["Rename…⌘E", "Disabled", "Delete…"]);
    expect(items[1]!.getAttribute("aria-disabled")).toBe("true");
    expect(items[2]!.getAttribute("data-variant")).toBe("destructive");
    expect(menu.querySelectorAll('[role="separator"]')).toHaveLength(1);
    fireEvent.click(items[2]!);
    expect(remove).toHaveBeenCalledOnce();
    expect(rename).not.toHaveBeenCalled();
  });

  it("is named More unless told otherwise", () => {
    render(<RowMenu items={[{ label: "Open" }]} />);
    expect(screen.getByRole("button", { name: "More" })).toBeTruthy();
  });
});
