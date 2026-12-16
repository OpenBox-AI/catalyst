// @vitest-environment jsdom
import { beforeEach, describe, expect, it } from "vitest";
import { clearOnboardingProgress, markOnboardingComplete, readOnboardingProgress } from "./onboarding-progress";

describe("onboarding progress", () => {
  beforeEach(() => window.localStorage.clear());

  it.each(["standalone", "org"] as const)("keeps a finished setup in %s mode", (mode) => {
    markOnboardingComplete(mode);
    expect(readOnboardingProgress()).toEqual({ schema_version: 2, complete: true, mode });
  });

  it("has nothing saved before setup finishes, so setup starts at Welcome", () => {
    expect(readOnboardingProgress()).toBeNull();
  });

  it.each(["welcome", "tools", "analytics", "done", "complete"])("ignores what an earlier build saved on its %s step", (step) => {
    window.localStorage.setItem("openbox.onboarding.v1", JSON.stringify({ schema_version: 1, step, mode: "org" }));
    expect(readOnboardingProgress()).toBeNull();
  });

  it("drops the earlier build's record once setup finishes", () => {
    window.localStorage.setItem("openbox.onboarding.v1", JSON.stringify({ schema_version: 1, step: "complete", mode: "org" }));
    markOnboardingComplete("standalone");
    expect(window.localStorage.getItem("openbox.onboarding.v1")).toBeNull();
  });

  it("stays cleared after reset", () => {
    markOnboardingComplete("org");
    clearOnboardingProgress();
    expect(readOnboardingProgress()).toBeNull();
  });

  it("rejects malformed records", () => {
    window.localStorage.setItem("openbox.onboarding.v2", JSON.stringify({ schema_version: 2, complete: false, mode: "standalone" }));
    expect(readOnboardingProgress()).toBeNull();
    window.localStorage.setItem("openbox.onboarding.v2", JSON.stringify({ schema_version: 2, complete: true, mode: "surprise" }));
    expect(readOnboardingProgress()).toBeNull();
    window.localStorage.setItem("openbox.onboarding.v2", "{not json");
    expect(readOnboardingProgress()).toBeNull();
  });
});
