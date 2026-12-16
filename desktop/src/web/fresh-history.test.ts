// A Mac set up from scratch in the simulation stays fresh: protecting an agent changes what Protection
// shows, never the history the sample set holds. The fixture page's `?empty=1` reads through the same filter.
import { afterEach, describe, expect, it } from "vitest";
import { freshMachine, resetState, setUpMachine, simulatedMac, transport } from "./sim/cli";
import { withoutHistory } from "./fresh-history";

async function read(args: string[], stdin?: string) {
  const lines: string[] = [];
  const { code } = await transport.run(args, stdin, (line) => lines.push(line));
  expect(code, args.join(" ")).toBe(0);
  return lines.map((line) => JSON.parse(line) as Record<string, unknown>);
}
const one = async (args: string[], stdin?: string) => (await read(args, stdin))[0]!;
const data = async (args: string[], stdin?: string) => (await one(args, stdin)).data as Record<string, unknown>;
const finopsQuery = JSON.stringify({ from: "2026-11-01", to: "2026-11-30", timezone: "UTC", provider: "", work_type: "", project: "", model: "", group_by: "work_type", sort: "cost" });

describe("a simulated Mac set up from scratch", () => {
  afterEach(() => resetState(setUpMachine()));

  it("keeps no history once setup protects an agent; Protection shows what was protected", async () => {
    resetState(freshMachine());
    await read(["init", "--provider", "claude-code"]);
    const status = await one(["status", "--summary"]);
    expect((status.tools as { provider: string; governed: boolean }[]).filter((tool) => tool.governed).map((tool) => tool.provider)).toEqual(["claude-code"]);
    expect(status.counts).toEqual({ blocked_today: 0, findings_today: 0 });
    expect((await one(["session", "list"])).sessions).toEqual([]);
    expect((await one(["session", "list", "--state", "needs-you"])).sessions).toEqual([]);
    expect(await one(["attention"])).toMatchObject({ groups: [], total_items: 0, total_groups: 0 });
    // As the app asks for it: a cached read carries --no-ingest.
    const checks = await one(["activity", "--since", "today", "--no-ingest"]);
    expect(checks.groups).toEqual([]);
    expect(Object.values(checks.summary as Record<string, number>).every((n) => n === 0)).toBe(true);
    expect((await one(["review", "--since", "7d"])).rules).toEqual([]);
    expect(await one(["today"])).toMatchObject({ blocked: [], allowed: [] });
    expect(await data(["finops", "items", "--query-stdin"], finopsQuery)).toMatchObject({ items: [], total: 0 });
    const cost = await data(["finops", "summary", "--query-stdin"], finopsQuery);
    expect(cost.groups).toEqual([]);
    expect((cost.inclusive as { estimated_usd_nanos: number }).estimated_usd_nanos).toBe(0);
  }, 10000);

  it("still holds the sample history on a Mac that starts set up", async () => {
    resetState(setUpMachine());
    expect(((await one(["session", "list"])).sessions as unknown[]).length).toBeGreaterThan(0);
    expect((await one(["status", "--summary"])).counts).toEqual({ blocked_today: 16, findings_today: 4 });
  });
});

describe("each simulated Mac", () => {
  const run = async (mac: ReturnType<typeof simulatedMac>, args: string[], stdin?: string) => {
    const lines: string[] = [];
    await mac.transport.run(args, stdin, (line) => lines.push(line));
    return JSON.parse(lines[0]!) as Record<string, unknown> & { data?: Record<string, unknown> };
  };
  const RULES = ["rules", "show", "--local", "--repo", "/workspace/openbox"];
  const ruleTexts = async (mac: ReturnType<typeof simulatedMac>) => ((await run(mac, RULES)).rules as { instruction: string }[]).map((r) => r.instruction);
  const addRule = (mac: ReturnType<typeof simulatedMac>, text: string) => run(mac, ["rules", "set", "--repo", "/workspace/openbox"], JSON.stringify({ text }));
  const firstTask = async (mac: ReturnType<typeof simulatedMac>) => ((await run(mac, ["finops", "items", "--query-stdin"], finopsQuery)).data!.items as { id: string; status: string }[])[0]!;

  it("keeps its own sample rules and FinOps statuses, so one Mac's changes never reach another", async () => {
    const page = simulatedMac(setUpMachine());
    const tour = simulatedMac(setUpMachine());
    const pristine = await ruleTexts(tour);
    await addRule(tour, "Never edit the billing service");
    expect(await ruleTexts(tour)).toContain("Never edit the billing service");
    expect(await ruleTexts(page)).toEqual(pristine);
    const task = await firstTask(tour);
    await run(tour, ["finops", "mutate", "--request-stdin"], JSON.stringify({ work_item_id: task.id, status: "abandoned" }));
    expect((await firstTask(tour)).status).toBe("abandoned");
    expect((await firstTask(page)).status).toBe(task.status);
    // The next tour's Mac starts pristine again.
    const next = simulatedMac(setUpMachine());
    expect(await ruleTexts(next)).toEqual(pristine);
    expect((await firstTask(next)).status).toBe(task.status);
  });

  it("starts with no rules when it has no history, shows one added there, and is pristine again once reset", async () => {
    const mac = simulatedMac(freshMachine());
    expect(await ruleTexts(mac)).toEqual([]);
    await addRule(mac, "Ask before deleting files");
    expect(await ruleTexts(mac)).toEqual(["Ask before deleting files"]);
    mac.resetState(freshMachine());
    expect(await ruleTexts(mac)).toEqual([]);
  });
});

describe("withoutHistory", () => {
  it("empties a document's lists, totals, counts and pages, and keeps everything else", () => {
    const line = JSON.stringify({
      schema_version: 1, mode: "standalone", tools: [{ provider: "codex" }], counts: { blocked_today: 16, findings_today: 4 },
      groups: [{ id: 1 }], total_groups: 3, provider_counts: { codex: 3 }, page: { number: 2, size: 5, total: 3, pages: 2, as_of: "x" },
      blocked_page: { number: 1, size: 10, total: 9, pages: 1, as_of: "x" },
    });
    expect(JSON.parse(withoutHistory(line))).toEqual({
      schema_version: 1, mode: "standalone", tools: [{ provider: "codex" }], counts: { blocked_today: 0, findings_today: 0 },
      groups: [], total_groups: 0, provider_counts: {}, page: { number: 1, size: 5, total: 0, pages: 1, as_of: "x" },
      blocked_page: { number: 1, size: 10, total: 0, pages: 1, as_of: "x" },
    });
  });

  it("empties a FinOps document under its data", () => {
    const line = JSON.stringify({ schema_version: 1, kind: "items", data: { items: [{ id: "w" }], total: 1, sequence: 4 } });
    expect(JSON.parse(withoutHistory(line))).toEqual({ schema_version: 1, kind: "items", data: { items: [], total: 0, sequence: 4 } });
  });
});
