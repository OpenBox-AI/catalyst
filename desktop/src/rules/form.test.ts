import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it } from "vitest";
import { NEW_RULE_ACTION, compileInput, flip, historyLines, inputKey, parseCompiled, pathsOf, ruleActionHint, ruleActionLabel, ruleActionOf, setInput, unsupported, type ReplayHistory } from "./form";

/** A replay as `rules compile --json` carries it, with the fields a case changes. */
const replay = (over: Partial<ReplayHistory> = {}): ReplayHistory => ({
  status: "replayed", message: "replayed over 24 recorded actions",
  window: { from: "2026-12-01T00:00:00Z", days: 7 }, until: "2026-12-07T12:00:00Z",
  replayable: 24, not_replayable: { total: 1 }, matched: 3, not_held_then: 2, days: ["2026-12-05"], counts_only: false,
  ...over,
});

describe("rule form", () => {
  it("names the saved rule an edit would replace, so the replay compares the two", () => {
    expect(compileInput({ text: "x", paths: "" }, [], { id: "x-rule", personal: false })).toEqual({ text: "x", replaces: { id: "x-rule" } });
    expect(compileInput({ text: "x", paths: "" }, [], { id: "x-rule", personal: true })).toEqual({ text: "x", replaces: { id: "x-rule", personal: true } });
  });

  it("reads the replay a compile carries, from the CLI's own document", () => {
    const body = JSON.parse(readFileSync(join(__dirname, "../cli/__fixtures__/rules-recovery__selected-preview.json.golden"), "utf8"));
    const c = parseCompiled(body);
    expect(c?.history).toMatchObject({ status: "not_enough_history", replayable: 0, diff: { evidence: "no recorded evidence for this rule" } });
    // The replay is shown, never saved: it is not part of the check `rules set` writes.
    expect(c?.payload).not.toHaveProperty("history");
    expect(parseCompiled({ method: "exact", check: { expr: "e" }, history: { status: 1 } })?.history).toBeUndefined();
  });

  it("words a replay with its window first and never as safe", () => {
    expect(historyLines(replay())).toEqual([
      "From 2026-12-01 to 2026-12-07, Catalyst could test this rule on 24 past actions (1 couldn’t be tested).",
      "This rule would have matched 3 of 24 past actions over 1 day. 2 of those weren’t stopped at the time.",
    ]);
    expect(historyLines(replay({ matched: 0, days: [] }))[1]).toBe(
      "This rule wouldn’t have stopped any of 24 past actions. Actions Catalyst didn’t record aren’t included.");
    expect(historyLines(replay({ status: "capture_off", message: "content capture is off, nothing to replay", replayable: 0, matched: 0, days: [] }))).toEqual([
      "From 2026-12-01 to 2026-12-07, Catalyst could test this rule on 0 past actions (1 couldn’t be tested).",
      "Content capture is off, nothing to replay.",
    ]);
    const few = historyLines(replay({ status: "not_enough_history", message: "not enough history: 3 replayable recorded actions in this repository in the window, fewer than the 20 a replay needs to mean much", replayable: 3, matched: 0, days: [] }));
    expect(few[1]).toBe("Not enough history: 3 replayable recorded actions in this repository in the window, fewer than the 20 a replay needs to mean much.");
    for (const h of [replay(), replay({ matched: 0, days: [] })]) expect(historyLines(h).join(" ").toLowerCase()).not.toContain("safe");
  });

  it("words an edit's decision diff and what it does to actions marked real", () => {
    const diff = { compared: true, newly_held_count: 0, newly_passed_count: 3, marked_real: 0, marked_real_passed_count: 0 };
    expect(historyLines(replay({ diff: { ...diff, evidence: "no recorded evidence for this rule" } })).slice(2)).toEqual([
      "Compared with the current rule: 0 more would stop, 3 more would go through.",
      "Actions you said it should have stopped: no recorded evidence for this rule.",
    ]);
    const passed = [{ at: "2026-12-05T08:49:00Z", action: "Edit example-backend/src/app.ts", held_then: true, marked_real: true }];
    expect(historyLines(replay({ diff: { ...diff, marked_real: 1, marked_real_passed_count: 1, marked_real_passed: passed } })).at(-1)).toBe(
      "The change lets through 1 of the 1 action you said it should have stopped.");
    expect(historyLines(replay({ counts_only: true })).at(-1)).toBe("Only the numbers are shown here, not the actions themselves.");
  });

  it("distinguishes missing and partial decision comparisons from zero changes", () => {
    const diff = { compared: false, newly_held_count: 0, newly_passed_count: 0, marked_real: 0, marked_real_passed_count: 0 };
    const unavailable = "Decision comparison unavailable. No action has known outcomes for both rules.";
    expect(historyLines(replay({ diff: { ...diff, note: unavailable } })).slice(2)).toEqual([unavailable]);
    const partial = "Partial comparison: 21 compared, 3 skipped because one or both decisions were unknown.";
    expect(historyLines(replay({ diff: { ...diff, compared: true, note: partial } })).slice(2)).toEqual([
      partial,
      "Compared with the current rule: 0 more would stop, 0 more would go through.",
    ]);
  });

  it("builds the compile input from text and optional paths", () => {
    expect(compileInput({ text: "  Don't change example-backend ", paths: "" })).toEqual({ text: "Don't change example-backend" });
    expect(compileInput({ text: "Validate input", paths: "src/api/**,\n src/rpc/** \n" })).toEqual({
      text: "Validate input",
      scope: { paths: ["src/api/**", "src/rpc/**"] },
    });
    // Braces keep their commas, also after an edit that changes nothing.
    const braced = ["src/**/*.{ts,tsx}", "docs/**"];
    expect(pathsOf({ text: "x", paths: braced.join(", ") })).toEqual(braced);
    expect(pathsOf({ text: "x", paths: "a.{js,ts}\n,, b/**}, c" })).toEqual(["a.{js,ts}", "b/**}", "c"]);
    expect(pathsOf({ text: "x", paths: "a/*.{ts, tsx}, b.{ js,\n jsx\n}\nmy docs/*.md" })).toEqual(["a/*.{ts,tsx}", "b.{js,jsx}", "my docs/*.md"]);
    expect(compileInput({ text: "x", paths: "" }, [{ action: "Edit a.ts", expect: "allow" }])).toEqual({
      text: "x",
      feedback: [{ example: "Edit a.ts", expected: "allow" }],
    });
  });

  it("keys a draft so any text or scope change needs a new check", () => {
    const a = inputKey({ text: "x", paths: "" });
    expect(inputKey({ text: "x ", paths: "" })).toBe(a);
    expect(inputKey({ text: "y", paths: "" })).not.toBe(a);
    expect(inputKey({ text: "x", paths: "src/**" })).not.toBe(a);
  });

  it("reads a compile result", () => {
    const body = {
      method: "exact",
      explanation: "Blocks changes to example-backend/**.",
      check: { engine: "cel", expr: 'changed("example-backend/**")' },
      examples: [
        { action: "Edit example-backend/src/app.ts", expect: "block" },
        { action: "Edit example-fe/src/app.tsx", expect: "allow" },
      ],
    };
    expect(parseCompiled(body)).toEqual({
      payload: body, model: undefined, candidate: undefined,
      method: "exact",
      explanation: "Blocks changes to example-backend/**.",
      expression: 'changed("example-backend/**")',
      examples: body.examples,
    });
    expect(parseCompiled({ method: "judged", explanation: "Asks when an endpoint has no validation.", check: { engine: "judge" }, examples: [] })).toMatchObject({
      method: "judged",
      expression: null,
    });
    expect(parseCompiled({ method: "typed" })).toBeNull();
  });

  it("does not present an unsampled judged preview as zero matches", () => {
    const lines = historyLines(replay({ judged: { sampled: 0 }, in_scope: 8, matched: 0, undecided: 2 }));
    expect(lines.join(" ")).toContain("8 actions covered");
    expect(lines.join(" ")).not.toContain("matched none");
  });

  it("names what happens when a rule is broken", () => {
    // A new rule blocks; one that turns out to need judgement asks instead.
    expect(NEW_RULE_ACTION).toBe("block");
    expect(["warn", "acknowledge", "block", "approve"].map((a) => ruleActionLabel(ruleActionOf(a)!))).toEqual(["Warn", "Ask", "Block", "Approval required"]);
    expect(ruleActionHint("warn")).toBe("Show a warning and let the action continue.");
    // A rule without one keeps the default for how it is checked.
    expect(ruleActionOf("", "exact")).toBe("block");
    expect(ruleActionOf(undefined, "judged")).toBe("acknowledge");
    expect(ruleActionOf("", "uncompiled")).toBe("acknowledge");
    // An action this app does not know is never shown as another one.
    expect(ruleActionOf("allow", "exact")).toBeNull();
  });

  it("flips an example the developer marked wrong", () => {
    expect(flip({ action: "Edit a.ts", expect: "block" })).toEqual({ action: "Edit a.ts", expect: "allow" });
    expect(flip({ action: "Edit a.ts", expect: "allow" })).toEqual({ action: "Edit a.ts", expect: "block" });
  });

  it("builds the save input: the rule itself, flat, with corrections as feedback", () => {
    expect(setInput({ text: "x", paths: "src/**" }, "x-rule", [])).toEqual({ id: "x-rule", text: "x", scope: { paths: ["src/**"] } });
    expect(setInput({ text: "x", paths: "" }, "x-rule", [], "warn")).toEqual({ id: "x-rule", text: "x", on_violation: "warn" });
    expect(setInput({ text: "x", paths: "" }, undefined, [{ action: "a", expect: "allow" }])).toEqual({
      text: "x",
      feedback: [{ example: "a", expected: "allow" }],
    });
  });

  it("shows what the check actually does with an example", () => {
    const c = parseCompiled({ method: "exact", check: { expr: "e" }, examples: [{ action: "Edit a.ts", expect: "block", got: "allow", agrees: false }] });
    expect(c?.examples).toEqual([{ action: "Edit a.ts", expect: "allow" }]);
  });

  it("recognises a CLI without the rule verbs", () => {
    expect(unsupported({ kind: "error", code: "cli_failed", message: "usage: openbox rules show ..." })).toBe(true);
    expect(unsupported({ kind: "error", code: "model_unavailable", message: "the configured model is unavailable" })).toBe(false);
  });
});
