import { describe, expect, it } from "vitest";
import type { TodayEntry } from "../cli/types";
import { actionDetailsText, actionOf, headlineOf, outcomeText, verdictOf } from "./findings";

const base: TodayEntry = { ts: "2026-11-10T09:00:00Z", finding_id: "f", session_ref: "s", rule_id: "r", category: "c", severity: "high", mode: "enforce", tool: "Bash", outcome: "blocked" };

describe("findings", () => {
  it("reads a held prompt as blocked, never allowed", () => {
    expect(verdictOf({ ...base, tool: "", outcome: "held" })).toBe("BLOCK");
    expect(outcomeText("held")).toBe("Stopped before it was sent");
    expect(actionOf({ ...base, tool: "" })).toBe("Prompt");
  });

  it("gives each outcome its verdict", () => {
    expect(verdictOf(base)).toBe("BLOCK");
    expect(verdictOf({ ...base, outcome: "needs_answer" })).toBe("REQUIRE_APPROVAL");
    expect(verdictOf({ ...base, outcome: "allowed_once" })).toBe("ALLOW");
  });

  it("describes available details without exposing command text or paths", () => {
    expect(actionDetailsText({ ...base, path: "tool_input.command", command: "printf 'example'" })).toBe("Command text saved");
    expect(actionDetailsText({ ...base, path: "tool_input.command" })).toBe("Command text not saved");
    expect(actionDetailsText({ ...base, path: "/workspace/private/path" })).toBe("Action details saved");
    expect(actionDetailsText(base)).toBe("No action details recorded");
  });

  it("uses authoritative titles and neutral fallbacks instead of category accusations", () => {
    expect(headlineOf({ ...base, title: "Input too large to scan for secrets", category: "context-exfiltration" })).toBe("Input too large to scan for secrets");
    expect(headlineOf({ ...base, category: "skill-compromise" })).toBe("Safety check");
    expect(headlineOf({ ...base, kind: "rule" })).toBe("Rule block");
  });
});
