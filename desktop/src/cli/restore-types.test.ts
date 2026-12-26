import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { createBridge, type CliTransport } from "./bridge";
import { isRestore, isRestoreDiff } from "./types";

const golden = (name: string) => JSON.parse(readFileSync(join(__dirname, "__fixtures__", `restore__${name}.json.golden`), "utf8"));
/** The CLI prints a `--json` document on one line. */
const oneLine = (value: unknown): CliTransport => ({
  async run(_args, _stdin, onLine) {
    onLine(JSON.stringify(value));
    return { code: 0, stderr: "" };
  },
});

describe("restore diff documents", () => {
  it("reads what restoring would change in one file, and is not taken for a restore document", () => {
    for (const name of ["diff", "diff-restored-file"]) {
      const body = golden(name);
      expect(isRestoreDiff(body), name).toBe(true);
      expect(isRestore(body), name).toBe(false);
    }
    const conflict = golden("diff");
    expect(conflict).toMatchObject({ path: "a.txt", action: "conflict", added: 1, removed: 1 });
    expect(conflict.diff).toContain("-newer\n+one edited\n");
    expect(isRestoreDiff(golden("dry-run"))).toBe(false);
  });
});

describe("restore documents", () => {
  it("accepts every document the CLI prints, through the bridge as one document", async () => {
    for (const name of ["dry-run", "restored", "overwritten", "nothing-to-restore"]) {
      const body = golden(name);
      expect(isRestore(body), name).toBe(true);
      const out = await createBridge(oneLine(body)).runCli(["restore", body.snapshot.id, "--dry-run"]).done;
      expect(out).toEqual({ kind: "document", body });
    }
  });

  it("reads the plan and what was done from the CLI's own words", () => {
    const dry = golden("dry-run");
    expect(dry).toMatchObject({ dry_run: true, plan: [{ path: "a.txt", action: "conflict" }, { path: "b.txt", action: "restore" }] });
    expect(dry.result).toBeUndefined();
    expect(golden("restored").result).toMatchObject({ restored: expect.any(Array), refused: ["a.txt"] });
    const over = golden("overwritten");
    expect(over.result.safety_snapshot).toMatch(/^[0-9a-f]{12}$/);
    expect(golden("nothing-to-restore").plan).toEqual([]);
  });

  it("reads the digest of the changed files and what each holds now, which an overwrite passes back", () => {
    const dry = golden("dry-run");
    expect(dry.conflicts_digest).toMatch(/^[0-9a-f]{64}$/);
    expect(dry.plan.find((c: { action: string }) => c.action === "conflict").current).toMatch(/^[0-9a-f]{40}$/);
    expect(golden("nothing-to-restore").conflicts_digest).toBeUndefined();
    expect(isRestore({ ...dry, conflicts_digest: "not-a-digest" })).toBe(false);
    expect(isRestore({ ...dry, conflicts_digest: dry.conflicts_digest.toUpperCase() })).toBe(false);
  });

  it("reads why each file is in the plan and which removals git still has staged, and refuses a reason it does not know", () => {
    const dry = golden("dry-run");
    expect(dry.plan.map((c: { reason: string }) => c.reason)).toEqual(["changed_after_command", "left_by_command"]);
    expect(isRestore({ ...dry, staged_removals: ["b.txt"] })).toBe(true);
    expect(isRestore({ ...dry, staged_removals: [1] })).toBe(false);
    expect(isRestore({ ...dry, plan: [{ path: "a.txt", action: "conflict", reason: "unverified" }] })).toBe(true);
    expect(isRestore({ ...dry, plan: [{ path: "a.txt", action: "conflict", reason: "whatever" }] })).toBe(false);
  });

  it("accepts the answer of a restore that wrote nothing because the changed files were not the ones shown", () => {
    const doc = golden("restored");
    const stale = { ...doc, result: { restored: [], deleted: [], refused: [], failed: [], stale_preview: true } };
    expect(isRestore(stale)).toBe(true);
    expect(isRestore({ ...stale, result: { ...stale.result, stale_preview: "yes" } })).toBe(false);
  });

  it("rejects a document of another version, a missing plan, or an action it does not know", () => {
    const doc = golden("restored");
    expect(isRestore({ ...doc, schema_version: undefined })).toBe(false);
    expect(isRestore({ ...doc, plan: undefined })).toBe(false);
    expect(isRestore({ ...doc, plan: [{ path: "a.txt", action: "overwrite" }] })).toBe(false);
    expect(isRestore({ ...doc, snapshot: { ...doc.snapshot, id: undefined } })).toBe(false);
    expect(isRestore({ ...doc, result: { ...doc.result, failed: null } })).toBe(false);
  });
});
