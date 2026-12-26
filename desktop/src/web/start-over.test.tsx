// @vitest-environment jsdom
// Start over, on simulated data only: the simulated Mac and the page's storage go back to a Mac that has
// never run OpenBox, wherever the page is, so setup opens at Welcome without a reload or a URL to edit.
import { fireEvent, render, screen } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { readOnboardingProgress } from "../onboarding-progress";
import { transport } from "./sim/cli";
import { simMode } from "./sim/mode";
import WebNote from "./web-note";

async function governed(): Promise<string[]> {
  const lines: string[] = [];
  await transport.run(["status", "--summary"], undefined, (line) => lines.push(line));
  return (JSON.parse(lines[0]!) as { tools: { provider: string; governed: boolean }[] }).tools.filter((t) => t.governed).map((t) => t.provider);
}

describe("Start over", () => {
  it.each([["windows", "PC"], ["macos", "Mac"]])("keeps the %s device label when setup restarts", async (os, device) => {
    const mode = simMode(new URLSearchParams({ os }));
    expect(mode.label).toContain(`this ${device}`);
    mode.startOver?.();
    vi.useFakeTimers();
    try {
      const finish = mode.platform.finishOnboarding({
        providers: ["codex"], mode: "standalone", notifications: false, analytics: false,
        default_model: { provider: "codex", model: "example", effort: "default" },
      });
      expect((await mode.platform.setupStatus()).progress?.label).toBe(`Checking your ${device}`);
      await vi.runAllTimersAsync();
      expect((await finish).phase).toBe("complete");
    } finally {
      vi.useRealTimers();
    }
  });

  it("puts a set-up simulated Mac back to one that has never run Catalyst, its setup forgotten", async () => {
    const mode = simMode(new URLSearchParams(""));
    expect(readOnboardingProgress()).not.toBeNull();
    expect(await governed()).toEqual(["claude-code", "codex"]);
    mode.startOver?.();
    expect(await governed()).toEqual([]);
    expect(readOnboardingProgress()).toBeNull();
  });

  it("is offered only where the page can start over, and does so when clicked", () => {
    const { rerender } = render(<WebNote label="Live" live />);
    expect(screen.queryByRole("button", { name: "Start over" })).toBeNull();
    const startOver = vi.fn();
    rerender(<WebNote label="Simulated data" live={false} onStartOver={startOver} />);
    fireEvent.click(screen.getByRole("button", { name: "Start over" }));
    expect(startOver).toHaveBeenCalledOnce();
  });
});
