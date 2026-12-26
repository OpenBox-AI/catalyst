import { describe, expect, it } from "vitest";
import { effortLabel, modelItems, modelName, splitChoice } from "./DefaultModel";

describe("model labels", () => {
  it.each([
    ["claude-opus-5-5", "Claude Opus 5.5"],
    ["claude-sonnet-4-5-20250929", "Claude Sonnet 4.5"],
    ["gpt-5.5-codex", "GPT 5.5 Codex"],
    ["gpt-6-codex", "GPT 6 Codex"],
    ["muse-large", "Muse Large"],
  ])("names %s as %s", (id, name) => {
    expect(modelName(id)).toBe(name);
  });

  it.each([
    ["default", "Default"],
    ["xhigh", "Extra high"],
    ["minimal", "Minimal"],
  ])("names the %s effort %s", (effort, label) => {
    expect(effortLabel(effort)).toBe(label);
  });

  it("lists each provider's models as one pop-up, the given provider first, signed-out ones only when chosen", () => {
    const options = [
      { provider: "claude-code", available: true, models: [{ model: "claude-opus-5-5", efforts: ["default"] }] },
      { provider: "codex", available: true, models: [{ model: "gpt-6-codex", efforts: ["default"] }] },
      { provider: "muse", available: false, models: [{ model: "muse-large", efforts: ["default"] }] },
    ];
    expect(modelItems(options, { first: "codex" }).map((i) => [i.value, i.label])).toEqual([
      ["codex:gpt-6-codex", "GPT 6 Codex · Codex"],
      ["claude-code:claude-opus-5-5", "Claude Opus 5.5 · Claude Code"],
    ]);
    expect(modelItems(options, { chosen: "muse:muse-large" }).map((i) => i.label)).toEqual([
      "Claude Opus 5.5 · Claude Code",
      "GPT 6 Codex · Codex",
      "Muse Large · Muse Code (signed out)",
    ]);
  });

  it("keeps a chosen model that is no longer offered, as an item that cannot be chosen again", () => {
    const options = [{ provider: "codex", available: true, models: [{ model: "gpt-6-codex", efforts: ["default"] }] }];
    expect(modelItems(options, { chosen: "codex:gpt-5-codex" })).toEqual([
      { value: "codex:gpt-6-codex", label: "GPT 6 Codex · Codex" },
      { value: "codex:gpt-5-codex", label: "GPT 5 Codex · Codex", disabled: true },
    ]);
  });

  it("labels the first agent's first model as recommended when asked", () => {
    const options = [
      { provider: "claude-code", available: true, models: [{ model: "claude-sonnet-5-5", efforts: ["default"] }, { model: "claude-opus-5-5", efforts: ["default"] }] },
      { provider: "codex", available: true, models: [{ model: "gpt-6-codex", efforts: ["default"] }] },
    ];
    expect(modelItems(options, { first: "claude-code", recommend: true }).map((i) => i.label)).toEqual([
      "Claude Sonnet 5.5 · Claude Code (recommended)",
      "Claude Opus 5.5 · Claude Code",
      "GPT 6 Codex · Codex",
    ]);
    expect(modelItems(options, { first: "claude-code" })[0]!.label).toBe("Claude Sonnet 5.5 · Claude Code");
  });

  it("splits a choice at its first colon, so a model id may hold one", () => {
    expect(splitChoice("codex:gpt:6")).toEqual(["codex", "gpt:6"]);
    expect(splitChoice("nothing")).toBeNull();
  });
});
