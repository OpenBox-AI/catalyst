// The simulated resource lane: the CLI's own `resources status` and `resources review` goldens (two agent
// sessions sharing memory, something an ended session left, a waiting request, an approval from a terminal,
// a leak, a stop, and four decisions), their times moved to end now, changed in place by the verbs the
// Resources page runs. Each answer is one line, as the CLI prints it with --json.
import statusGolden from "../../cli/__fixtures__/resources__status.json.golden?raw";
import reviewGolden from "../../cli/__fixtures__/resources__review.json.golden?raw";
import type { ResourcesDecision, ResourcesReview, ResourcesStatus } from "../../cli/resources-types";

/** The goldens' clock (sampleResourcesAt in cmd/openbox/resourcesdesktop_test.go). */
const GOLDEN_AT = Date.parse("2026-12-07T10:00:00Z");
const STAMP = /"(\d{4}-\d\d-\d\dT[\d:.]+Z)"/g;

/** A golden with every time moved by the same amount, so the sample's "now" is now. */
function shifted<T>(text: string, now: number): T {
  const shift = now - GOLDEN_AT;
  return JSON.parse(text.replace(STAMP, (_, at: string) => JSON.stringify(new Date(Date.parse(at) + shift).toISOString()))) as T;
}

const line = (value: object) => JSON.stringify({ schema_version: 1, ...value });

/**
 * One simulated Mac's resource lane. `history`: the sample sessions and decisions are there; a Mac set up
 * from scratch has a running lane with nothing in it yet.
 */
export function sampleResources(history: boolean, now: () => number = Date.now) {
  const status = shifted<ResourcesStatus>(statusGolden, now());
  const review = shifted<ResourcesReview>(reviewGolden, now());
  if (!history) {
    Object.assign(status, { leases: {}, resources: {}, sessions: {}, questions: {}, approvals: {}, waiters: [], stopped: [], leaks: [], freed_today_mb: 0, freed_week_mb: 0 });
    review.decisions = [];
    Object.assign(review, { reviewed: 0, wrong: 0, false_rate: -1 });
  }
  const resources = () => (status.resources ??= {});
  const decisions = (): ResourcesDecision[] => (review.decisions ??= []);
  const tally = () => {
    const marked = decisions().filter((d) => d.verdict);
    review.reviewed = marked.length;
    review.wrong = marked.filter((d) => d.verdict === "wrong").length;
    review.false_rate = marked.length ? review.wrong / marked.length : -1;
  };

  /** The answer to `openbox resources …` (args without --json), or undefined for another command. */
  return (args: string[]): string[] | undefined => {
    if (args[0] !== "resources") return undefined;
    const verb = args[1];
    const pos = args.slice(2).filter((a) => !a.startsWith("-"));
    const id = pos[0] ?? "";
    switch (verb) {
      case "status":
        return [line(status)];
      case "review": {
        if (args[2] !== "mark") return [line(review)];
        const [, decision, verdict] = pos;
        const d = decisions().find((x) => x.id === decision);
        if (d && (verdict === "right" || verdict === "wrong")) d.verdict = verdict;
        tally();
        return [line(review)];
      }
      case "stop": {
        const r = resources()[id];
        if (r) {
          delete resources()[id];
          (status.stopped ??= []).push({ resource: r, stopped_at: new Date(now()).toISOString(), freed_mb: r.mem_mb, why: "you stopped it", by: "you" });
        }
        return [line({ restart: `openbox resources restore ${id}` })];
      }
      case "restore": {
        const at = (status.stopped ?? []).findIndex((s) => s.resource.id === id);
        if (at >= 0) {
          const [s] = status.stopped!.splice(at, 1);
          resources()[id] = { ...s!.resource, paused_at: undefined, next_step: undefined, next_at: undefined };
        }
        return [line({ granted: true, lease: { id: "simlease", kind: "restore" } })];
      }
      case "pin":
      case "unpin": {
        const r = resources()[id];
        if (r) Object.assign(r, verb === "pin" ? { pinned: true, next_step: undefined, next_at: undefined, paused_at: undefined } : { pinned: false });
        return [line({ pinned: verb === "pin" })];
      }
      case "resume": {
        const all = args.includes("--all");
        let n = 0;
        for (const r of Object.values(resources())) if ((all || r.id === id) && r.paused_at) { r.paused_at = undefined; n++; }
        return [line({ n })];
      }
      case "release": {
        const had = status.leases?.[id] !== undefined;
        if (status.leases) delete status.leases[id];
        return [line({ n: had ? 1 : 0 })];
      }
      case "approve":
      case "deny": {
        const a = status.approvals?.[id];
        if (a) a.state = verb === "approve" ? "approved" : "denied";
        return [line({ approval: a ?? { id, state: "expired" } })];
      }
      case "leak": {
        const [answer, leak] = pos;
        const l = (status.leaks ?? []).find((x) => x.id === leak);
        if (l && answer === "dismiss") l.dismissed = true;
        if (l && answer === "accept") status.leaks = status.leaks!.filter((x) => x.id !== leak);
        return [line({ n: l ? 1 : 0, note: answer === "accept" ? "stopping it" : "left alone" })];
      }
      case "config": {
        const value = args[args.indexOf("--dry-run") + 1];
        if (value === "true" || value === "false") status.config.dry_run = value === "true";
        return [line(status.config)];
      }
      case "collect":
        return [line({ n: 0, note: "nothing ended sessions left is running" })];
      default:
        return undefined;
    }
  };
}
