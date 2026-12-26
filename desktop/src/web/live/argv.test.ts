// The live bridge's argv checks are a port of src-tauri/src/argv.rs; these tests keep the port paired
// with the Rust source (every verb, its check and whether it changes state) and repeat the Rust tests'
// refusals and canonical orderings.
import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";
import contract from "../../testing/cli-allow-list.json";
import { cancellable, CHECKS, finopsInputRefusal, holdsStdin, inputRefusal, QUERY_DOCUMENT_CAP, validateArgv, type LiveCommand } from "./argv";

const REF = `sref1_${"a".repeat(64)}`;
const camel = (snake: string) => snake.replace(/_([a-z])/g, (_, c: string) => c.toUpperCase());

/** (verb path, check name, mutating) for each Spec in argv.rs. */
function rustSpecs(): { verb: string; check: string; mutating: boolean }[] {
  const source = readFileSync(new URL("../../../src-tauri/src/argv.rs", import.meta.url), "utf8");
  const specs = source.slice(source.indexOf("const SPECS"), source.indexOf("fn valid_value"));
  return [...specs.matchAll(/path:\s*&\[([^\]]*)\][\s\S]*?check:\s*([a-z_]+)[\s\S]*?mutating:\s*(true|false)/g)].map(([, path, check, mutating]) => ({
    verb: path!.replace(/"/g, "").split(",").map((p) => p.trim()).filter(Boolean).join(" "),
    check: check!,
    mutating: mutating === "true",
  }));
}

const accepted = (args: string[]) => {
  const cmd = validateArgv(args);
  if ("refusal" in cmd) throw new Error(`refused: ${cmd.refusal}`);
  return cmd;
};
const refusalOf = (args: string[]) => {
  const cmd = validateArgv(args);
  return "refusal" in cmd ? cmd.refusal : null;
};

describe("live argv checks are paired with argv.rs", () => {
  it("knows every verb the Rust allow-list has, with the same check and the same mutating flag", () => {
    const rust = rustSpecs();
    expect(rust.length).toBe(contract.commands.length);
    const port = Object.entries(CHECKS).map(([verb, { check, mutating }]) => ({ verb, check: check.name, mutating }));
    expect(port.sort((a, b) => a.verb.localeCompare(b.verb))).toEqual(rust.map((s) => ({ ...s, check: camel(s.check) })).sort((a, b) => a.verb.localeCompare(b.verb)));
  });
});

