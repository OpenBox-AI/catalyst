// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";
import { CardBody, DataTable, FormActions, KeyValue, ListRow, Note, OPENS, Page, Row, SettingRow, Stack, Sub, metricRow, opens } from "./layout";

// The layout kit is presentational, so beyond children and ARIA pass-through its contract is the
// utilities it carries: jsdom computes no Tailwind, and these are what every migrated screen relies on.

afterEach(cleanup);

const classes = (el: Element | null | undefined) => (el?.getAttribute("class") ?? "").split(/\s+/).filter(Boolean);

describe("Page", () => {
  it("is the main column: page gutter, top and bottom padding, a stack gap", () => {
    render(<Page aria-label="Rules page"><p>Body</p></Page>);
    const page = screen.getByLabelText("Rules page");
    expect(classes(page)).toEqual(expect.arrayContaining(["flex", "flex-1", "flex-col", "gap-4", "px-(--page-gutter)", "pt-6", "pb-10"]));
    expect(within(page).getByText("Body")).toBeTruthy();
  });

  it("takes a gap and a className", () => {
    render(<Page gap="lg" className="extra" data-testid="page" />);
    expect(classes(screen.getByTestId("page"))).toEqual(expect.arrayContaining(["gap-6", "extra"]));
    expect(classes(screen.getByTestId("page"))).not.toContain("gap-4");
  });
});

describe("Stack and Row", () => {
  it("stacks children with a small, medium (default) or large gap", () => {
    render(<><Stack data-testid="md" /><Stack gap="sm" data-testid="sm" /><Stack gap="lg" data-testid="lg" className="extra" /></>);
    expect(classes(screen.getByTestId("md"))).toEqual(["flex", "flex-col", "gap-4"]);
    expect(classes(screen.getByTestId("sm"))).toEqual(["flex", "flex-col", "gap-2"]);
    expect(classes(screen.getByTestId("lg"))).toEqual(["flex", "flex-col", "gap-6", "extra"]);
  });

  it("lays children in a centred row that can wrap and justify", () => {
    render(<><Row data-testid="plain" /><Row wrap justify="end" data-testid="end" /><Row justify="between" data-testid="between" role="group" aria-label="Filters" /></>);
    expect(classes(screen.getByTestId("plain"))).toEqual(["flex", "items-center", "gap-3"]);
    expect(classes(screen.getByTestId("end"))).toEqual(expect.arrayContaining(["flex-wrap", "justify-end"]));
    expect(classes(screen.getByRole("group", { name: "Filters" }))).toContain("justify-between");
  });
});

describe("CardBody", () => {
  it("is a card's padded content slot", () => {
    render(<CardBody data-testid="body">Body</CardBody>);
    const body = screen.getByTestId("body");
    expect(body.getAttribute("data-slot")).toBe("card-content");
    expect(classes(body)).toEqual(expect.arrayContaining(["px-6", "py-4"]));
  });
});

describe("SettingRow", () => {
  it("shows a title, description and meta on the left and the control on the right", () => {
    render(
      <SettingRow title="Save command text" description="Kept with findings, secrets removed." meta={<span>Applies next action</span>} control={<button>Toggle</button>} aria-label="Save command text setting">
        <p>Extra line</p>
      </SettingRow>,
    );
    const row = screen.getByLabelText("Save command text setting");
    expect(classes(row)).toEqual(expect.arrayContaining(["flex", "items-start", "border-b", "last:border-b-0", "px-6", "py-4"]));
    expect(classes(within(row).getByText("Save command text"))).toContain("font-medium");
    expect(classes(within(row).getByText("Kept with findings, secrets removed."))).toEqual(expect.arrayContaining(["text-xs", "text-muted-foreground"]));
    expect(row.querySelector("code")).toBeNull();
    expect(within(row).getByText("Applies next action")).toBeTruthy();
    expect(within(row).getByText("Extra line")).toBeTruthy();
    // The control comes last, after the text column.
    expect(row.lastElementChild?.contains(within(row).getByRole("button", { name: "Toggle" }))).toBe(true);
  });

  it("renders only what it is given", () => {
    render(<SettingRow title="Mode" data-testid="row" />);
    const row = screen.getByTestId("row");
    expect(row.querySelector("code")).toBeNull();
    expect(row.children).toHaveLength(1);
  });

  it("puts an optional icon before the text column", () => {
    render(<SettingRow data-testid="row" icon={<span data-testid="icon" />} title="Uninstall OpenBox" control={<button>Uninstall…</button>} />);
    const row = screen.getByTestId("row");
    expect(row.children).toHaveLength(3);
    expect(row.firstElementChild?.contains(screen.getByTestId("icon"))).toBe(true);
    expect(classes(row.firstElementChild)).toContain("flex-none");
  });
});

