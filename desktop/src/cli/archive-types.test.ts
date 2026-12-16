import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { archiveScope, isArchiveBundle, isArchiveList } from "./archive-types";

const saved = () => JSON.parse(readFileSync(join(__dirname, "__fixtures__/evidence__saved.json.golden"), "utf8"));

describe("preserved evidence documents", () => {
  it("accepts the real CLI receipt and rejects changed scope or incomplete schema", () => {
    const doc = saved();
    expect(isArchiveBundle(doc)).toBe(true);
    expect(archiveScope(doc.bundle.id)).toBe(doc.session_ref);
    for (const changed of [
      { ...doc, schema_version: 2 },
      { ...doc, session_ref: `sref1_${"b".repeat(64)}` },
      { ...doc, bundle: { ...doc.bundle, completeness: "complete" } },
      { ...doc, bundle: { ...doc.bundle, missing_parts: [null] } },
      { ...doc, bundle: { ...doc.bundle, saved_at: "not a date" } },
      { ...doc, bundle: { ...doc.bundle, schema_version: 2 } },
    ]) expect(isArchiveBundle(changed)).toBe(false);
  });

  it("allows global browsing but rejects a scoped list containing another session", () => {
    const { bundle } = saved();
    const list = { schema_version: 1, mode: "list", session_ref: "", used_bytes: 300, budget_bytes: 1024, items: [{ ...bundle, bytes: 300 }], unavailable: [] };
    expect(isArchiveList(list)).toBe(true);
    expect(isArchiveList({ ...list, session_ref: bundle.session_ref })).toBe(true);
    expect(isArchiveList({ ...list, session_ref: `sref1_${"b".repeat(64)}` })).toBe(false);
    expect(isArchiveList({ ...list, items: [], unavailable: [{ id: "../../private", bytes: 1, reason: "unreadable" }] })).toBe(false);
    expect(isArchiveList({ ...list, budget_bytes: 0 })).toBe(false);
    expect(isArchiveList({ ...list, used_bytes: -1 })).toBe(false);
  });
});
