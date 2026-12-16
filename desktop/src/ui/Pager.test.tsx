// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { PageInfo } from "../cli/types";
import { Paged, Pager, PagerBar } from "./Pager";

const info = (number: number, pages: number, total = pages * 10): PageInfo => ({ number, size: 10, total, pages, as_of: "2026-11-11T09:30:00Z" });

/** The numbered buttons and gaps, in order, as the user reads them. */
function strip(): string[] {
  const nav = screen.getByRole("navigation", { name: "Pages" });
  return Array.from(nav.querySelectorAll("li")).map((li) => li.textContent ?? "");
}

afterEach(cleanup);

describe("Pager", () => {
  it("renders nothing for a single page", () => {
    const { container } = render(<Pager page={info(1, 1, 4)} onPage={vi.fn()} />);
    expect(container.innerHTML).toBe("");
    expect(screen.queryByRole("navigation")).toBeNull();
  });

  it("shows every page when there are few", () => {
    render(<Pager page={info(2, 3, 27)} onPage={vi.fn()} />);
    expect(strip()).toEqual(["1", "2", "3"]);
    expect(screen.getByRole("button", { name: "2" }).getAttribute("aria-current")).toBe("page");
    expect(screen.getByRole("button", { name: "1" }).getAttribute("aria-current")).toBeNull();
    expect(screen.getByText("Page 2 of 3 · 27 items")).toBeTruthy();
  });

  it("shows the first, the last and two either side of the current page, with gaps", () => {
    render(<Pager page={info(10, 20)} onPage={vi.fn()} />);
    expect(strip()).toEqual(["1", "…", "8", "9", "10", "11", "12", "…", "20"]);
    const nav = screen.getByRole("navigation", { name: "Pages" });
    const numbers = within(nav)
      .getAllByRole("button")
      .filter((b) => /^\d+$/.test(b.textContent ?? ""));
    expect(numbers).toHaveLength(7);
  });

  it("keeps the strip short at either end", () => {
    render(<Pager page={info(1, 20)} onPage={vi.fn()} />);
    expect(strip()).toEqual(["1", "2", "3", "…", "20"]);
    cleanup();
    render(<Pager page={info(20, 20)} onPage={vi.fn()} />);
    expect(strip()).toEqual(["1", "…", "18", "19", "20"]);
  });

  it("goes to the next, previous and a chosen page", () => {
    const onPage = vi.fn();
    render(<Pager page={info(10, 20)} onPage={onPage} />);
    fireEvent.click(screen.getByRole("button", { name: "Next" }));
    expect(onPage).toHaveBeenLastCalledWith(11);
    fireEvent.click(screen.getByRole("button", { name: "Previous" }));
    expect(onPage).toHaveBeenLastCalledWith(9);
    fireEvent.click(screen.getByRole("button", { name: "20" }));
    expect(onPage).toHaveBeenLastCalledWith(20);
  });

  it("disables Previous on the first page and Next on the last", () => {
    const onPage = vi.fn();
    render(<Pager page={info(1, 3)} onPage={onPage} />);
    const prev = screen.getByRole("button", { name: "Previous" }) as HTMLButtonElement;
    expect(prev.disabled).toBe(true);
    fireEvent.click(prev);
    expect(onPage).not.toHaveBeenCalled();
    expect((screen.getByRole("button", { name: "Next" }) as HTMLButtonElement).disabled).toBe(false);
    cleanup();
    render(<Pager page={info(3, 3)} onPage={onPage} />);
    expect((screen.getByRole("button", { name: "Next" }) as HTMLButtonElement).disabled).toBe(true);
    expect((screen.getByRole("button", { name: "Previous" }) as HTMLButtonElement).disabled).toBe(false);
  });
});

describe("Pager without its summary", () => {
  it("leaves out the 'Page 1 of 3 · 27 items' line and keeps the page buttons", () => {
    render(<Pager page={info(1, 3, 27)} onPage={vi.fn()} summary={false} />);
    expect(screen.queryByText(/Page 1 of 3/)).toBeNull();
    expect(strip()).toEqual(["1", "2", "3"]);
  });
});