describe("ListRow", () => {
  it("shows a status mark, a title, detail lines and actions, dividing itself from the next row", () => {
    render(
      <ListRow data-testid="row" data-severity="warn" mark="!" tone="warn" title="Hooks are stale" actions={<button>Fix</button>}>
        <div>Re-run setup</div>
        <div>Second line</div>
      </ListRow>,
    );
    const row = screen.getByTestId("row");
    expect(row.getAttribute("data-severity")).toBe("warn");
    expect(classes(row)).toEqual(expect.arrayContaining(["border-b", "last:border-b-0", "px-6", "py-4"]));
    const mark = within(row).getByText("!");
    expect(mark.getAttribute("aria-hidden")).toBe("true");
    expect(classes(mark)).toEqual(expect.arrayContaining(["rounded-full", "bg-tint-warning"]));
    expect(classes(within(row).getByText("Hooks are stale"))).toContain("font-medium");
    expect(classes(within(row).getByText("Re-run setup").parentElement)).toEqual(expect.arrayContaining(["text-xs", "text-muted-foreground"]));
    expect(row.lastElementChild?.contains(within(row).getByRole("button", { name: "Fix" }))).toBe(true);
  });

  it("tints its mark per tone", () => {
    const { container } = render(<>{(["ok", "warn", "error", "info"] as const).map((tone) => <ListRow key={tone} mark="•" tone={tone} title={tone} />)}</>);
    const tints = [...container.querySelectorAll('[aria-hidden="true"]')].map((m) => classes(m).find((c) => c.startsWith("bg-tint-")));
    expect(tints).toEqual(["bg-tint-success", "bg-tint-warning", "bg-tint-error", "bg-tint-brand"]);
  });
});

describe("Sub", () => {
  it("is a secondary line under a cell's main text, and takes a className", () => {
    render(<Sub className="font-mono">question-1</Sub>);
    const sub = screen.getByText("question-1");
    expect(sub.tagName).toBe("SPAN");
    expect(classes(sub)).toEqual(expect.arrayContaining(["block", "text-xs", "text-muted-foreground", "font-mono"]));
  });
});

describe("KeyValue", () => {
  it("is a definition list of label and value pairs, values wrapping anywhere", () => {
    render(<KeyValue aria-label="Rule details" items={[{ label: "Rule key", value: "secrets.block", mono: true }, { label: "Scope", value: "Repository" }]} />);
    const list = screen.getByLabelText("Rule details");
    expect(list.tagName).toBe("DL");
    expect([...list.querySelectorAll("dt")].map((dt) => dt.textContent)).toEqual(["Rule key", "Scope"]);
    const values = [...list.querySelectorAll("dd")];
    expect(values.map((dd) => dd.textContent)).toEqual(["secrets.block", "Repository"]);
    expect(classes(values[0])).toEqual(expect.arrayContaining(["font-mono", "wrap-anywhere", "min-w-0"]));
    expect(classes(values[1])).not.toContain("font-mono");
    // Prose breaks between words: wrapping anywhere would let a table squeeze it a letter a line.
    expect(classes(values[1])).toContain("wrap-break-word");
    expect(classes(values[1])).not.toContain("wrap-anywhere");
  });

  it("stacks each label above its value while the box is narrow", () => {
    render(<KeyValue aria-label="Rule details" items={[{ label: "Rule ID", value: "secret_in_tool_call/unscanned", mono: true }]} />);
    const list = screen.getByLabelText("Rule details");
    expect(classes(list)).toContain("@container");
    const row = list.querySelector("dl > div") as HTMLElement;
    expect(classes(row)).toEqual(expect.arrayContaining(["flex-col", "@sm:flex-row"]));
    expect(classes(list.querySelector("dt") as HTMLElement)).toEqual(expect.arrayContaining(["@sm:w-32"]));
  });

  it("drops its box in the plain variant", () => {
    render(<KeyValue variant="plain" aria-label="Facts" items={[{ label: "Action", value: "Bash" }]} />);
    const list = screen.getByLabelText("Facts");
    expect(classes(list).filter((c) => /^(border|bg-|p-|rounded)/.test(c))).toEqual([]);
    expect(classes(list)).toEqual(expect.arrayContaining(["gap-y-2"]));
  });

  it("sizes the plain variant's labels to their text so a narrow card keeps whole words in its values", () => {
    render(<KeyValue variant="plain" aria-label="Facts" items={[{ label: "Re-reading", value: "Not recorded" }, { label: "Rework", value: "No labelled work yet" }]} />);
    const list = screen.getByLabelText("Facts");
    // One grid for every row keeps the values aligned; a fixed label column left a 236px card 48px for its values.
    expect(classes(list)).toEqual(expect.arrayContaining(["grid", "grid-cols-[max-content_minmax(0,1fr)]"]));
    expect([...list.querySelectorAll("dt")].flatMap(classes).filter((c) => /^w-/.test(c))).toEqual([]);
    expect([...list.querySelectorAll("dl > div")].every((row) => classes(row).includes("contents"))).toBe(true);
  });
});

