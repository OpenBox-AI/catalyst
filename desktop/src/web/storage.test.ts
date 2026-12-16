// @vitest-environment jsdom
// The fixture and snapshot pages keep their storage in memory, as the simulated page does: what they save
// (a finished setup, an uninstall they begin, appearance) never reaches the live page's localStorage.
import { afterEach, describe, expect, it, vi } from "vitest";

vi.mock("@tauri-apps/api/core", () => ({ invoke: vi.fn(), isTauri: () => false, Channel: class {} }));

const real = window.localStorage;
afterEach(() => {
  Object.defineProperty(window, "localStorage", { value: real, configurable: true });
  real.clear();
  vi.resetModules();
});

describe("simulated pages never write the live page's storage", () => {
  it.each([
    ["fixtures", async () => (await import("./fixtures")).fixturesMode()],
    ["snapshot", async () => (await import("./snapshot")).snapshotMode(new URLSearchParams())],
  ])("?data=%s keeps its storage in memory", async (_mode, load) => {
    vi.stubGlobal("fetch", vi.fn(async () => new Response("", { status: 404 })));
    real.clear();
    await load();
    // The page marked setup finished, in the shim it installed.
    expect(window.localStorage).not.toBe(real);
    expect(window.localStorage.getItem("openbox.onboarding.v2")).toContain('"complete":true');
    window.localStorage.setItem("openbox.uninstall-pending", "true");
    expect(real.length).toBe(0);
    vi.unstubAllGlobals();
  });
});