describe("PagerBar", () => {
  it("shows nothing for a list that fits on the smallest page", () => {
    const { container } = render(<PagerBar page={{ ...info(1, 1, 10), size: 10 }} onPage={vi.fn()} onSize={vi.fn()} />);
    expect(container.innerHTML).toBe("");
  });

  it("holds the page buttons without the summary line, and a rows-per-page pop-up at the trailing edge", () => {
    const onSize = vi.fn();
    render(<PagerBar page={info(1, 3, 27)} onPage={vi.fn()} onSize={onSize} />);
    expect(strip()).toEqual(["1", "2", "3"]);
    expect(screen.queryByText(/Page 1 of 3/)).toBeNull();
    const size = screen.getByRole("combobox", { name: "Rows per page" });
    expect(size.textContent).toBe("10 per page");
    fireEvent.pointerDown(size, { button: 0, ctrlKey: false, pointerType: "mouse" });
    const options = within(screen.getByRole("listbox")).getAllByRole("option");
    expect(options.map((o) => o.textContent)).toEqual(["10 per page", "25 per page", "50 per page"]);
    fireEvent.click(options[1]!);
    expect(onSize).toHaveBeenCalledWith(25);
  });

  it("says how many items there are when a larger page holds them all", () => {
    render(<PagerBar page={{ number: 1, size: 25, total: 18, pages: 1, as_of: "" }} onPage={vi.fn()} onSize={vi.fn()} />);
    expect(screen.queryByRole("navigation", { name: "Pages" })).toBeNull();
    expect(screen.getByText("18 items")).toBeTruthy();
    expect(screen.getByRole("combobox", { name: "Rows per page" }).textContent).toBe("25 per page");
  });
});

describe("usePaged and Paged", () => {
  const rows = (n: number) => Array.from({ length: n }, (_, i) => `row ${i + 1}`);
  // Paged renders the page of rows, then the pager bar after them, as a Card's children.
  function List({ items, resetKey }: { items: string[]; resetKey?: unknown }) {
    return <div role="region" aria-label="Rows"><Paged rows={items} resetKey={resetKey}>{(shown) => shown.map((r) => <p key={r} data-row="">{r}</p>)}</Paged></div>;
  }
  const shown = () => [...screen.getByRole("region", { name: "Rows" }).querySelectorAll("[data-row]")].map((p) => p.textContent);

  it("shows 10 rows a page by default, and no pager for 10 or fewer", () => {
    const { rerender } = render(<List items={rows(10)} />);
    expect(shown()).toHaveLength(10);
    expect(screen.queryByRole("navigation", { name: "Pages" })).toBeNull();
    expect(screen.queryByRole("combobox", { name: "Rows per page" })).toBeNull();
    rerender(<List items={rows(23)} />);
    expect(shown()).toEqual(rows(10));
    fireEvent.click(screen.getByRole("button", { name: "3" }));
    expect(shown()).toEqual(["row 21", "row 22", "row 23"]);
  });

  it("goes back to page 1 when the filter or search changes, and when the page size does", () => {
    const { rerender } = render(<List items={rows(40)} resetKey={["all", ""]} />);
    fireEvent.click(screen.getByRole("button", { name: "Next" }));
    expect(shown()[0]).toBe("row 11");
    rerender(<List items={rows(40)} resetKey={["all", ""]} />);
    expect(shown()[0]).toBe("row 11");
    rerender(<List items={rows(40)} resetKey={["all", "git"]} />);
    expect(shown()[0]).toBe("row 1");
    fireEvent.click(screen.getByRole("button", { name: "2" }));
    fireEvent.pointerDown(screen.getByRole("combobox", { name: "Rows per page" }), { button: 0, ctrlKey: false, pointerType: "mouse" });
    fireEvent.click(within(screen.getByRole("listbox")).getByRole("option", { name: "25 per page" }));
    expect(shown()).toEqual(rows(25));
  });

  it("stays on the last page that still exists when rows go away", () => {
    const { rerender } = render(<List items={rows(25)} />);
    fireEvent.click(screen.getByRole("button", { name: "3" }));
    rerender(<List items={rows(15)} />);
    expect(shown()).toEqual(["row 11", "row 12", "row 13", "row 14", "row 15"]);
  });
});
