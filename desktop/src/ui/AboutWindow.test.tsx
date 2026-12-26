// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, within } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import AboutWindow, { versionLine } from "./AboutWindow";

afterEach(cleanup);

describe("AboutWindow", () => {
  it("shows the app icon, Catalyst and its version, and closes", () => {
    const onClose = vi.fn();
    render(<AboutWindow version="1.4.0" onClose={onClose} />);
    const dialog = screen.getByRole("dialog", { name: "About Catalyst" });
    expect(dialog.querySelector("svg")).not.toBeNull();
    expect(within(dialog).getByRole("heading", { name: "Catalyst" })).toBeTruthy();
    expect(within(dialog).getByText("Version 1.4.0")).toBeTruthy();
    fireEvent.click(within(dialog).getByRole("button", { name: "Close" }));
    expect(onClose).toHaveBeenCalledOnce();
  });

  it("says so when the version is not known yet", () => {
    render(<AboutWindow version={null} onClose={vi.fn()} />);
    expect(screen.getByText("Version unknown")).toBeTruthy();
  });

  it("names a local build in words instead of 0.0.0-dev, keeping its build number and commit", () => {
    expect(versionLine("0.0.0-dev")).toBe("Development build");
    expect(versionLine("0.0.0-dev.internal.9000000003+1a2b3c4d")).toBe("Development build, build 9000000003, commit 1a2b3c4d");
    expect(versionLine("1.4.0-rc.1")).toBe("Version 1.4.0-rc.1");
    render(<AboutWindow version="0.0.0-dev" onClose={vi.fn()} />);
    expect(screen.getByText("Development build")).toBeTruthy();
    expect(screen.getByText("by OpenBox")).toBeTruthy();
  });
});
