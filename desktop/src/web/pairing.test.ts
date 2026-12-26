// The pairing guard: the web page stays paired with the desktop app because every command the app may
// run (the allow-list contract generated from src-tauri/src/argv.rs) gets a simulated answer from the
// one simulated CLI, and passes the live bridge's own checks. A new allow-listed command fails this
// test by name until the simulation answers it.
import { describe, expect, it, vi } from "vitest";
import contract from "../testing/cli-allow-list.json";
import { NO_SIM_ANSWER, transport } from "./sim/cli";
import { validateArgv } from "./live/argv";

interface FlagSpec { name: string; kind: string; choices?: string[] }
interface CommandSpec { path: string[]; flags: FlagSpec[]; required: string[] }
const commands = contract.commands as CommandSpec[];

const REF = `sref1_${"1".padStart(64, "0")}`;
/** A valid value for each patterned flag kind (closed sets take their first choice). */
const SAMPLE_VALUE: Record<string, (flag: FlagSpec) => string> = {
  provider: () => "claude-code",
  session_ref: () => REF,
  digest: () => "a".repeat(64),
  command_prefix: () => "git push",
  rule_about: () => "change src/**",
  session_id: () => "session-01",
  model_id: () => "claude-sonnet-5-5",
  abs_path: () => "/workspace/openbox",
  work_item_id: () => "wi_sample",
  text: () => "it was expected",
  storage_key: () => "3f9a0c1e7b24",
  storage_gib: () => "10",
  free_percent: () => "10",
  retention_days: () => "14",
  goal_revision: () => "2",
  page: () => "1",
  as_of: () => "2026-11-13T06:00:00Z",
  since: () => "7d",
  cursor: () => "sim-cursor-1",
  timeline_opaque: () => "snapshot1",
  timeline_page: () => "1",
  timeline_id: (f) => `${f.name === "--evidence-id" ? "e1_" : "a1_"}${"0".repeat(64)}`,
};

/** The positionals a verb takes, where it takes any (argv.rs's checks). */
const SAMPLE_POSITIONALS: Record<string, string[]> = {
  "safety preset": ["recommended"],
  "safety set": ["dangerous_commands", "enforce"],
  "safety report": ["f-open", "false-alarm", "it was expected"],
  "checks wrong": ["5f0c1a7e9b3d4e2f8a6c0d1b2e3f4a5b"],
  "rules arm": ["rule-1"],
  "rules mode": ["rule-1", "enforcement"],
  "rules scope": ["rule-1"],
  "rules confirm-real": ["rule-1", "5f0c1a7e9b3d4e2f"],
  "session goal set": ["Ship the web page"],
  "session constraint add": ["Do not touch billing"],
  "session constraint remove": ["C-1"],
  "session ack": ["C-1", "exception", "approved by the owner"],
  "session answer": ["Q-1", "continue"],
  "session review-handoff": [REF],
  "session return-handoff": [REF, "a".repeat(64)],
  "session authorize-handoff": [REF, "a".repeat(64)],
  "session dismiss-handoff": [REF, "a".repeat(64)],
  "session recheck-handoff": [REF, "a".repeat(64)],
  "session drift allow-once": ["D-7A3F19C2B4E60D18"],
  trace: ["session-01"],
  restore: ["3fa9c1d2b4e6"],
  "storage preview": ["keep", "c40e8b2a6f17"],
  "storage apply": ["keep", "c40e8b2a6f17", "a".repeat(64)],
  "storage restore": ["20261207T101112Z-0a1b2c3d"],
  "storage empty": ["20261207T101112Z-0a1b2c3d"],
  "resources review mark": ["d8", "wrong"],
  "resources stop": ["srv:48211"],
  "resources restore": ["srv:39102"],
  "resources pin": ["vm:docker"],
  "resources unpin": ["vm:docker"],
  "resources resume": ["sim:6F1C2D"],
  "resources release": ["a1b2c3d4"],
  "resources approve": ["0badc0de"],
  "resources deny": ["0badc0de"],
  "resources leak": ["dismiss", "lk42"],
  "resources incident": ["ra07", "allow"],
  "vault answer": ["3c4d5e6f7a8b"],
  "vault account remove": ["staging-admin"],
  "vault revoke": ["g0a1b2c3d4e5f"],
};