describe("live argv: the Rust bridge's canonical command", () => {
  it("pairs the agent with a supported Workspace view", () => {
    const list = ["session", "list"];
    const flags = ["--workspace-view", "chats", "--workspace-agent", "codex", "--query-stdin"];
    expect(accepted([...list, ...flags])).toEqual({ argv: [...list, "--json", ...flags], mutating: false });
    expect(refusalOf([...list, "--workspace-agent", "codex"])).toContain("requires --workspace-view");
    expect(refusalOf([...list, "--workspace-view", "legacy"])).toBeTruthy();
    expect(refusalOf([...list, "--workspace-view", "all", "--workspace-agent", "other"])).toBeTruthy();
  });

  it("takes one resource setting at a time and one answer to a stopped command", () => {
    expect(accepted(["resources", "config", "--runaway-stop=false"])).toEqual({ argv: ["resources", "config", "--json", "--runaway-stop", "false"], mutating: true });
    expect(accepted(["resources", "config", "--dry-run", "false"]).argv).toEqual(["resources", "config", "--json", "--dry-run", "false"]);
    expect(accepted(["resources", "incident", "ra07", "allow"])).toEqual({ argv: ["resources", "incident", "--json", "ra07", "allow"], mutating: true });
    expect(accepted(["resources", "incident", "ra07", "block"]).mutating).toBe(true);
    for (const bad of [
      ["config"], ["config", "--runaway-stop=maybe"], ["config", "--dry-run", "false", "--runaway-stop=false"], ["config", "--runaway-stop=true", "x"],
      ["incident"], ["incident", "ra07"], ["incident", "ra07", "maybe"], ["incident", "ra 07", "allow"], ["incident", "ra07", "allow", "x"],
    ]) expect(refusalOf(["resources", ...bad]), bad.join(" ")).toBeTruthy();
  });

  it("allows retry and return for unverified work while keeping authorization bound", () => {
    expect(accepted(["session", "review-handoff", REF])).toEqual({
      argv: ["session", "review-handoff", "--json", REF], mutating: true,
    });
    expect(accepted(["session", "return-handoff", REF, "unverified"])).toEqual({
      argv: ["session", "return-handoff", "--json", REF, "unverified"], mutating: true,
    });
    const binding = "a".repeat(64);
    for (const verb of ["authorize-handoff", "dismiss-handoff", "recheck-handoff"]) {
      expect(accepted(["session", verb, REF, binding])).toEqual({
        argv: ["session", verb, "--json", REF, binding], mutating: true,
      });
      expect(refusalOf(["session", verb, REF, "unverified"])).toBeTruthy();
      expect(refusalOf(["session", verb, "bad", binding])).toBeTruthy();
      expect(refusalOf(["session", verb, REF, binding, "extra"])).toBeTruthy();
    }
    expect(refusalOf(["session", "return-handoff", "bad", "unverified"])).toBeTruthy();
    expect(refusalOf(["session", "review-handoff", "bad"])).toBeTruthy();
    expect(refusalOf(["session", "review-handoff", REF, "extra"])).toBeTruthy();
  });

  it("keeps a decision reason in one argument and before the CLI positionals", () => {
    const reason = "The current task requires this change.";
    const review = "D-7A3F19C2B4E60D18";
    expect(accepted(["session", "answer", "--session-ref", REF, `--reason=${reason}`, "Q-1", "stop"])).toEqual({
      argv: ["session", "answer", "--json", "--session-ref", REF, `--reason=${reason}`, "Q-1", "stop"], mutating: true,
    });
    expect(accepted(["session", "drift", "allow-once", "--session-ref", REF, "--goal-revision", "3", `--reason=${reason}`, review])).toEqual({
      argv: ["session", "drift", "allow-once", "--json", "--session-ref", REF, "--goal-revision", "3", `--reason=${reason}`, review], mutating: true,
    });
  });

  it("puts --json after the verb path, then flags in order, then positionals", () => {
    expect(accepted(["session", "answer", "Q-1", "continue", "--session-ref", REF])).toEqual({
      argv: ["session", "answer", "--json", "--session-ref", REF, "Q-1", "continue"], mutating: true,
    });
    expect(accepted(["status", "--summary", "--no-ingest"])).toEqual({ argv: ["status", "--json", "--summary", "--no-ingest"], mutating: false });
    expect(accepted(["git-hooks", "status", "--repo=/workspace/openbox"]).argv).toEqual(["git-hooks", "status", "--json", "--repo", "/workspace/openbox"]);
  });

  it("puts a restore's switches before the snapshot id it names", () => {
    expect(accepted(["restore", "a1b2c3d4e5f6", "--overwrite-changed"])).toEqual({ argv: ["restore", "--json", "--overwrite-changed", "a1b2c3d4e5f6"], mutating: true });
    expect(accepted(["restore", "--dry-run", "a1b2c3d4e5f6"]).argv).toEqual(["restore", "--json", "--dry-run", "a1b2c3d4e5f6"]);
  });

  it("preserves repeated rule mode prefixes and rejects ambiguous settings", () => {
    const args = ["rules", "mode", "publish", "enforcement", "--repo", "/r"];
    expect(accepted([...args, "--command", "git push", "--changes-only", "--command", "git tag"])).toEqual({
      argv: ["rules", "mode", "--json", "--repo", "/r", "--command", "git push", "--changes-only", "--command", "git tag", "publish", "enforcement"],
      mutating: true,
    });
    for (const extra of [
      ["--when", "first-change"], ["--suggested"], ["--command", "git  push"], ["--command", "git | cat"],
      ["--command", "git push", "--command", "git push"],
      ["a", "b", "c", "d", "e"].flatMap(cmd => ["--command", cmd]),
    ]) expect(refusalOf([...args, ...extra])).not.toBeNull();
  });

  it("keeps the parts of a rule's scope and marks only saving it as a change", () => {
    const digest = "a".repeat(64);
    const args = ["rules", "scope", "plan", "--about", "change src/**", "--about", "command git push", "--repo", "/r", "--expected-text-hash", digest];
    expect(accepted(args)).toEqual({
      argv: ["rules", "scope", "--json", "--about", "change src/**", "--about", "command git push", "--repo", "/r", "--expected-text-hash", digest, "plan"], mutating: true,
    });
    expect(accepted([...args, "--preview"]).mutating).toBe(false);
    for (const extra of [["--about", "touch x"], ["--accept", "repo:plan=1"], ["other"], Array.from({ length: 15 }, () => ["--about", "read"]).flat()])
      expect(refusalOf([...args, ...extra])).not.toBeNull();
  });

  it("carries the digest of the changed files a restore was shown, before the snapshot id", () => {
    const digest = "ab".repeat(32);
    expect(accepted(["restore", "a1b2c3d4e5f6", "--overwrite-changed", "--conflicts-digest", digest]).argv)
      .toEqual(["restore", "--json", "--overwrite-changed", "--conflicts-digest", digest, "a1b2c3d4e5f6"]);
  });

  it("marks batch rule compilation as a change, and a single preview as a read", () => {
    expect(accepted(["rules", "compile", "--all", "--repo", "/workspace/openbox"]).mutating).toBe(true);
    expect(accepted(["rules", "compile", "--repo", "/workspace/openbox"]).mutating).toBe(false);
  });
});

