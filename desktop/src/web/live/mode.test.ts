// @vitest-environment jsdom
import { beforeEach, describe, expect, it, vi } from "vitest";
import type { CliTransport } from "../../cli/bridge";
import { markOnboardingComplete, readOnboardingProgress } from "../../onboarding-progress";

const transport = vi.hoisted(() => ({ run: vi.fn<CliTransport["run"]>() }));
vi.mock("./client", () => ({
  httpTransport: () => transport,
  desktopOnlyStandIns: (inner: CliTransport) => inner,
  httpStoreReader: vi.fn(async () => ({ kind: "fallback", reason: "store_missing" })),
  liveBinary: vi.fn(async () => ({ bin: "/test/openbox", source: "bundled" })),
}));
const { liveMode } = await import("./mode");

describe("live preview setup bootstrap", () => {
  beforeEach(() => {
    localStorage.clear();
    vi.clearAllMocks();
    transport.run.mockImplementation(async (_args, _stdin, onLine) => {
      onLine(JSON.stringify({ schema_version: 1, tools: [{ provider: "claude-code", installed: true, governed: true, selected: true }], checker_options: [] }));
      return { code: 0, stderr: "" };
    });
  });

  it("does not turn governed hooks into persisted completion", async () => {
    const mode = await liveMode(new URLSearchParams());
    expect(transport.run).not.toHaveBeenCalled();
    const checked = await mode.platform.setupPrerequisites();
    expect(checked.tools[0]?.governed).toBe(true);
    expect(checked.setup_complete).toBeUndefined();
    expect(checked.setup_blocked_reason).toContain("Catalyst desktop app");
    expect(readOnboardingProgress()).toBeNull();
    expect(transport.run.mock.calls.map(([args]) => args)).toEqual([["setup", "prerequisites"]]);
  });

  it.each(["", "onboarding=welcome"])("preserves existing completion when visiting %s", async (query) => {
    markOnboardingComplete("org");
    const before = localStorage.getItem("openbox.onboarding.v2");
    const mode = await liveMode(new URLSearchParams(query));
    await mode.platform.setupPrerequisites();
    expect(localStorage.getItem("openbox.onboarding.v2")).toBe(before);
    expect(readOnboardingProgress()?.mode).toBe("org");
  });
});
