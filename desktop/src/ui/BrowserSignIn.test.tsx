// @vitest-environment jsdom
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { useCli } from "../app-context";
import type { EventLine } from "../cli/types";
import { fakeCli, fakePlatform, renderWith } from "../testing/harness";
import BrowserSignIn from "./BrowserSignIn";

type Cli = ReturnType<typeof useCli>;
const event = (name: string, fields: Record<string, unknown>): EventLine => ({ schema_version: 1, event: name, ...fields }) as EventLine;
const cliWith = (over: Partial<Cli>): Cli => ({ run: vi.fn(), consume: vi.fn(), cancel: vi.fn(), busy: true, error: null, events: [], setError: vi.fn(), ...over });

function show(cli: Cli) {
  const fake = fakeCli({});
  const platform = fakePlatform(fake);
  renderWith(<BrowserSignIn cli={cli}><p>Sign-in form</p></BrowserSignIn>, fake, platform);
  return platform;
}

describe("BrowserSignIn", () => {
  it("shows its children until the CLI asks for the browser", () => {
    show(cliWith({ busy: false, events: [event("device_code", { verification_uri: "https://id.example/device", user_code: "ABCD-1234" })] }));
    expect(screen.getByText("Sign-in form")).toBeTruthy();
    expect(screen.queryByRole("heading")).toBeNull();
  });

  it("shows the device code and where to confirm it, and opens that page", async () => {
    const platform = show(cliWith({ events: [event("device_code", { verification_uri: "https://id.example/device", user_code: "ABCD-1234" })] }));
    expect(screen.getByRole("heading", { name: "Confirm this code in your browser" })).toBeTruthy();
    expect(screen.getByText("https://id.example/device")).toBeTruthy();
    expect(screen.getByText("ABCD-1234")).toBeTruthy();
    expect(screen.getByText("Waiting for you to approve in the browser…")).toBeTruthy();
    expect(screen.queryByText("Sign-in form")).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "Open Browser" }));
    await waitFor(() => expect(platform.openUrl).toHaveBeenCalledWith("https://id.example/device"));
  });

  it("continues a sign-in in the browser and reports a page that will not open", async () => {
    const setError = vi.fn();
    const fake = fakeCli({});
    const platform = fakePlatform(fake, { openUrl: vi.fn(async () => Promise.reject(new Error("no browser"))) });
    renderWith(<BrowserSignIn cli={cliWith({ setError, error: "approval timed out", events: [event("open_url", { url: "https://id.example/login" })] })} />, fake, platform);
    expect(screen.getByRole("heading", { name: "Confirm your sign-in in your browser" })).toBeTruthy();
    expect(screen.getByRole("alert").textContent).toContain("approval timed out");
    fireEvent.click(screen.getByRole("button", { name: "Continue in Browser" }));
    await waitFor(() => expect(setError).toHaveBeenCalledWith("Error: no browser"));
  });
});
