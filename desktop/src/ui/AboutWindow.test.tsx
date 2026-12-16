// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import AboutWindow from "./AboutWindow";

afterEach(cleanup);

describe("AboutWindow", () => {
  it("shows the app icon, OpenBox and its version, and closes", () => {
    const onClose = vi.fn();
    render(<AboutWindow version="1.4.0" onClose={onClose} />);
    const dialog = screen.getByRole("dialog", { name: "About OpenBox" });
    expect(dialog.querySelector("svg")).not.toBeNull();
    expect(within(dialog).getByRole("heading", { name: "OpenBox" })).toBeTruthy();
    expect(within(dialog).getByText("Version 1.4.0")).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    expect(onClose).toHaveBeenCalledOnce();
  });

  it("says so when the version is not known yet", () => {
    render(<AboutWindow version={null} onClose={vi.fn()} />);
    expect(screen.getByText("Version —")).toBeTruthy();
  });
});