describe("live argv: refuses what the Rust bridge refuses", () => {
  it.each([
    [["admin-apply", "--plan", "/tmp/p.json"], "is not a command this app runs"],
    [["session", "publish"], "is not a command this app runs"],
    [["config", "edit"], "is not a command this app runs"],
    [["hook", "claude-code"], "is not a command this app runs"],
    [["status", "--json"], "does not take --json"],
    [["status", "--summary", "--summary"], "more than once"],
    [["attention", "--page", "0"], "not a valid value for --page"],
    [["attention", "--as-of", "2026-11-13 06:00:00"], "not a valid value for --as-of"],
    [["session", "show", "--session-ref", REF.toUpperCase()], "not a valid value for --session-ref"],
    [["git-hooks", "status", "--repo", "relative/path"], "not a valid value for --repo"],
    [["finops", "outcome", "--work-item", "-starts-with-dash"], "not a valid value for --work-item"],
    [["session", "goal", "set", "   "], "takes exactly one non-empty text"],
    [["session", "drift", "allow-once", "D-7a3f19c2b4e60d18", "--session-ref", REF, "--goal-revision", "3"], "drift review id"],
    [["session", "drift", "allow-once", "D-7A3F19C2B4E60D18", "--session-ref", REF, "--goal-revision", "03"], "not a valid value for --goal-revision"],
    [["session", "show", "--session", "s", "--session-ref", REF], "only one of --session or --session-ref"],
    [["rules", "show"], "exactly one of --provider or --local"],
    [["rules", "compile", "--all"], "batch compilation needs --repo"],
    [["safety", "preset", "paranoid"], "takes one preset"],
    [["trace"], "needs either --list"],
    [["restore"], "takes one snapshot id"],
    [["restore", "../../etc"], "takes one snapshot id"],
    [["restore", "ABCDEF12"], "takes one snapshot id"],
    [["restore", "abc"], "takes one snapshot id"],
    [["restore", "a1b2c3d4e5f6", "b1b2c3d4e5f6"], "takes one snapshot id"],
    [["restore", "--dry-run", "--overwrite-changed", "a1b2c3d4e5f6"], "a dry run overwrites nothing"],
    [["restore", "--list", "a1b2c3d4e5f6"], "does not take --list"],
    [["restore", "a1b2c3d4e5f6", "--conflicts-digest", "ab".repeat(32)], "--conflicts-digest goes with --overwrite-changed"],
    [["restore", "--dry-run", "--overwrite-changed", "--conflicts-digest", "ab".repeat(32), "a1b2c3d4e5f6"], "a dry run overwrites nothing"],
    [["restore", "a1b2c3d4e5f6", "--overwrite-changed", "--conflicts-digest", "AB".repeat(32)], "not a valid value"],
    [["restore", "a1b2c3d4e5f6", "--overwrite-changed", "--conflicts-digest", "abc"], "not a valid value"],
    [["version", "extra"], "takes no arguments"],
    [["doctor", "a\0b"], "NUL byte"],
  ])("refuses %j", (args, reason) => {
    expect(refusalOf(args)).toContain(reason);
  });

  it("names no detail for a refused timeline read, as the Rust bridge", () => {
    expect(refusalOf(["timeline", "--session-ref", REF, "--raw"])).toBe("`openbox timeline`: invalid timeline arguments");
    expect(refusalOf(["timeline", "--session-ref", "nope"])).toBe("`openbox timeline`: invalid timeline arguments");
    expect(refusalOf(["timeline", "--session-ref", REF, "--snapshot", "s", "--activity-id", `a1_${"0".repeat(64)}`])).toBeNull();
    expect(refusalOf(["timeline", "--session-ref", REF, "--snapshot", "s", "--activity-id", `e1_${"0".repeat(64)}`])).not.toBeNull();
  });
});

