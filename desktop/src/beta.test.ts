// @vitest-environment jsdom
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { isBetaBuild, markBetaWelcomeSeen, showBetaWelcome } from "./beta";

describe("the private beta", () => {
  beforeEach(() => window.localStorage.clear());
  afterEach(() => vi.unstubAllEnvs());

  it("is a build made with VITE_OPENBOX_BETA=1, and no other", () => {
    expect(isBetaBuild()).toBe(false);
    vi.stubEnv("VITE_OPENBOX_BETA", "true");
    expect(isBetaBuild()).toBe(false);
    vi.stubEnv("VITE_OPENBOX_BETA", "1");
    expect(isBetaBuild()).toBe(true);
  });

  it("shows its welcome until it is passed, and never on another build", () => {
    expect(showBetaWelcome()).toBe(false);
    vi.stubEnv("VITE_OPENBOX_BETA", "1");
    expect(showBetaWelcome()).toBe(true);
    markBetaWelcomeSeen();
    expect(showBetaWelcome()).toBe(false);
  });
});
