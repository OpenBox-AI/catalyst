import { afterEach, expect, test, vi } from "vitest";
import { asOfNow, nextAsOf } from "./as-of";

// The form desktop/src-tauri/src/argv.rs `is_as_of` accepts.
const ALLOWED = /^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/;

afterEach(() => { vi.useRealTimers(); });

test("a snapshot drops milliseconds so the argv allowlist accepts it", () => {
  vi.useFakeTimers({ now: new Date("2026-11-17T03:54:06.940Z") });
  expect(asOfNow()).toBe("2026-11-17T03:54:06Z");
  expect(asOfNow()).toMatch(ALLOWED);
});

test("a refresh within the same second still moves the snapshot forward", () => {
  vi.useFakeTimers({ now: new Date("2026-11-17T03:54:06.100Z") });
  expect(nextAsOf("2026-11-17T03:54:06Z")).toBe("2026-11-17T03:54:07Z");
  vi.setSystemTime(new Date("2026-11-17T03:55:00.500Z"));
  expect(nextAsOf("2026-11-17T03:54:06Z")).toBe("2026-11-17T03:55:00Z");
});