describe("live argv: measures and trims as Rust does, not as JavaScript does", () => {
  it("trims with str::trim's whitespace: U+0085 and the other White_Space characters are blank, U+FEFF is text", () => {
    for (const blank of ["\u0085", " ", " ", " ", " ", "　", " \t\u0085\n"]) {
      expect(refusalOf(["session", "goal", "set", blank]), JSON.stringify(blank)).toContain("takes exactly one non-empty text");
      expect(refusalOf(["session", "constraint", "add", blank])).toContain("takes exactly one non-empty text");
      expect(refusalOf(["session", "ack", "C-1", "wrong", blank])).toContain("then a reason");
      expect(refusalOf(["safety", "report", "f-1", "false-alarm", blank])).toContain("and a reason");
    }
    expect(refusalOf(["session", "goal", "set", "﻿"])).toBeNull();
    expect(refusalOf(["session", "ack", "C-1", "wrong", "﻿"])).toBeNull();
    expect(refusalOf(["safety", "report", "f-1", "false-alarm", "​"])).toBeNull();
  });

  it("bounds lengths in UTF-8 bytes", () => {
    // 1 + 2 × 2047 = 4095 bytes fits; 1 + 2 × 2048 = 4097 bytes does not, though it is only 2049 UTF-16 units.
    expect(refusalOf(["git-hooks", "status", "--repo", `/${"é".repeat(2047)}`])).toBeNull();
    expect(refusalOf(["git-hooks", "status", "--repo", `/${"é".repeat(2048)}`])).toContain("not a valid value for --repo");
    expect(refusalOf(["git-hooks", "status", "--repo", `/${"a".repeat(4095)}`])).toBeNull();
    expect(refusalOf(["git-hooks", "status", "--repo", `/${"😀".repeat(1024)}`])).toContain("not a valid value for --repo");
  });

  it("refuses a --since value ending in a multibyte character, and keeps the Rust accepted set", () => {
    for (const since of ["30é", "é", "7dé", "1日", "24h🙂"]) {
      expect(refusalOf(["review", "--since", since]), since).toContain("not a valid value for --since");
    }
    for (const since of ["1d", "30d", "24h", "9999h"]) {
      expect(refusalOf(["review", "--since", since]), since).toBeNull();
    }
    for (const since of ["d", "h", "10000d", "7w", "-1d", "1D", "٣d"]) {
      expect(refusalOf(["review", "--since", since]), since).toContain("not a valid value for --since");
    }
  });

  it("refuses text Rust cannot hold: a lone surrogate", () => {
    expect(refusalOf(["session", "goal", "set", "a\ud800"])).toContain("valid Unicode");
    expect(refusalOf(["session", "goal", "set", "😀"])).toBeNull();
  });
});

describe("live argv: stdin is checked as serde_json reads it", () => {
  const timeline = accepted(["timeline", "--session-ref", REF, "--query-stdin", "--no-ingest"]);
  const finops = accepted(["finops", "items", "--query-stdin"]);
  const nested = (depth: number) => `{"a":${"[".repeat(depth - 1)}${"]".repeat(depth - 1)}}`;

  it.each([
    ['{"text":"\\ud800"}', "a lone high surrogate escape"],
    ['{"text":"\\udc00"}', "a lone low surrogate escape"],
    ['{"text":"\\ud800\\u0041"}', "a high surrogate followed by a non-surrogate"],
    ['{"text":"x","n":1e400}', "a number past f64"],
    [nested(128), "the 128th nesting level"],
  ])("refuses %s (%s)", (stdin) => {
    expect(inputRefusal(timeline, stdin)).toContain("not one JSON object");
    expect(finopsInputRefusal(finops, stdin)).toBe("invalid costs request");
  });

  it("accepts what serde_json accepts", () => {
    for (const stdin of ['{"text":"\\ud83d\\ude00"}', '{"text":"😀 é \\u00e9"}', nested(127), '{"n":1e308}']) {
      expect(inputRefusal(timeline, stdin), stdin).toBeNull();
      expect(finopsInputRefusal(finops, stdin), stdin).toBeNull();
    }
  });

  it("measures the query document in bytes", () => {
    // 4101 UTF-16 units but 8192 bytes: it fits exactly, and one more byte does not.
    const fits = `{"text":"${"é".repeat(4090)}"} `;
    expect(Buffer.byteLength(fits)).toBe(QUERY_DOCUMENT_CAP);
    expect(inputRefusal(timeline, fits)).toBeNull();
    expect(inputRefusal(timeline, `${fits} `)).toContain("too large");
  });
});

