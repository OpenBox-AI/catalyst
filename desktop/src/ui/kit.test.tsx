// @vitest-environment jsdom
import { type ReactNode, StrictMode, useState } from "react";
import { act, cleanup, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import type { EventLine } from "../cli/types";
import { Callout } from "./callout";
import { Button, Field, SegmentedControl } from "./controls";
import { Disclosure, TechnicalDetails } from "./disclosure";
import { Badge, Card, ConfirmDialog, Drawer, EmptyState, ErrorNote, IconTile, Metric, Modal, PanelError, ScopeBar, Spinner, StepIntro, StepList, Tabs, ToolLogo, Toggle, Verdict } from "./parts";

// What every screen relies on from the shared kit, written as behaviour so it holds whatever the
// kit renders underneath: roles, names, focus and callbacks. The "styling contract" tests are the
// exception: jsdom computes no Tailwind, so the design-system look is pinned by the utilities a
// part carries.

afterEach(cleanup);

/** An option of a one-of-many control is a radio, chosen when it is checked. */
const chosen = (el: HTMLElement) => {
  expect(el.getAttribute("role")).toBe("radio");
  return el.getAttribute("aria-checked") === "true";
};
const option = (group: HTMLElement, text: string) => within(group).getByText(text).closest("button") as HTMLButtonElement;
/** The whitespace-separated class tokens on an element. */
const classes = (el: Element | null | undefined) => (el?.getAttribute("class") ?? "").split(/\s+/).filter(Boolean);
/** A margin utility, which pushes on the parent's layout from outside the part (mb-4, my-2, -mt-1). */
const OUTER_MARGIN = /^-?m[trblxyse]?-/;
/** A streamed CLI step event. */
const step = (fields: Record<string, unknown>): EventLine => ({ schema_version: 1, event: "step", ...fields });
/** A one-of-many control, found by its name: a radio group (the APG radio pattern). */
function choiceGroup(name: string): HTMLElement {
  return screen.getByRole("radiogroup", { name });
}

describe("Button", () => {
  it("is a plain button by default, not a submit", () => {
    render(<form><Button>Save</Button></form>);
    expect(screen.getByRole("button", { name: "Save" }).getAttribute("type")).toBe("button");
  });

  it("keeps an explicit type, disabled state and ARIA attributes", () => {
    const onClick = vi.fn();
    render(<Button type="submit" variant="primary" disabled aria-busy aria-describedby="why" onClick={onClick}>Send</Button>);
    const button = screen.getByRole("button", { name: "Send" }) as HTMLButtonElement;
    expect(button.getAttribute("type")).toBe("submit");
    expect(button.disabled).toBe(true);
    expect(button.getAttribute("aria-busy")).toBe("true");
    expect(button.getAttribute("aria-describedby")).toBe("why");
    fireEvent.click(button);
    expect(onClick).not.toHaveBeenCalled();
  });

  it("calls onClick when enabled, for every variant and size", () => {
    const onClick = vi.fn();
    for (const variant of ["primary", "secondary", "tertiary", "link", "danger", "danger-secondary"] as const) {
      for (const size of ["sm", "md", "lg"] as const) {
        render(<Button variant={variant} size={size} onClick={onClick}>{`${variant} ${size}`}</Button>);
        fireEvent.click(screen.getByRole("button", { name: `${variant} ${size}` }));
      }
    }
    expect(onClick).toHaveBeenCalledTimes(18);
  });
});

describe("SegmentedControl", () => {
  const options = [{ value: "all", label: "All", count: 3 }, { value: "open", label: "Open" }] as const;

  it("is a labelled group that marks the chosen option and reports a new choice", () => {
    const onChange = vi.fn();
    render(<SegmentedControl label="Filter" options={options} value="all" onChange={onChange} />);
    const group = choiceGroup("Filter");
    expect(chosen(option(group, "All"))).toBe(true);
    expect(chosen(option(group, "Open"))).toBe(false);
    expect(option(group, "All").textContent).toBe("All 3");
    fireEvent.click(option(group, "Open"));
    expect(onChange).toHaveBeenCalledWith("open");
  });

  it("chooses nothing when the value is null", () => {
    render(<SegmentedControl label="Filter" options={options} value={null} onChange={vi.fn()} />);
    const group = choiceGroup("Filter");
    expect(options.some((o) => chosen(option(group, o.label)))).toBe(false);
  });

  it("styling contract: marks the chosen option as a raised surface on a secondary track", () => {
    render(<SegmentedControl label="Filter" options={options} value="all" onChange={vi.fn()} />);
    const group = choiceGroup("Filter");
    expect(classes(group)).toEqual(expect.arrayContaining(["bg-secondary", "border"]));
    expect(classes(option(group, "All"))).toEqual(expect.arrayContaining(["data-[state=on]:bg-background", "data-[state=on]:text-foreground", "data-[state=on]:shadow-xs"]));
  });

  it("disables every option", () => {
    const onChange = vi.fn();
    render(<SegmentedControl label="Filter" options={options} value="all" onChange={onChange} disabled />);
    const open = option(choiceGroup("Filter"), "Open");
    expect(open.disabled).toBe(true);
    fireEvent.click(open);
    expect(onChange).not.toHaveBeenCalled();
  });

  it("reports the chosen option again when it is clicked again, and keeps it chosen", () => {
    // A screen may treat choosing the current option as a reset (Settings' strictness drops per-check edits).
    const onChange = vi.fn();
    render(<SegmentedControl label="Filter" options={options} value="all" onChange={onChange} />);
    const all = option(choiceGroup("Filter"), "All");
    fireEvent.click(all);
    expect(onChange).toHaveBeenCalledExactlyOnceWith("all");
    expect(chosen(all)).toBe(true);
  });

  it("offers an empty-string option like any other: chosen when the value is empty, reported as empty", () => {
    const onChange = vi.fn();
    const withEmpty = [{ value: "", label: "Any" }, { value: "codex", label: "Codex" }] as const;
    const { rerender } = render(<SegmentedControl label="Agent" options={withEmpty} value="" onChange={onChange} />);
    const group = choiceGroup("Agent");
    expect(chosen(option(group, "Any"))).toBe(true);
    expect(chosen(option(group, "Codex"))).toBe(false);
    fireEvent.click(option(group, "Codex"));
    expect(onChange).toHaveBeenLastCalledWith("codex");
    rerender(<SegmentedControl label="Agent" options={withEmpty} value="codex" onChange={onChange} />);
    expect(chosen(option(group, "Any"))).toBe(false);
    fireEvent.click(option(group, "Any"));
    expect(onChange).toHaveBeenLastCalledWith("");
  });

  it("is a radio group whose arrow keys choose the next or previous option, wrapping, as radios do", () => {
    const three = [{ value: "day", label: "Day" }, { value: "week", label: "Week" }, { value: "month", label: "Month" }] as const;
    function Controlled({ onChange }: { onChange: (v: string) => void }) {
      const [value, setValue] = useState<string>("day");
      return <SegmentedControl label="Period" options={three} value={value} onChange={(v) => { onChange(v); setValue(v); }} />;
    }
    const onChange = vi.fn();
    render(<Controlled onChange={onChange} />);
    const group = choiceGroup("Period");
    const radios = within(group).getAllByRole("radio");
    expect(radios.map((r) => r.textContent)).toEqual(["Day", "Week", "Month"]);
    expect(radios.map((r) => r.getAttribute("aria-checked"))).toEqual(["true", "false", "false"]);
    fireEvent.keyDown(option(group, "Day"), { key: "ArrowRight" });
    expect(onChange).toHaveBeenLastCalledWith("week");
    expect(chosen(option(group, "Week"))).toBe(true);
    fireEvent.keyDown(option(group, "Week"), { key: "ArrowRight" });
    expect(onChange).toHaveBeenLastCalledWith("month");
    fireEvent.keyDown(option(group, "Month"), { key: "ArrowRight" });
    expect(onChange).toHaveBeenLastCalledWith("day");
    fireEvent.keyDown(option(group, "Day"), { key: "ArrowLeft" });
    expect(onChange).toHaveBeenLastCalledWith("month");
    fireEvent.keyDown(option(group, "Month"), { key: "ArrowLeft" });
    expect(onChange).toHaveBeenLastCalledWith("week");
    expect(onChange).toHaveBeenCalledTimes(5);
    // Other keys choose nothing.
    fireEvent.keyDown(option(group, "Week"), { key: "a" });
    expect(onChange).toHaveBeenCalledTimes(5);
  });

  it("chooses nothing from the keyboard when disabled", () => {
    const onChange = vi.fn();
    render(<SegmentedControl label="Filter" options={options} value="all" onChange={onChange} disabled />);
    fireEvent.keyDown(option(choiceGroup("Filter"), "All"), { key: "ArrowRight" });
    expect(onChange).not.toHaveBeenCalled();
  });

  it("still chooses nothing for a null value when an empty-string option exists", () => {
    render(<SegmentedControl label="Agent" options={[{ value: "", label: "Any" }, { value: "codex", label: "Codex" }]} value={null} onChange={vi.fn()} />);
    const group = choiceGroup("Agent");
    expect(chosen(option(group, "Any"))).toBe(false);
    expect(chosen(option(group, "Codex"))).toBe(false);
  });
});

describe("Disclosure", () => {
  it("is a button that shows and hides its content, with a chevron that turns when open", () => {
    render(<Disclosure summary="Technical details"><p>Rule key</p></Disclosure>);
    const trigger = screen.getByRole("button", { name: "Technical details" });
    expect(trigger.getAttribute("aria-expanded")).toBe("false");
    expect(screen.queryByText("Rule key")).toBeNull();
    const chevron = trigger.querySelector("svg");
    expect(chevron?.getAttribute("aria-hidden")).toBe("true");
    expect(classes(chevron)).toEqual(expect.arrayContaining(["transition-transform", "motion-reduce:transition-none"]));
    expect(classes(chevron).some((c) => c.endsWith(":rotate-90"))).toBe(true);
    fireEvent.click(trigger);
    expect(trigger.getAttribute("aria-expanded")).toBe("true");
    expect(screen.getByText("Rule key")).toBeTruthy();
  });

  it("styling contract: a ghost trigger that sits at the start of its column", () => {
    render(<Disclosure summary="Advanced">Body</Disclosure>);
    const trigger = screen.getByRole("button", { name: "Advanced" });
    expect(trigger.getAttribute("data-slot")).toBe("collapsible-trigger");
    expect(classes(trigger)).toEqual(expect.arrayContaining(["self-start", "hover:bg-transparent"]));
  });

  it("can be controlled, take classes, and keep closed content mounted", () => {
    const onOpenChange = vi.fn();
    const { rerender } = render(
      <Disclosure summary="Previous goals" open={false} onOpenChange={onOpenChange} className="border-t" triggerClassName="text-xs" contentClassName="pt-2">
        <p>Goal one</p>
      </Disclosure>,
    );
    const trigger = screen.getByRole("button", { name: "Previous goals" });
    expect(classes(trigger)).toContain("text-xs");
    expect(classes(trigger.closest('[data-slot="collapsible"]'))).toContain("border-t");
    fireEvent.click(trigger);
    expect(onOpenChange).toHaveBeenCalledWith(true);
    rerender(<Disclosure summary="Previous goals" open onOpenChange={onOpenChange} contentClassName="pt-2"><p>Goal one</p></Disclosure>);
    expect(classes(screen.getByText("Goal one").parentElement)).toContain("pt-2");
    cleanup();
    render(<Disclosure summary="View evidence" forceMount><p>Evidence</p></Disclosure>);
    const kept = screen.getByText("Evidence").parentElement;
    expect(kept?.getAttribute("data-state")).toBe("closed");
    expect(classes(kept)).toContain("data-[state=closed]:hidden");
  });
});

describe("TechnicalDetails", () => {
  it("is a closed 'Technical details' disclosure over a key-value list", () => {
    render(<TechnicalDetails items={[{ label: "Rule key", value: "secrets.block", mono: true }]} />);
    expect(screen.queryByText("secrets.block")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Technical details" }));
    expect(screen.getByText("secrets.block").tagName).toBe("DD");
  });
});

describe("ErrorNote", () => {
  it("says what failed, keeps a message written for people in view, and tucks raw CLI output away", () => {
    const { rerender } = render(<ErrorNote title="Couldn't load models" message="Update the Catalyst CLI to use local cost tracking." />);
    expect(screen.getByText("Couldn't load models")).toBeTruthy();
    expect(screen.getByText("Update the Catalyst CLI to use local cost tracking.")).toBeTruthy();
    rerender(<ErrorNote title="Couldn't load this session" message="no route for session show --session-ref sref1_00ab" />);
    expect(screen.getByText("Couldn't load this session")).toBeTruthy();
    expect(screen.queryByText(/sref1_00ab/)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Technical details" }));
    expect(screen.getByText(/sref1_00ab/)).toBeTruthy();
  });

  it("shows an untitled message as it is", () => {
    render(<ErrorNote message="Choose a supported reasoning effort for this model before saving." />);
    expect(screen.getByText("Choose a supported reasoning effort for this model before saving.")).toBeTruthy();
    expect(screen.queryByRole("button", { name: "Technical details" })).toBeNull();
  });
});

describe("PanelError and ScopeBar", () => {
  it("shows a load error beside its retry, and nothing without an error", () => {
    const onRetry = vi.fn();
    const { rerender } = render(<PanelError message="Could not load" onRetry={onRetry} />);
    expect(screen.getByText("Could not load")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Try again" }));
    expect(onRetry).toHaveBeenCalledOnce();
    rerender(<PanelError message={null} onRetry={onRetry} />);
    expect(screen.queryByRole("button", { name: "Try again" })).toBeNull();
  });

  it("names the window, its snapshot time and offers a refresh", () => {
    const onRefresh = vi.fn();
    render(<ScopeBar title="Today · All agents" snapshot="2026-11-09T15:04:00Z" onRefresh={onRefresh} />);
    expect(screen.getByText("Today · All agents")).toBeTruthy();
    expect(document.querySelector("time")?.getAttribute("dateTime")).toBe("2026-11-09T15:04:00Z");
    fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
    expect(onRefresh).toHaveBeenCalledOnce();
  });
});

describe("Field", () => {
  it("labels its control and shows a hint", () => {
    render(<Field label="Name" htmlFor="name" hint="Shown to your team"><input id="name" /></Field>);
    expect(screen.getByLabelText("Name").id).toBe("name");
    expect(screen.getByText("Shown to your team")).toBeTruthy();
  });

  it("takes a className, so a field can size itself in a wrapping row", () => {
    render(<Field label="Model" htmlFor="model" className="grow basis-40"><input id="model" /></Field>);
    const field = screen.getByLabelText("Model").closest('[data-slot="field"]');
    expect(classes(field)).toEqual(expect.arrayContaining(["grow", "basis-40", "gap-1.5"]));
  });
});

describe("IconTile and StepIntro", () => {
  it("draws a decorative tinted tile with an icon or a short mark, in three tones", () => {
    const { container } = render(<><IconTile icon="bell" /><IconTile tone="success">✓</IconTile><IconTile icon="trash" tone="danger" /></>);
    const tiles = [...container.children];
    expect(tiles.every((t) => t.getAttribute("aria-hidden") === "true")).toBe(true);
    expect(tiles[0]?.querySelector("svg")).toBeTruthy();
    expect(tiles[1]?.textContent).toBe("✓");
    expect(classes(tiles[0])).toContain("bg-tint-brand");
    expect(classes(tiles[1])).toContain("bg-tint-success");
    expect(classes(tiles[2])).toContain("bg-tint-error");
  });

  it("titles a step with a level-two heading and its lead, with an optional tile above", () => {
    render(<StepIntro icon={<IconTile icon="bell" />} title="Get told when something is blocked">One line.</StepIntro>);
    const heading = screen.getByRole("heading", { level: 2, name: "Get told when something is blocked" });
    expect(classes(heading)).toEqual(expect.arrayContaining(["font-heading", "text-2xl", "in-data-[slot=onboarding]:text-3xl"]));
    expect(screen.getByText("One line.")).toBeTruthy();
  });

  it("styling contract: a dialog's icon is the same tile", () => {
    render(<Modal label="Remove" title="Remove" icon="trash" tone="danger">Body</Modal>);
    const tile = screen.getByRole("dialog").querySelector("svg")?.parentElement;
    expect(tile?.getAttribute("aria-hidden")).toBe("true");
    expect(classes(tile)).toEqual(expect.arrayContaining(["size-10", "rounded-lg", "bg-tint-error"]));
  });
});

describe("Metric", () => {
  it("is a card by default and a bare figure inside a card when inline", () => {
    const { container } = render(<><Metric label="Active sessions" value={4} /><Metric variant="inline" label="Scanned" value={12} /></>);
    const [card, inline] = [...container.children] as HTMLElement[];
    expect(card?.getAttribute("data-slot")).toBe("card");
    expect(inline?.getAttribute("data-slot")).not.toBe("card");
    expect(classes(inline).some((c) => c.startsWith("border"))).toBe(false);
    expect(within(inline!).getByText("Scanned")).toBeTruthy();
    expect(classes(within(inline!).getByText("12"))).toEqual(expect.arrayContaining(["font-heading", "text-2xl"]));
    expect(classes(within(card!).getByText("4"))).toContain("text-4xl");
  });
});

describe("Modal", () => {
  it("is a modal dialog named by its label", () => {
    render(<Modal label="Delete this rule?" icon="trash" tone="danger"><p>Body</p></Modal>);
    const dialog = screen.getByRole("dialog", { name: "Delete this rule?" });
    expect(dialog.getAttribute("aria-modal")).toBe("true");
    expect(within(dialog).getByText("Body")).toBeTruthy();
  });

  it("shows a visible title that names it, and its actions in a footer row", () => {
    render(<Modal label="Allow administrator step?" title="Allow administrator step?" icon="lock" actions={<><button>Not now</button><button>Continue</button></>}><p>Body</p></Modal>);
    const dialog = screen.getByRole("dialog", { name: "Allow administrator step?" });
    const title = within(dialog).getByText("Allow administrator step?");
    expect(classes(title)).toEqual(expect.arrayContaining(["font-heading", "text-lg"]));
    expect(classes(title)).not.toContain("sr-only");
    const footer = within(dialog).getByRole("button", { name: "Continue" }).parentElement!;
    expect(footer.getAttribute("data-slot")).toBe("dialog-footer");
    expect(within(footer).getAllByRole("button").map((b) => b.textContent)).toEqual(["Not now", "Continue"]);
  });

  it("keeps the label as a hidden title when no visible title is given", () => {
    render(<Modal label="Delete this rule?"><p>Body</p></Modal>);
    expect(classes(within(screen.getByRole("dialog", { name: "Delete this rule?" })).getByText("Delete this rule?"))).toContain("sr-only");
    expect(document.querySelector('[data-slot="dialog-footer"]')).toBeNull();
  });

  it("gives focus back when it closes: to what opened it, or to the page's title when that is gone", async () => {
    function Page({ menu }: { menu?: boolean }) {
      const [open, setOpen] = useState(false);
      return <>
        <h1 tabIndex={-1}>Rules</h1>
        {!(menu && open) && <button onClick={() => setOpen(true)}>Open</button>}
        {open && <Modal label="About" onClose={() => setOpen(false)}><button>Close</button></Modal>}
      </>;
    }
    // A dialog gives focus back a task after it goes: let the last test's do so first.
    await new Promise((done) => setTimeout(done));
    for (const menu of [false, true]) {
      const { unmount } = render(<Page menu={menu} />);
      const opener = screen.getByRole("button", { name: "Open" });
      opener.focus();
      fireEvent.click(opener);
      fireEvent.keyDown(screen.getByRole("dialog"), { key: "Escape" });
      await waitFor(() => expect(document.activeElement).toBe(menu ? screen.getByRole("heading", { name: "Rules" }) : opener));
      unmount();
    }
  });

  it("is not dismissed by Escape: the screen owns closing it", () => {
    render(<Modal label="Review the change" wide><button>Keep</button></Modal>);
    fireEvent.keyDown(screen.getByRole("button", { name: "Keep" }), { key: "Escape" });
    expect(screen.getByRole("dialog", { name: "Review the change" })).toBeTruthy();
  });
});

describe("ConfirmDialog", () => {
  function Confirm(props: { busy?: boolean; destructive?: boolean; onConfirm?: () => void; onCancel?: () => void; children?: ReactNode }) {
    return (
      <ConfirmDialog
        title="Delete this rule?"
        icon="trash"
        confirmLabel="Delete Rule"
        destructive={props.destructive ?? true}
        busy={props.busy}
        onConfirm={props.onConfirm ?? vi.fn()}
        onCancel={props.onCancel ?? vi.fn()}
      >
        {props.children ?? <p>It stops being checked.</p>}
      </ConfirmDialog>
    );
  }

  it("is an alert dialog named by its title and described by its body", () => {
    render(<Confirm />);
    const dialog = screen.getByRole("alertdialog", { name: "Delete this rule?" });
    expect(screen.queryByRole("dialog")).toBeNull();
    const description = document.getElementById(dialog.getAttribute("aria-describedby") ?? "");
    expect(description?.textContent).toBe("It stops being checked.");
    const title = within(dialog).getByText("Delete this rule?");
    expect(classes(title)).toEqual(expect.arrayContaining(["font-heading", "text-lg"]));
  });

  it("puts Cancel first and the confirming action last, destructive when asked", () => {
    render(<Confirm />);
    const dialog = screen.getByRole("alertdialog");
    const footer = within(dialog).getByRole("button", { name: "Delete Rule" }).parentElement!;
    expect(footer.getAttribute("data-slot")).toBe("alert-dialog-footer");
    expect(within(footer).getAllByRole("button").map((b) => b.textContent)).toEqual(["Cancel", "Delete Rule"]);
    expect(within(footer).getByRole("button", { name: "Delete Rule" }).getAttribute("data-variant")).toBe("destructive");
    expect(within(footer).getByRole("button", { name: "Cancel" }).getAttribute("data-variant")).toBe("outline");
  });

  it("uses the primary style for a confirmation that is not destructive, and a custom cancel label", () => {
    render(<ConfirmDialog title="Apply now?" confirmLabel="Apply" cancelLabel="Not now" onConfirm={vi.fn()} onCancel={vi.fn()} />);
    const dialog = screen.getByRole("alertdialog", { name: "Apply now?" });
    expect(within(dialog).getByRole("button", { name: "Apply" }).getAttribute("data-variant")).toBe("default");
    expect(within(dialog).getByRole("button", { name: "Not now" })).toBeTruthy();
    expect(dialog.getAttribute("aria-describedby")).toBeNull();
  });

  it("starts on Cancel, the safe choice", () => {
    render(<Confirm />);
    expect(document.activeElement).toBe(screen.getByRole("button", { name: "Cancel" }));
  });

  it("reports each answer and stays open: the screen owns closing it", () => {
    const onConfirm = vi.fn();
    const onCancel = vi.fn();
    render(<Confirm onConfirm={onConfirm} onCancel={onCancel} />);
    fireEvent.click(screen.getByRole("button", { name: "Delete Rule" }));
    expect(onConfirm).toHaveBeenCalledTimes(1);
    expect(onCancel).not.toHaveBeenCalled();
    expect(screen.getByRole("alertdialog")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
    expect(onCancel).toHaveBeenCalledTimes(1);
    expect(onConfirm).toHaveBeenCalledTimes(1);
  });

  it("is not dismissed by Escape, like every app dialog: an unanswered question must not vanish", () => {
    const onCancel = vi.fn();
    render(<Confirm onCancel={onCancel} />);
    fireEvent.keyDown(screen.getByRole("button", { name: "Cancel" }), { key: "Escape" });
    expect(screen.getByRole("alertdialog")).toBeTruthy();
    expect(onCancel).not.toHaveBeenCalled();
  });

  it("disables both answers while busy", () => {
    const onConfirm = vi.fn();
    const onCancel = vi.fn();
    render(<Confirm busy onConfirm={onConfirm} onCancel={onCancel} />);
    const confirm = screen.getByRole("button", { name: "Delete Rule" }) as HTMLButtonElement;
    const cancel = screen.getByRole("button", { name: "Cancel" }) as HTMLButtonElement;
    expect([confirm.disabled, cancel.disabled]).toEqual([true, true]);
    fireEvent.click(confirm);
    fireEvent.click(cancel);
    expect(onConfirm).not.toHaveBeenCalled();
    expect(onCancel).not.toHaveBeenCalled();
  });

  it("styling contract: a destructive confirmation shows the danger icon tile", () => {
    render(<Confirm />);
    const tile = screen.getByRole("alertdialog").querySelector("svg")?.parentElement;
    expect(tile?.getAttribute("aria-hidden")).toBe("true");
    expect(classes(tile)).toEqual(expect.arrayContaining(["size-10", "rounded-lg", "bg-tint-error"]));
  });
});

describe("Drawer", () => {
  it("is a dialog named by its label whose Close button calls onClose", () => {
    const onClose = vi.fn();
    render(<Drawer label="Rule" head={<b>Editing</b>} foot={<button>Save</button>} onClose={onClose}>Body</Drawer>);
    const dialog = screen.getByRole("dialog", { name: "Rule" });
    expect(within(dialog).getByText("Editing")).toBeTruthy();
    expect(within(dialog).getByRole("button", { name: "Save" })).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("does not take focus when it is not modal", () => {
    function Opener() {
      const [open, setOpen] = useState(false);
      return <><button onClick={() => setOpen(true)}>Row</button>{open && <Drawer label="Rule" head="Editing" onClose={() => setOpen(false)}>Body</Drawer>}</>;
    }
    render(<Opener />);
    const opener = screen.getByRole("button", { name: "Row" });
    opener.focus();
    fireEvent.click(opener);
    expect(screen.getByRole("dialog", { name: "Rule" })).toBeTruthy();
    expect(document.activeElement).toBe(opener);
  });

  it("when not modal, an outside press closes it and is swallowed: the control underneath never hears it", async () => {
    const onClose = vi.fn();
    const underneath = { pointerDown: vi.fn(), mouseDown: vi.fn(), click: vi.fn() };
    render(<>
      <button onPointerDown={underneath.pointerDown} onMouseDown={underneath.mouseDown} onClick={underneath.click}>Delete</button>
      <Drawer label="Rule" head="Editing" onClose={onClose}>Body</Drawer>
    </>);
    const dialog = screen.getByRole("dialog", { name: "Rule" });
    // Radix arms its outside-press listener a task after mount.
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    // The press lands on whatever is on top of the page outside the panel: the drawer's backdrop.
    const backdrop = document.querySelector<HTMLElement>('[data-slot="drawer-backdrop"]');
    expect(backdrop).not.toBeNull();
    expect(backdrop!.parentElement).toBe(document.body);
    expect(backdrop!.contains(dialog)).toBe(false);
    expect(backdrop!.getAttribute("aria-hidden")).toBe("true");
    expect(classes(backdrop)).toEqual(expect.arrayContaining(["fixed", "inset-0", "bg-scrim"]));
    const pressStart = fireEvent.pointerDown(backdrop!, { button: 0 });
    fireEvent.mouseDown(backdrop!, { button: 0 });
    // Default prevented: the press neither moves focus nor starts a text selection.
    expect(pressStart).toBe(false);
    fireEvent.pointerUp(backdrop!, { button: 0 });
    fireEvent.mouseUp(backdrop!, { button: 0 });
    fireEvent.click(backdrop!);
    expect(onClose).toHaveBeenCalledTimes(1);
    expect(underneath.pointerDown).not.toHaveBeenCalled();
    expect(underneath.mouseDown).not.toHaveBeenCalled();
    expect(underneath.click).not.toHaveBeenCalled();
  });

  it("when not modal, a press inside the panel neither closes it nor reaches the backdrop", async () => {
    const onClose = vi.fn();
    render(<Drawer label="Rule" head="Editing" onClose={onClose}><button>Inside</button></Drawer>);
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    const inside = screen.getByRole("button", { name: "Inside" });
    fireEvent.pointerDown(inside, { button: 0 });
    fireEvent.mouseDown(inside, { button: 0 });
    fireEvent.click(inside);
    expect(onClose).not.toHaveBeenCalled();
  });

  it("when modal, draws no backdrop of its own: the sheet's overlay is the backdrop", () => {
    render(<Drawer modal label="Finding details" head="Recorded check" onClose={vi.fn()}>Body</Drawer>);
    expect(document.querySelector('[data-slot="drawer-backdrop"]')).toBeNull();
    expect(document.querySelector('[data-slot="sheet-overlay"]')).not.toBeNull();
  });

  it("when modal, moves focus inside, closes on Escape and returns focus to the opener", async () => {
    function Opener() {
      const [open, setOpen] = useState(false);
      return <><button onClick={() => setOpen(true)}>Open finding</button>{open && <Drawer modal label="Finding details" head="Recorded check" onClose={() => setOpen(false)}><button>Feedback</button></Drawer>}</>;
    }
    render(<Opener />);
    const opener = screen.getByRole("button", { name: "Open finding" });
    opener.focus();
    fireEvent.click(opener);
    const dialog = screen.getByRole("dialog", { name: "Finding details" });
    expect(dialog.getAttribute("aria-modal")).toBe("true");
    expect(dialog.contains(document.activeElement)).toBe(true);
    fireEvent.keyDown(document.activeElement!, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
    expect(document.activeElement).toBe(opener);
  });
});

describe("Drawer under StrictMode", () => {
  // main.tsx renders the app in StrictMode, which mounts, unmounts and remounts every effect once.
  function Opener() {
    const [open, setOpen] = useState(false);
    return <><button onClick={() => setOpen(true)}>Open finding</button>{open && <Drawer modal label="Finding details" head="Recorded check" onClose={() => setOpen(false)}><button>Feedback</button></Drawer>}</>;
  }

  it("does not bounce focus to the opener on open, and still returns it on close", async () => {
    const focused: (Element | null)[] = [];
    const track = () => focused.push(document.activeElement);
    document.addEventListener("focusin", track);
    try {
      render(<StrictMode><Opener /></StrictMode>);
      // Held, not re-queried: a modal drawer hides everything outside it from the accessibility tree.
      const opener = screen.getByRole("button", { name: "Open finding" });
      opener.focus();
      focused.length = 0;
      fireEvent.click(opener);
      await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
      const dialog = screen.getByRole("dialog", { name: "Finding details" });
      expect(dialog.contains(document.activeElement)).toBe(true);
      // StrictMode's simulated unmount is not a close: focus never goes back out to the opener.
      expect(focused.filter((el) => el === opener)).toEqual([]);
      fireEvent.keyDown(document.activeElement!, { key: "Escape" });
      expect(screen.queryByRole("dialog")).toBeNull();
      await act(async () => { await new Promise((r) => setTimeout(r, 0)); });
      expect(document.activeElement).toBe(opener);
    } finally {
      document.removeEventListener("focusin", track);
    }
  });
});

describe("Card", () => {
  it("is a region named by its label with a heading title, subtitle and action", () => {
    render(<Card label="Selected agents" title="Selected agents" sub="Agents you chose" right={<button>Open agents</button>}><p>Body</p></Card>);
    const region = screen.getByRole("region", { name: "Selected agents" });
    expect(within(region).getByRole("heading", { level: 3, name: "Selected agents" })).toBeTruthy();
    expect(within(region).getByText("Agents you chose")).toBeTruthy();
    expect(within(region).getByRole("button", { name: "Open agents" })).toBeTruthy();
    expect(within(region).getByText("Body")).toBeTruthy();
  });

  it("is not a named region without a label", () => {
    render(<Card title="Plain">Body</Card>);
    expect(screen.queryByRole("region")).toBeNull();
    expect(screen.getByRole("heading", { level: 3, name: "Plain" })).toBeTruthy();
  });

  it("takes a className, e.g. to make the card a container-query root", () => {
    render(<Card label="Sessions" className="@container">Body</Card>);
    expect(classes(screen.getByRole("region", { name: "Sessions" }))).toEqual(expect.arrayContaining(["@container", "overflow-hidden"]));
  });

  it("styling contract: a header pads its top and bottom alike, and reserves no description row without a sub", () => {
    render(<><Card title="Capture & reporting">Body</Card><Card title="Goal" sub="Saved goal">Body</Card></>);
    const [plain, withSub] = [...document.querySelectorAll('[data-slot="card-header"]')];
    for (const header of [plain, withSub]) {
      expect(classes(header)).toContain("py-4");
      // Stock pads a ruled header's bottom by 24px; the kit header is ruled, so it overrides that.
      expect(classes(header)).toContain("[.border-b]:pb-4");
      expect(classes(header)).not.toContain("[.border-b]:pb-6");
    }
    expect(classes(plain)).toContain("gap-y-0");
    expect(classes(withSub)).not.toContain("gap-y-0");
  });
});

describe("Badge and Verdict", () => {
  it("renders a badge's text in every tone", () => {
    for (const tone of ["gray", "brand", "ok", "warn", "err"] as const) render(<Badge tone={tone} dot>{`tone ${tone}`}</Badge>);
    for (const tone of ["gray", "brand", "ok", "warn", "err"]) expect(screen.getByText(`tone ${tone}`)).toBeTruthy();
  });

  it("shows each verdict as a plain word", () => {
    render(<><Verdict verdict="require_approval" /><Verdict verdict="block" /><Verdict verdict="watch" /><Verdict verdict="Halt" /><Verdict verdict="allow" /></>);
    for (const word of ["Waiting for you", "Blocked", "Warned", "Stopped", "Allowed"]) expect(screen.getByText(word)).toBeTruthy();
    expect(screen.queryByText("BLOCK")).toBeNull();
  });
});

describe("Tabs", () => {
  const tabs: ["a" | "b" | "c", string][] = [["a", "Alpha"], ["b", "Beta"], ["c", "Gamma"]];

  function Controlled({ onChange, idPrefix }: { onChange?: (k: string) => void; idPrefix?: string }) {
    const [current, setCurrent] = useState<"a" | "b" | "c">("a");
    return <Tabs label="Sections" tabs={tabs} current={current} idPrefix={idPrefix} onChange={(k) => { onChange?.(k); setCurrent(k); }} />;
  }

  it("is a named tablist that marks the current tab and switches on click", () => {
    const onChange = vi.fn();
    render(<Controlled onChange={onChange} />);
    const list = screen.getByRole("tablist", { name: "Sections" });
    expect(within(list).getByRole("tab", { name: "Alpha" }).getAttribute("aria-selected")).toBe("true");
    expect(within(list).getByRole("tab", { name: "Beta" }).getAttribute("aria-selected")).toBe("false");
    fireEvent.click(within(list).getByRole("tab", { name: "Beta" }));
    expect(onChange).toHaveBeenLastCalledWith("b");
    expect(within(list).getByRole("tab", { name: "Beta" }).getAttribute("aria-selected")).toBe("true");
  });

  it("moves the selection with the arrow, Home and End keys", async () => {
    render(<Controlled />);
    const tab = (name: string) => screen.getByRole("tab", { name });
    const selected = () => screen.getAllByRole("tab").find((t) => t.getAttribute("aria-selected") === "true")?.textContent;
    tab("Alpha").focus();
    // Focus may move a task after the key press; selection follows focus.
    fireEvent.keyDown(tab("Alpha"), { key: "ArrowRight" });
    await waitFor(() => expect(selected()).toBe("Beta"));
    expect(document.activeElement).toBe(tab("Beta"));
    fireEvent.keyDown(tab("Beta"), { key: "ArrowLeft" });
    await waitFor(() => expect(selected()).toBe("Alpha"));
    fireEvent.keyDown(tab("Alpha"), { key: "End" });
    await waitFor(() => expect(selected()).toBe("Gamma"));
    fireEvent.keyDown(tab("Gamma"), { key: "Home" });
    await waitFor(() => expect(selected()).toBe("Alpha"));
  });

  it("reports a keyboard selection after a right-click that never became a click", async () => {
    const onChange = vi.fn();
    render(<Controlled onChange={onChange} />);
    const tab = (name: string) => screen.getByRole("tab", { name });
    fireEvent.pointerDown(tab("Beta"), { button: 2 });
    fireEvent.mouseDown(tab("Beta"), { button: 2 });
    fireEvent.pointerUp(tab("Beta"), { button: 2 });
    fireEvent.mouseUp(tab("Beta"), { button: 2 });
    fireEvent.contextMenu(tab("Beta"));
    expect(onChange).not.toHaveBeenCalled();
    tab("Alpha").focus();
    fireEvent.keyDown(tab("Alpha"), { key: "ArrowRight" });
    await waitFor(() => expect(onChange).toHaveBeenLastCalledWith("b"));
  });

  it("reports a keyboard selection after a press that was dragged off the tab", async () => {
    const onChange = vi.fn();
    render(<><Controlled onChange={onChange} /><p>Elsewhere</p></>);
    const tab = (name: string) => screen.getByRole("tab", { name });
    fireEvent.pointerDown(tab("Beta"), { button: 0 });
    fireEvent.mouseDown(tab("Beta"), { button: 0 });
    // Released over something else: the tab never sees its pointerup or a click.
    fireEvent.pointerUp(screen.getByText("Elsewhere"), { button: 0 });
    fireEvent.mouseUp(screen.getByText("Elsewhere"), { button: 0 });
    expect(onChange).not.toHaveBeenCalled();
    tab("Alpha").focus();
    fireEvent.keyDown(tab("Alpha"), { key: "ArrowRight" });
    await waitFor(() => expect(onChange).toHaveBeenLastCalledWith("b"));
  });

  it("reports a real click exactly once, with the press events around it", () => {
    const onChange = vi.fn();
    render(<Controlled onChange={onChange} />);
    const beta = screen.getByRole("tab", { name: "Beta" });
    fireEvent.pointerDown(beta, { button: 0 });
    fireEvent.mouseDown(beta, { button: 0 });
    fireEvent.focus(beta);
    fireEvent.pointerUp(beta, { button: 0 });
    fireEvent.mouseUp(beta, { button: 0 });
    fireEvent.click(beta);
    expect(onChange).toHaveBeenCalledTimes(1);
    expect(onChange).toHaveBeenCalledWith("b");
  });

  it("reports a tap exactly once, though touch sends its mousedown after pointerup", () => {
    const onChange = vi.fn();
    render(<Controlled onChange={onChange} />);
    const beta = screen.getByRole("tab", { name: "Beta" });
    fireEvent.pointerDown(beta, { button: 0, pointerType: "touch" });
    fireEvent.pointerUp(beta, { button: 0, pointerType: "touch" });
    fireEvent.mouseDown(beta, { button: 0 });
    fireEvent.focus(beta);
    fireEvent.mouseUp(beta, { button: 0 });
    fireEvent.click(beta);
    expect(onChange).toHaveBeenCalledTimes(1);
    expect(onChange).toHaveBeenCalledWith("b");
  });

  it("reports Enter or Space on a focused tab once, when the screen has not switched to it", () => {
    // A screen that declines a selection leaves focus on a tab that is not the current one. Radix
    // selects on Enter/Space and the button's own click follows: that is one choice, reported once.
    const onChange = vi.fn();
    render(<Tabs label="Sections" tabs={tabs} current="a" onChange={onChange} />);
    const beta = screen.getByRole("tab", { name: "Beta" });
    fireEvent.focus(beta);
    onChange.mockClear();
    for (const key of ["Enter", " "]) {
      fireEvent.keyDown(beta, { key });
      fireEvent.click(beta);
    }
    expect(onChange.mock.calls).toEqual([["b"], ["b"]]);
  });

  it("gives tabs stable ids that point at their panels when a prefix is given", () => {
    render(<Controlled idPrefix="settings" />);
    const beta = screen.getByRole("tab", { name: "Beta" });
    expect(beta.id).toBe("settings-tab-b");
    expect(beta.getAttribute("aria-controls")).toBe("settings-panel-b");
  });

  it("draws the pills variant with the same behaviour", () => {
    const onChange = vi.fn();
    render(<Tabs label="View" variant="pills" tabs={tabs} current="a" onChange={onChange} />);
    fireEvent.click(screen.getByRole("tab", { name: "Gamma" }));
    expect(onChange).toHaveBeenCalledWith("c");
  });
});

describe("Tabs styling contract", () => {
  const tabs: ["a" | "b", string][] = [["a", "Alpha"], ["b", "Beta"]];

  it("marks the current underline tab with a brand underline under a primary-text label, in light and dark", () => {
    render(<Tabs label="Sections" tabs={tabs} current="a" onChange={vi.fn()} />);
    const active = classes(screen.getByRole("tab", { name: "Alpha" }));
    // The same variant stack as stock's line-variant rules, so these win in both themes.
    for (const utility of [
      "group-data-[variant=line]/tabs-list:data-[state=active]:text-foreground",
      "dark:group-data-[variant=line]/tabs-list:data-[state=active]:text-foreground",
      "group-data-[variant=line]/tabs-list:data-[state=active]:after:bg-primary",
      "dark:group-data-[variant=line]/tabs-list:data-[state=active]:after:bg-primary",
    ]) expect(active).toContain(utility);
    // Brand text is 3.39:1 on white, below 4.5:1 for small text, so the label never takes it.
    expect(active.some((utility) => /data-\[state=active\]:text-primary$/.test(utility))).toBe(false);
  });

  it("passes a className to the tab list, so a page can inset it", () => {
    render(<Tabs label="Sections" tabs={tabs} current="a" onChange={vi.fn()} className="px-(--page-gutter)" />);
    expect(classes(screen.getByRole("tablist", { name: "Sections" }))).toContain("px-(--page-gutter)");
  });
});

describe("Toggle", () => {
  it("is a named switch that reports the opposite state on click", () => {
    const onChange = vi.fn();
    render(<Toggle on={false} label="Notifications" onChange={onChange} />);
    const toggle = screen.getByRole("switch", { name: "Notifications" });
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    fireEvent.click(toggle);
    expect(onChange).toHaveBeenCalledWith(true);
  });

  it("reports its on state and does nothing when disabled", () => {
    const onChange = vi.fn();
    render(<Toggle on label="Notifications" disabled onChange={onChange} />);
    const toggle = screen.getByRole("switch", { name: "Notifications" });
    expect(toggle.getAttribute("aria-checked")).toBe("true");
    fireEvent.click(toggle);
    expect(onChange).not.toHaveBeenCalled();
  });
});

describe("status pieces", () => {
  it("hides the spinner from assistive tech: the screen owns its status text", () => {
    const { container } = render(<Spinner />);
    expect(screen.queryByRole("status")).toBeNull();
    expect(container.firstElementChild?.getAttribute("aria-hidden")).toBe("true");
  });

  it("shows an error as an alert only when there is one", () => {
    const { rerender } = render(<ErrorNote message={null} />);
    expect(screen.queryByRole("alert")).toBeNull();
    rerender(<ErrorNote message="Could not save" />);
    expect(screen.getByRole("alert").textContent).toContain("Could not save");
  });

  it("makes a labelled callout a named region, never an alert", () => {
    render(<Callout tone="warn" icon="key" label="Trust hooks" title="Trust hooks" action={<button>Check again</button>}><p>Open Codex</p></Callout>);
    const region = screen.getByRole("region", { name: "Trust hooks" });
    expect(within(region).getByText("Open Codex")).toBeTruthy();
    expect(within(region).getByRole("button", { name: "Check again" })).toBeTruthy();
    expect(screen.queryByRole("alert")).toBeNull();
  });

  it("styling contract: numbers and bullets lists and sets code in mono inside a callout body", () => {
    render(<Callout tone="brand" title="Trust hooks"><ol><li>Open Codex</li></ol></Callout>);
    const body = screen.getByText("Open Codex").closest('[data-slot="alert-description"]');
    expect(classes(body)).toEqual(expect.arrayContaining(["[&_ol]:list-decimal", "[&_ul]:list-disc", "[&_ol]:pl-5", "[&_ul]:pl-5", "[&_code]:font-mono"]));
  });

  it("styling contract: sets callout body text in the design system's secondary text colour in every tone", () => {
    for (const tone of ["neutral", "brand", "warn", "err"] as const) {
      cleanup();
      render(<Callout tone={tone} title="Heads up">{`Body ${tone}`}</Callout>);
      const body = screen.getByText(`Body ${tone}`).closest('[data-slot="alert-description"]');
      const all = [...classes(body), ...classes(body?.closest('[data-slot="alert"]'))];
      expect(all).toContain("text-secondary-foreground");
      expect(all.filter((c) => /text-(muted-foreground|destructive)/.test(c))).toEqual([]);
    }
  });

  it("leaves an unlabelled callout unnamed and not an alert", () => {
    render(<Callout tone="err" title="Heads up">Body</Callout>);
    expect(screen.queryByRole("alert")).toBeNull();
    expect(screen.queryByRole("region")).toBeNull();
    expect(screen.getByText("Heads up")).toBeTruthy();
  });

  it("shows an empty state's title and body", () => {
    render(<EmptyState title="Nothing yet today.">Catalyst lists actions here.</EmptyState>);
    expect(screen.getByText("Nothing yet today.")).toBeTruthy();
    expect(screen.getByText("Catalyst lists actions here.")).toBeTruthy();
  });
});

describe("no part carries an outer margin: spacing belongs to the parent's gap", () => {
  it("Card, Callout, SegmentedControl, ErrorNote and StepList", () => {
    const { container } = render(
      <>
        <Card title="A">Body</Card>
        <Callout title="B">Body</Callout>
        <SegmentedControl label="Filter" wide options={[{ value: "a", label: "A" }]} value="a" onChange={vi.fn()} />
        <ErrorNote message="Failed" />
        <StepList events={[step({ name: "Install", status: "done" })]} />
      </>,
    );
    const roots = [...container.children];
    expect(roots).toHaveLength(5);
    const margins = roots.flatMap((el) => classes(el).filter((c) => OUTER_MARGIN.test(c)).map((c) => `${el.getAttribute("data-slot") ?? el.tagName}: ${c}`));
    expect(margins).toEqual([]);
  });
});

describe("StepList", () => {
  it("lists each step with its status as data, not a stylesheet class", () => {
    render(<StepList events={[step({ name: "Install", status: "done" }), step({ name: "Trust", status: "failed", detail: "Codex did not answer" }), { ...step({ name: "ignored" }), event: "log" }]} />);
    const items = within(screen.getByRole("list", { name: "Progress" })).getAllByRole("listitem");
    expect(items.map((li) => li.getAttribute("data-status"))).toEqual(["done", "failed"]);
    expect(within(items[1]!).getByText("Codex did not answer")).toBeTruthy();
    expect(items[1]!.textContent).toContain("Trust Codex did not answer");
  });
});

describe("ToolLogo", () => {
  it("draws each known agent's own mark on its own tile, and a letter tile for any other", () => {
    const { container } = render(<><ToolLogo provider="claude-code" /><ToolLogo provider="codex" small /><ToolLogo provider="muse" /><ToolLogo provider="cursor" /></>);
    const tiles = [...container.children];
    // The three marks are drawn, never spelled; an unknown agent keeps its initials.
    expect(tiles.map((t) => t.querySelector("svg path") !== null)).toEqual([true, true, true, false]);
    expect(tiles.map((t) => t.textContent)).toEqual(["", "", "", "CU"]);
    expect(tiles.map((t) => classes(t).find((c) => /^bg-(agent|tool)-/.test(c)))).toEqual(["bg-agent-claude-tile", "bg-agent-codex-tile", "bg-agent-muse-tile", "bg-tool-other"]);
    expect(tiles.slice(0, 3).map((t) => classes(t).find((c) => c.startsWith("text-agent-")))).toEqual(["text-agent-claude-mark", "text-agent-codex-mark", "text-agent-muse-mark"]);
    // Small: a 28px tile with a 16px mark; regular: 36px with 20px.
    expect(classes(tiles[1])).toContain("size-7");
    expect(classes(tiles[1]!.querySelector("svg"))).toContain("size-4");
    expect(classes(tiles[0])).toContain("size-9");
    expect(classes(tiles[0]!.querySelector("svg"))).toContain("size-5");
    expect(tiles.every((t) => classes(t).includes("ring-tool-edge"))).toBe(true);
    expect(tiles.every((t) => t.getAttribute("aria-hidden") === "true")).toBe(true);
  });
});
