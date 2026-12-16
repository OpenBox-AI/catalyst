import { describe, expect, it } from "vitest";
import { sampleRules } from "./sample-rules";

const REPO = "/workspace/openbox";
const parse = (lines: string[] | undefined) => JSON.parse(lines?.[0] ?? "{}") as Record<string, unknown>;

function rulesOf(cli: ReturnType<typeof sampleRules>) {
  return (parse(cli(["rules", "show", "--local", "--repo", REPO], undefined)).rules as { label: string; on_violation: string }[]);
}
const actionOf = (cli: ReturnType<typeof sampleRules>, id: string) => rulesOf(cli).find((r) => r.label === id)?.on_violation;
const set = (cli: ReturnType<typeof sampleRules>, input: Record<string, unknown>) => parse(cli(["rules", "set", "--repo", REPO], JSON.stringify(input)));

describe("sample rules", () => {
  it("shows every rule's action, a not-yet-checked one included, and whether its file sets it", () => {
    const cli = sampleRules();
    const writtenOf = (id: string) => (rulesOf(cli).find((r) => r.label === id) as { on_violation_written?: string } | undefined)?.on_violation_written;
    expect(actionOf(cli, "keep-legacy-api-frozen")).toBe("block");
    expect(writtenOf("keep-legacy-api-frozen")).toBe("");
    expect(writtenOf("migrations-need-review")).toBe("acknowledge");
    expect(actionOf(cli, "migrations-need-review")).toBe("acknowledge");
    expect(actionOf(cli, "start-from-desktop-branch")).toBe("warn");
  });

  it("keeps a rule's own action when a save leaves it out, and writes a given one", () => {
    const cli = sampleRules();
    const exact = { method: "exact", explanation: "Blocks writes.", check: { expr: 'changed("src/legacy/**")' } };
    set(cli, { id: "keep-legacy-api-frozen", text: "Never change files under src/legacy", compiled: exact });
    expect(actionOf(cli, "keep-legacy-api-frozen")).toBe("block");
    set(cli, { id: "keep-legacy-api-frozen", text: "Never change files under src/legacy", on_violation: "warn", compiled: exact });
    expect(actionOf(cli, "keep-legacy-api-frozen")).toBe("warn");
  });

  it("writes acknowledge for an AI-judged save of a rule whose file says block, when the action is left out", () => {
    const cli = sampleRules();
    set(cli, { id: "keep-legacy-api-frozen", text: "Never change files under src/legacy", on_violation: "block", compiled: { method: "exact", explanation: "Blocks.", check: { expr: "e" } } });
    const out = set(cli, { id: "keep-legacy-api-frozen", text: "Keep legacy code frozen", compiled: { method: "judged", explanation: "Asks you." } });
    expect(out.event).toBeUndefined();
    expect(actionOf(cli, "keep-legacy-api-frozen")).toBe("acknowledge");
  });

  it("refuses Block or Approval Required on an AI-judged rule, as the CLI does", () => {
    const cli = sampleRules();
    const judged = { method: "judged", explanation: "Asks you." };
    for (const action of ["block", "approve"]) {
      const out = set(cli, { id: "migrations-need-review", text: "Migrations need review", on_violation: action, compiled: judged });
      expect(out.event).toBe("error");
    }
    expect(actionOf(cli, "migrations-need-review")).toBe("acknowledge");
    // Warn and Ask Me are fine.
    expect(set(cli, { id: "migrations-need-review", text: "Migrations need review", on_violation: "warn", compiled: judged }).event).toBeUndefined();
    expect(actionOf(cli, "migrations-need-review")).toBe("warn");
  });
});

describe("sample rules in probation", () => {
  const BILLING = "/workspace/billing-api";
  const show = (cli: ReturnType<typeof sampleRules>) =>
    (parse(cli(["rules", "show", "--local", "--repo", BILLING], undefined)).rules as { label: string; status: string; probation?: { offer: boolean; reminder: boolean; confirmed_real: number } }[])
      .find((r) => r.label === "never-edit-generated-client");

  it("confirms an action as real, then arms the rule", () => {
    const cli = sampleRules();
    expect(show(cli)).toMatchObject({ status: "probation", probation: { offer: false, reminder: true } });
    parse(cli(["rules", "confirm-real", "--repo", BILLING, "never-edit-generated-client", "inv-sample-generated-1"], undefined));
    expect(show(cli)?.probation).toMatchObject({ offer: true, confirmed_real: 1 });
    parse(cli(["rules", "arm", "--repo", BILLING, "never-edit-generated-client"], undefined));
    expect(show(cli)).toMatchObject({ status: "active" });
    expect(show(cli)?.probation).toBeUndefined();
    // Another simulated Mac keeps its own copy.
    expect(show(sampleRules())?.status).toBe("probation");
  });

  it("keeps the rule in probation when it is edited", () => {
    const cli = sampleRules();
    parse(cli(["rules", "set", "--repo", BILLING], JSON.stringify({ id: "never-edit-generated-client", text: "Never edit the generated client", compiled: { method: "exact", explanation: "Blocks.", check: { expr: "x" } } })));
    expect(show(cli)?.status).toBe("probation");
  });
});
