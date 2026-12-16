// The simulated Mac (the web page's `?data=sim`, and every tour's example data) reads like one user's
// machine: its pages agree with each other, and nothing on them is a layout fixture.
import { describe, expect, it } from "vitest";
import { setUpMachine, simulatedMac } from "./sim/cli";
import { STORY_AS_OF } from "./sim/sample-story";

const { transport } = simulatedMac(setUpMachine());
async function one(args: string[], stdin?: string) {
  const lines: string[] = [];
  const { code } = await transport.run(args, stdin, (line) => lines.push(line));
  expect(code, args.join(" ")).toBe(0);
  return JSON.parse(lines[0]!) as Record<string, any>;
}

describe("the simulated Mac's story", () => {
  it("agrees with itself across pages", async () => {
    const status = await one(["status", "--summary"]);
    const activity = await one(["activity", "--since", "today"]);
    const today = await one(["today"]);
    const attention = await one(["attention"]);
    // Overview's figures are Activity's.
    expect(status.counts.blocked_today).toBe(activity.summary.blocked);
    expect(status.counts.findings_today).toBe(today.blocked.length + today.allowed.length);
    // The Decisions count (banner and sidebar) is the decisions its groups hold.
    expect(attention.total_items).toBe(attention.groups.reduce((n: number, g: { item_count: number }) => n + g.item_count, 0));
    expect(attention.total_groups).toBe(attention.groups.length);
    // Grouped by project and session: one card per project, and a reference like the agent's chat shows.
    const projects = attention.groups.map((g: { project: string }) => g.project);
    expect(new Set(projects).size).toBe(projects.length);
    for (const g of attention.groups) expect(g.items[0].question_id).toMatch(/^q-[0-9a-f]{6}$/);
    // Active sessions are the ones waiting on you and the ones on track, and every session is one of them.
    const needsYou = await one(["session", "list", "--state", "needs-you"]);
    const onTrack = await one(["session", "list", "--state", "on-track"]);
    const all = await one(["session", "list"]);
    expect(needsYou.page.total + onTrack.page.total).toBe(all.page.total);
    // Each protected agent is plainly Protected and was last seen with its latest session, today.
    const protectedTools = status.tools.filter((t: { governed: boolean }) => t.governed);
    for (const tool of protectedTools) {
      // Its hooks are administrator-owned; Muse Code's are in the developer's own settings on macOS.
      expect(tool.hooks_state, tool.provider).toBe(tool.provider === "muse" ? "user_level" : "managed");
      const latest = all.sessions.find((s: { tool: string }) => s.tool === tool.provider)?.updated_at;
      expect(tool.coverage.hooks.observed_at, tool.provider).toBe(latest);
      // Times are relative to now: a protected agent was last seen minutes ago.
      expect(Date.now() - Date.parse(latest)).toBeLessThan(60 * 60_000);
    }
    // Only protected agents have history.
    const agents = new Set(protectedTools.map((t: { provider: string }) => t.provider));
    for (const row of [...all.sessions.map((s: { tool: string }) => s.tool), ...attention.groups.map((g: { provider: string }) => g.provider), ...activity.groups.map((g: { provider: string }) => g.provider)]) {
      expect(agents.has(row), row).toBe(true);
    }
    // Activity reports no gap in its history.
    expect(activity.summary.history_gaps).toBe(0);
  });

  it("has no layout fixtures in what the pages show", async () => {
    const reads = await Promise.all([
      one(["session", "list"]), one(["attention"]), one(["activity", "--since", "today"]), one(["activity", "--since", "7d"]),
      one(["today"]), one(["review", "--since", "7d"]), one(["review", "--since", "30d"]),
    ]);
    const text = JSON.stringify(reads);
    for (const fixture of [/fixture/i, /Unknown project/i, /extremely-long/i, /responsive-layout/i, /implementation identifiers/i, /[À-ỹ]/]) {
      expect(text).not.toMatch(fixture);
    }
  });

  it("gives a session's Work Receipts only its own tasks, at its share, adding up to its total, all this week", async () => {
    const { sessions } = await one(["session", "list"]);
    const finops = (kind: string, query: Record<string, unknown>) => one(["finops", kind, "--query-stdin"], JSON.stringify(query));
    const { data: all } = await finops("items", {});
    for (const session of sessions as { session_ref: string; goal: { text: string } }[]) {
      const { data: items } = await finops("items", { session_ref: session.session_ref });
      const { data: receipt } = await finops("receipt", { session_ref: session.session_ref, limit: 20 });
      // A session works on the task named by its goal, and on nothing else.
      for (const item of items.items) expect(item.title, session.goal.text).toBe(session.goal.text);
      const listed = items.items.reduce((n: number, item: { totals: { estimated_usd_nanos: number } }) => n + item.totals.estimated_usd_nanos, 0);
      expect(receipt.summary.coding.estimated_usd_nanos, session.goal.text).toBe(listed);
      // The whole task is the same from a session as from FinOps, so "vs. Typical" agrees in both.
      for (const item of items.items as { id: string; whole_item_totals: unknown; baseline?: unknown }[]) {
        const same = (all.items as typeof item[]).find((other) => other.id === item.id)!;
        expect(item.whole_item_totals, session.goal.text).toEqual(same.whole_item_totals);
        expect(item.baseline, session.goal.text).toEqual(same.baseline);
      }
    }
    // A session's timeline ends at the last activity Sessions lists for it.
    for (const session of sessions as { session_ref: string; updated_at: string }[]) {
      const timeline = await one(["timeline", "--session-ref", session.session_ref, "--from-end"]);
      const stamps = JSON.stringify(timeline).match(/\d{4}-\d\d-\d\dT[\d:.]+Z/g)!.map(Date.parse);
      expect(Math.max(...stamps), session.session_ref).toBe(Date.parse(session.updated_at));
    }
    // FinOps's tasks were worked on this week.
    const { data: week } = await finops("items", {});
    for (const item of week.items) expect(Date.parse(STORY_AS_OF) - Date.parse(item.last_activity), item.title).toBeLessThan(7 * 86_400_000);
    // "Refactor approval queue" is the one worked on last, within the last day (a calendar date would fail just
    // after midnight, when its last activity, minutes ago, falls on the day before).
    const refactor = week.items.find((item: { title: string }) => item.title === "Refactor approval queue");
    const latest = Math.max(...week.items.map((item: { last_activity: string }) => Date.parse(item.last_activity)));
    expect(Date.parse(refactor.last_activity)).toBe(latest);
    expect(Date.parse(STORY_AS_OF) - latest).toBeLessThan(86_400_000);
  });
});
