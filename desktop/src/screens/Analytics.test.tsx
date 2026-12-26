// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { fail, fakeCli, ok, renderWith } from "../testing/harness";
import AnalyticsSettings, { AnalyticsBanner } from "./Analytics";

describe("Analytics", () => {
  it("is a Share app analytics row whose switch shows the held answer and reports a change without recording it", () => {
    const onChange = vi.fn();
    const cli = fakeCli({});
    renderWith(<AnalyticsSettings consent="declined" checked={false} disabled={false} onChange={onChange} />, cli);
    const card = screen.getByRole("switch", { name: "Share app analytics" }).closest('[data-slot="settings-item"]') as HTMLElement;
    expect(card.textContent).toContain("Send optional usage statistics to help improve Catalyst.");
    const toggle = within(card).getByRole("switch", { name: "Share app analytics" });
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    fireEvent.click(toggle);
    expect(onChange).toHaveBeenCalledWith(true);
    // Settings records the answer on Save; the card itself runs nothing.
    expect(cli.argsOf()).toEqual([]);
  });

  it("cannot be changed against a CLI that does not know the question", () => {
    renderWith(<AnalyticsSettings checked={false} disabled={false} onChange={vi.fn()} />, fakeCli({}));
    expect((screen.getByRole("switch", { name: "Share app analytics" }) as HTMLButtonElement).disabled).toBe(true);
  });
});

describe("AnalyticsBanner", () => {
  it("asks once, in the window rather than a dialog, and reports only a recorded answer", async () => {
    const onAnswered = vi.fn();
    const cli = fakeCli({ "analytics disable": ok() });
    renderWith(<AnalyticsBanner onAnswered={onAnswered} />, cli);
    expect(screen.queryByRole("dialog")).toBeNull();
    const banner = screen.getByRole("region", { name: "Share app analytics to help improve Catalyst?" });
    // The answer that shares is the primary, on the trailing edge.
    expect(within(banner).getAllByRole("button").map((b) => b.textContent)).toEqual(["Not now", "Share"]);
    fireEvent.click(within(banner).getByRole("button", { name: "Not now" }));
    await waitFor(() => expect(onAnswered).toHaveBeenCalled());
    expect(cli.argsOf()).toEqual(["analytics disable"]);
  });

  it("stays up with the error when the answer is not recorded", async () => {
    const onAnswered = vi.fn();
    renderWith(<AnalyticsBanner onAnswered={onAnswered} />, fakeCli({ "analytics enable": fail("failed", "no analytics endpoint") }));
    fireEvent.click(screen.getByRole("button", { name: "Share" }));
    expect((await screen.findByRole("alert")).textContent).toContain("no analytics endpoint");
    expect(onAnswered).not.toHaveBeenCalled();
  });
});
