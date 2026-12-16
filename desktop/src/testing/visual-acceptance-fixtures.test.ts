import { describe, expect, it } from "vitest";
import { VISUAL_AS_OF, activityAcceptanceLines } from "./visual-acceptance-fixtures";

function body(args: string[]) {
  const lines = activityAcceptanceLines(args);
  expect(lines).not.toBeNull();
  return JSON.parse(lines![0]!) as Record<string, any>;
}

describe("Activity visual acceptance fixtures", () => {
  it("refuses a snapshot the app's argv allowlist would refuse", () => {
    expect(activityAcceptanceLines(["today", "--as-of", "2026-11-17T03:54:06.940Z"])).toBeNull();
    expect(activityAcceptanceLines(["review", "--since", "7d", "--as-of", "2026-11-17T03:54:06.940Z"])).toBeNull();
    expect(activityAcceptanceLines(["today", "--as-of", "2026-11-17T03:54:06Z"])).not.toBeNull();
  });

  it("keeps simulated activity paging and provider totals internally consistent", () => {
    const all = body(["activity", "--since", "today"]);
    expect(all.page).toMatchObject({ number: 1, size: 6, total: 14, pages: 3 });
    expect(all.groups).toHaveLength(6);
    expect(all.summary.history_gaps).toBe(1);
    expect(all.groups[1]).not.toHaveProperty("project");
    expect(all.groups[1]).not.toHaveProperty("route");

    const codex = body(["activity", "--since", "7d", "--provider", "codex"]);
    expect(codex.page.total).toBe(5);
    expect(codex.groups.every((group: { provider: string }) => group.provider === "codex")).toBe(true);
    expect(codex.summary.blocked).toBe(codex.groups.reduce((sum: number, group: { outcome_counts: { blocked: number } }) => sum + group.outcome_counts.blocked, 0));

    const third = body(["activity", "--since", "today", "--page", "3", "--as-of", VISUAL_AS_OF]);
    expect(third.page).toMatchObject({ number: 3, total: 14, pages: 3 });
    expect(third.groups).toHaveLength(2);
  });

  it("covers bounded findings and rule pages with incomplete-check labels", () => {
    const today = body(["today"]);
    expect(today.blocked_page).toMatchObject({ total: 12, pages: 2 });
    expect(today.blocked[0].rule_id).toBe("secret_in_tool_call/unscanned");
    expect(today.blocked[0].title).toBe("Input too large to scan for secrets");
    expect(today.blocked[0].command).toContain("\n");
    expect(today.blocked[1].rule_id).toBe("packages_malicious/unparsed");
    expect(today.blocked[1].title).toBe("Command could not be read");
    expect(today.blocked[1]).not.toHaveProperty("command");
    const refreshed = body(["today", "--as-of", "2026-11-16T06:00:00Z"]);
    expect(refreshed).toMatchObject({ date: "2026-11-16", blocked_page: { total: 12, as_of: "2026-11-16T06:00:00Z" } });
    expect(refreshed.acknowledged[0].rule).toBe("raw_rule_key_without_a_catalogue_title");

    const blockedPage2 = body(["today", "--section", "blocked", "--page", "2", "--as-of", VISUAL_AS_OF]);
    expect(blockedPage2.blocked).toHaveLength(2);
    const rules = body(["review", "--since", "30d", "--page", "2", "--as-of", VISUAL_AS_OF]);
    expect(rules.page).toMatchObject({ number: 2, total: 13, pages: 2 });
    expect(rules.rules).toHaveLength(3);
  });

  it("does not invent unsupported or unfrozen routes", () => {
    expect(activityAcceptanceLines(["activity", "--since", "90d"])).toBeNull();
    expect(activityAcceptanceLines(["activity", "--since", "today", "--page", "2"])).toBeNull();
    expect(activityAcceptanceLines(["today", "--as-of", "not-a-timestamp"])).toBeNull();
    expect(activityAcceptanceLines(["today", "--provider", "codex"])).toBeNull();
    expect(activityAcceptanceLines(["review", "--since", "7d", "--unknown", "value"])).toBeNull();
  });
});