describe("live argv: imports no UI module, so editing a screen never restarts the dev server", () => {
  it("reaches only the contract, Node and its own folder", () => {
    for (const file of ["../../testing/allow-list-contract.ts", "./argv.ts", "./server.ts", "./store.ts"]) {
      const source = readFileSync(new URL(file, import.meta.url), "utf8");
      const imports = [...source.matchAll(/^import (?!type )[^"]*"([^"]+)"/gm)].map(([, from]) => from!);
      expect(imports.filter((from) => !/^node:|^\.\/|^\.\.\/\.\.\/testing\/allow-list-contract$|^\.\/cli-allow-list\.json$/.test(from)), file).toEqual([]);
    }
  });
});

describe("live argv: stdin caps", () => {
  const timeline = accepted(["timeline", "--session-ref", REF, "--query-stdin", "--no-ingest"]);
  const doc = (n: number) => `{"text":"${"a".repeat(n)}"}`;

  it("takes a timeline query document up to the CLI's cap and refuses one byte more", () => {
    expect(doc(QUERY_DOCUMENT_CAP - 11).length).toBe(QUERY_DOCUMENT_CAP);
    expect(inputRefusal(timeline, doc(QUERY_DOCUMENT_CAP - 11))).toBeNull();
    expect(inputRefusal(timeline, doc(QUERY_DOCUMENT_CAP - 10))).toContain("too large");
    expect(inputRefusal(timeline, null)).toContain("needs a query document");
    expect(inputRefusal(timeline, "[1]")).toContain("not one JSON object");
  });

  it("refuses a history query beside any other timeline option", () => {
    const withKind = accepted(["timeline", "--session-ref", REF, "--query-stdin", "--kind", "tool"]);
    expect(inputRefusal(withKind, '{"text":"x"}')).toContain("history query takes no other timeline option");
    expect(inputRefusal(withKind, '{"query":"x"}')).toBeNull();
  });

  it("bounds Costs requests as validate_finops_input does", () => {
    const summary = accepted(["finops", "summary", "--query-stdin"]);
    const status: LiveCommand = accepted(["finops", "status"]);
    expect(finopsInputRefusal(summary, "{}")).toBeNull();
    expect(finopsInputRefusal(summary, null)).toBe("invalid costs request");
    expect(finopsInputRefusal(summary, "[]")).toBe("invalid costs request");
    expect(finopsInputRefusal(summary, `{"t":"${"a".repeat(64 * 1024)}"}`)).toBe("invalid costs request");
    expect(finopsInputRefusal(status, null)).toBeNull();
    expect(finopsInputRefusal(status, "{}")).toBe("invalid costs request");
  });
});

describe("live argv: an agent's own sign-in", () => {
  it("is a closed read that runs only under a cancel handle, with its stdin held open", () => {
    const cmd = accepted(["lms", "login", "--provider", "codex"]);
    expect(cmd).toEqual({ argv: ["lms", "login", "--json", "--provider", "codex"], mutating: false });
    expect(cancellable(cmd) && holdsStdin(cmd)).toBe(true);
    expect(refusalOf(["lms", "login"])).not.toBeNull();
    expect(refusalOf(["lms", "login", "--provider", "cursor"])).not.toBeNull();
    const compile = accepted(["rules", "compile", "--repo", "/workspace/openbox"]);
    expect(cancellable(compile) && !holdsStdin(compile)).toBe(true);
    expect(cancellable(accepted(["lms", "status"]))).toBe(false);
    const auth = accepted(["auth"]);
    expect(cancellable(auth) && !holdsStdin(auth)).toBe(true);
    expect(cancellable(accepted(["auth", "--login"]))).toBe(false);
  });
});