describe("DataTable", () => {
  it("is a shadcn table in a horizontally scrollable container with the design system's header and cell insets", () => {
    render(
      <DataTable aria-label="Findings">
        <TableHeader><TableRow><TableHead>Verdict</TableHead></TableRow></TableHeader>
        <TableBody><TableRow><TableCell>BLOCK</TableCell></TableRow></TableBody>
      </DataTable>,
    );
    const table = screen.getByRole("table", { name: "Findings" });
    expect(table.getAttribute("data-slot")).toBe("table");
    expect(classes(table.parentElement)).toContain("overflow-x-auto");
    expect(classes(table)).toEqual(expect.arrayContaining(["[&_th]:bg-secondary", "[&_th]:text-xs", "[&_th]:text-muted-foreground", "[&_th]:px-6", "[&_td]:px-6", "[&_td]:py-3"]));
    expect(within(table).getByRole("cell", { name: "BLOCK" })).toBeTruthy();
    // Without a scroll label the container stays out of the tab order.
    expect(table.parentElement?.hasAttribute("tabindex")).toBe(false);
    // Every table's scroll container carries the edge shade that shows there is more to scroll to.
    expect(table.parentElement?.hasAttribute("data-scroll-affordance")).toBe(true);
    // Cells break between words and times stay on one line, so no column is squeezed a letter a line.
    expect(classes(table)).toEqual(expect.arrayContaining(["[&_td]:wrap-break-word", "[&_time]:whitespace-nowrap"]));
    expect(classes(table)).not.toContain("[&_td]:wrap-anywhere");
  });

  it("makes its scroll container a focusable named region when given a scroll label, so the keyboard can scroll it", () => {
    render(<DataTable scrollLabel="Usage by project"><TableBody><TableRow><TableCell>A</TableCell></TableRow></TableBody></DataTable>);
    const region = screen.getByRole("region", { name: "Usage by project" });
    expect(region.getAttribute("data-slot")).toBe("table-container");
    expect(region.tabIndex).toBe(0);
    expect(classes(region)).toEqual(expect.arrayContaining(["focus-visible:outline-2", "focus-visible:-outline-offset-2", "focus-visible:outline-ring"]));
    expect(screen.getByRole("table").hasAttribute("tabindex")).toBe(false);
  });
});

describe("Note and FormActions", () => {
  it("sets a note in small muted text", () => {
    render(<Note id="hint">Values set in your shell profile win.</Note>);
    const note = screen.getByText("Values set in your shell profile win.");
    expect(note.tagName).toBe("P");
    expect(note.id).toBe("hint");
    expect(classes(note)).toEqual(expect.arrayContaining(["text-xs", "text-muted-foreground"]));
  });

  it("right-aligns a form's actions in the order given, primary last", () => {
    render(<FormActions aria-label="Rule actions"><button>Cancel</button><button>Save</button></FormActions>);
    const actions = screen.getByLabelText("Rule actions");
    expect(classes(actions)).toEqual(expect.arrayContaining(["flex", "justify-end", "gap-3"]));
    expect(within(actions).getAllByRole("button").map((b) => b.textContent)).toEqual(["Cancel", "Save"]);
  });
});

describe("metricRow", () => {
  it("lays four metrics two by two below a 1100px window and three in one row", () => {
    expect(metricRow(4).split(" ")).toEqual(expect.arrayContaining(["grid", "grid-cols-4", "@max-window-medium:grid-cols-2"]));
    expect(metricRow(3).split(" ")).toContain("grid-cols-3");
    expect(metricRow(3).split(" ")).not.toContain("@max-window-medium:grid-cols-2");
  });

  it("steps each figure down below 900px, three across by two sizes and four (two by two there) by one, and ends one that still does not fit in an ellipsis", () => {
    for (const row of [metricRow(3), metricRow(4)]) expect(row.split(" ")).toEqual(expect.arrayContaining(["[&>*]:min-w-0", "[&_b]:truncate"]));
    expect(metricRow(3).split(" ")).toContain("@max-window-narrow:[&_b]:text-2xl");
    expect(metricRow(4).split(" ")).toContain("@max-window-narrow:[&_b]:text-3xl");
  });
});

describe("opens", () => {
  it("makes a whole row a button that opens on a click, Return or Space", () => {
    const go = vi.fn();
    render(<SettingRow {...opens(go)} className={OPENS} title="Fix login" />);
    const row = screen.getByRole("button", { name: "Fix login" });
    expect(row.tabIndex).toBe(0);
    expect(classes(row)).toEqual(expect.arrayContaining(["cursor-pointer", "focus-visible:outline-ring"]));
    fireEvent.click(row);
    fireEvent.keyDown(row, { key: "Enter" });
    fireEvent.keyDown(row, { key: " " });
    fireEvent.keyDown(row, { key: "a" });
    expect(go).toHaveBeenCalledTimes(3);
  });

  it("leaves a key pressed on a control inside the row to that control", () => {
    const go = vi.fn();
    render(<SettingRow {...opens(go)} title="Fix login" control={<span role="button" tabIndex={0}>More</span>} />);
    fireEvent.keyDown(screen.getByRole("button", { name: "More" }), { key: "Enter" });
    expect(go).not.toHaveBeenCalled();
  });
});