/** Flags a verb needs beyond its required ones (argv.rs's combination checks). */
const SAMPLE_FLAGS: Record<string, string[]> = {
  "rules show": ["--local", "--repo", "/workspace/openbox"],
  "resources config": ["--runaway-stop=true"],
  "storage config": ["--retention-days", "14"],
  "rules scope": ["--about", "change src/**"],
  "vault answer": ["--approve"],
};

/** What each verb reads on stdin, as the app sends it. */
const SAMPLE_STDIN: Record<string, Record<string, unknown>> = {
  "setup runtime": { action: "status", provider: "claude-code" },
  "finops summary": { period: "7d" },
  "finops items": { text: "" },
  "finops receipt": { work_item_id: "wi_sample" },
  "finops mutate": { work_item_id: "wi_sample", status: "completed" },
  "finops settings": { action: "clear" },
  "config set": { key: "retention_days", value: 7 },
  "evidence list": {},
  "evidence show": { id: "x" },
  "evidence preserve": { session_ref: REF, snapshot: "snapshot1", activity_id: `a1_${"0".repeat(64)}` },
  "evidence delete": { id: "x" },
  "session protection set": { paths: ["billing/**"] },
  "session protection remove": { paths: ["billing/**"] },
  "rules set": { rules: [] },
  "vault account save": { account: { name: "sim-login", kind: "password", username: "sim" }, material: { password: "synthetic" } },
};

/** One argv the app could send for a command: its path, its required flags and its positionals. */
function sampleArgv(spec: CommandSpec): string[] {
  const flags = spec.required.flatMap((name) => {
    const flag = spec.flags.find((f) => f.name === name)!;
    if (flag.kind === "switch") return [name];
    return [name, flag.choices?.[0] ?? SAMPLE_VALUE[flag.kind]!(flag)];
  });
  const verb = spec.path.join(" ");
  return [...spec.path, ...flags, ...(SAMPLE_FLAGS[verb] ?? []), ...(SAMPLE_POSITIONALS[verb] ?? [])];
}

describe("pairing guard: the simulated CLI answers every allow-listed command", () => {
  it("knows a sample for every flag kind in the contract", () => {
    const kinds = new Set(commands.flatMap((c) => c.flags.filter((f) => f.kind !== "switch" && !f.choices).map((f) => f.kind)));
    expect([...kinds].filter((k) => !SAMPLE_VALUE[k])).toEqual([]);
  });

  it.each(commands.map((c) => [c.path.join(" "), c] as const))("`openbox %s` has a simulated answer", async (verb, spec) => {
    const args = sampleArgv(spec);
    // The sample is a command the app could really send: the live bridge accepts it.
    expect(validateArgv(args), `the sample for \`openbox ${verb}\` is refused`).not.toHaveProperty("refusal");
    const lines: string[] = [];
    const stdin = SAMPLE_STDIN[verb];
    const warn = vi.spyOn(console, "warn").mockImplementation(() => undefined);
    const exit = await transport.run(args, stdin === undefined ? undefined : JSON.stringify(stdin), (l) => lines.push(l));
    warn.mockRestore();
    expect(exit.stderr, `no simulated answer for \`openbox ${verb}\` (sent: openbox ${args.join(" ")})`).not.toBe(NO_SIM_ANSWER);
    expect(lines.length, `\`openbox ${verb}\` printed nothing`).toBeGreaterThan(0);
  });

  it("answers a restore as the CLI does: an overwrite goes ahead only with the digest the dry run reported", async () => {
    const ask = async (args: string[]) => {
      const lines: string[] = [];
      await transport.run(args, undefined, (l) => lines.push(l));
      return JSON.parse(lines[0]!);
    };
    const id = "3fa9c1d2b4e6";
    const dry = await ask(["restore", id, "--dry-run"]);
    expect(dry.conflicts_digest).toMatch(/^[0-9a-f]{64}$/);
    const wrong = await ask(["restore", id, "--overwrite-changed", "--conflicts-digest", "0".repeat(64)]);
    expect(wrong.result).toMatchObject({ restored: [], deleted: [], stale_preview: true });
    const right = await ask(["restore", id, "--overwrite-changed", "--conflicts-digest", dry.conflicts_digest]);
    expect(right.snapshot.id).toBe(id);
    expect(right.result.restored).toContain("src/billing/rates.ts");
    expect(right.result.stale_preview).toBeUndefined();
  });

  it("fails by name on a command the simulation cannot answer", async () => {
    const exit = await transport.run(["not-a-command"], undefined, () => undefined);
    expect(exit).toEqual({ code: 1, stderr: NO_SIM_ANSWER });
  });
});
