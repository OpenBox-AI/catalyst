import { describe, expect, it } from "vitest";
import { action, listDoc, markerGroup, markerItem, turn } from "../testing/timeline-documents";
import { prependOlder } from "./timeline-pages";

const t = (minute: number) => `2026-11-18T16:${String(minute).padStart(2, "0")}:00Z`;
const step = (n: number) => action(n, t(n), "Bash", `{"command":"step ${n}"}`, "ok");
const page = (previous: string | undefined, ...groups: Parameters<typeof listDoc>[0]) => {
  const ids = new Set(groups.flatMap((g) => g.activity_ids));
  const items = [step(1), step(2), step(3), step(4), markerItem(9, t(9), { kind: "compact", trigger: "auto" })].filter((i) => ids.has(i.activity_id));
  return listDoc(groups, items, { page: { size: 25, total: 5, next_cursor: "", ...(previous ? { previous_cursor: previous } : {}) } });
};

describe("prependOlder", () => {
  it("rejoins the turn a page edge split, keeping the outer continuation marks", () => {
    const older = page("oldest", turn([step(1), step(2)], { continued_before: true, continued_after: true }));
    const newer = page("older", turn([step(3), step(4)], { continued_before: true }));
    const whole = prependOlder(older, newer);
    expect(whole.groups).toHaveLength(1);
    expect(whole.groups[0]).toMatchObject({ activity_ids: [step(1), step(2), step(3), step(4)].map((s) => s.activity_id), continued_before: true, continued_after: false });
    expect(whole.items.map((i) => i.activity_id)).toEqual(whole.groups[0]!.activity_ids);
    expect(whole.page.previous_cursor).toBe("oldest");
  });

  it("keeps two turns that only meet at the edge apart, and never merges a marker", () => {
    const twoTurns = prependOlder(page(undefined, turn([step(1), step(2)], { turn_id: "a" })), page("older", turn([step(3)], { turn_id: "b" })));
    expect(twoTurns.groups.map((g) => g.turn_id)).toEqual(["a", "b"]);
    expect(twoTurns.page.previous_cursor).toBeUndefined();
    const marker = markerItem(9, t(9), { kind: "compact", trigger: "auto" });
    const withMarker = prependOlder(page(undefined, turn([step(1)], { continued_after: true })), page("older", markerGroup(marker), turn([step(2)], { continued_before: true })));
    expect(withMarker.groups.map((g) => g.kind)).toEqual(["turn", "marker", "turn"]);
  });
});
