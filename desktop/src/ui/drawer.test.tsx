// @vitest-environment jsdom
import { useState } from "react";
import { cleanup, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, describe, expect, it } from "vitest";
import { Drawer } from "./parts";

afterEach(cleanup);

function Example() {
  const [open, setOpen] = useState(false);
  return <><button onClick={() => setOpen(true)}>Open finding</button>{open && <Drawer modal label="Finding details" head="Recorded check" onClose={() => setOpen(false)}>
    <details><summary>Technical details</summary><pre tabIndex={0}>Captured command</pre></details>
    <button disabled>Unavailable action</button>
    <button>Feedback</button>
  </Drawer>}</>;
}

describe("modal drawer keyboard review", () => {
  it("moves focus inside, wraps visible controls, and returns focus after Escape", () => {
    render(<Example />);
    const opener = screen.getByRole("button", { name: "Open finding" });
    opener.focus();
    fireEvent.click(opener);
    const close = screen.getByRole("button", { name: "Close" });
    expect(document.activeElement).toBe(close);
    expect(screen.getByRole("dialog").getAttribute("aria-modal")).toBe("true");
    fireEvent.keyDown(close, { key: "Tab", shiftKey: true });
    const feedback = screen.getByRole("button", { name: "Feedback" });
    expect(document.activeElement).toBe(feedback);
    fireEvent.keyDown(feedback, { key: "Tab" });
    expect(document.activeElement).toBe(close);
    fireEvent.keyDown(close, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(document.activeElement).toBe(opener);
  });
});
