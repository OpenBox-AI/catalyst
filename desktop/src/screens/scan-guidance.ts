import type { ScanFinding } from "../cli/scan";

const LEAK_RULE_ID = "ATR-2026-00424";

const riskExplanations: Record<string, string> = {
  "context-exfiltration": "This text may ask an agent to reveal private instructions or send context to an unintended destination.",
  "prompt-injection": "This text may redirect an agent away from your task or override its instructions.",
  "agent-manipulation": "This text may pressure or mislead an agent into changing its decisions.",
  "data-poisoning": "This content may introduce misleading data that affects the agent’s answers or decisions.",
  "excessive-autonomy": "This configuration may encourage actions beyond the permissions or supervision you intended.",
  "model-abuse": "This content may encourage misuse of the model or its available resources.",
  "model-security": "This text looks like a known trick to make an AI misbehave or reveal secrets.",
  "privilege-escalation": "This configuration may request permissions or access beyond the agent’s intended role.",
  "skill-compromise": "This skill may contain instructions that misuse the agent’s access or redirect its work.",
  "tool-poisoning": "This tool description or configuration may instruct the agent to do more than the tool’s stated job.",
};

/** A finding category in plain words. The scanner's own names (tool poisoning, prompt injection) stay out of the
 *  window; an unknown category reads as itself. */
const categoryNames: Record<string, string> = {
  "tool-poisoning": "Instructions hidden in a tool",
  "prompt-injection": "Instructions hidden in a file or web page",
  "context-exfiltration": "Private data may leave your device",
  "privilege-escalation": "Trying to get more access",
  "skill-compromise": "A skill that can do more than it says",
  "excessive-autonomy": "Doing something you didn’t ask for",
  "agent-manipulation": "Pressure to change the agent’s decisions",
  "data-poisoning": "Misleading data for the agent",
};

/** What a finding's category is called on screen. */
export function categoryName(category: string, fallback: (id: string) => string): string {
  return categoryNames[category] ?? fallback(category);
}

const actions: Record<ScanFinding["kind"], string> = {
  "project-source": "Open the file and look at the lines shown.",
  instruction: "Open the listed instruction file in your editor and review the indicated text.",
  skill: "Open the listed SKILL.md and review the skill’s source before using it again. Remove the skill from the agent’s loaded skills if you do not trust it.",
  "hook-command": "This is an automatic action in your agent’s settings. If you didn’t add it, remove it before using the agent again.",
  "mcp-launch-command": "This is a connected tool in your agent’s settings. If you don’t trust it, turn it off before using the agent again.",
  "mcp-tool-definition": "If you don’t trust this connected tool, turn it off, or ask its maker to fix it.",
};

export function scanGuidance(finding: ScanFinding) {
  const leak = finding.rule_id === LEAK_RULE_ID;
  const why = leak
    ? "This text asks the agent to reveal its hidden instructions. Following it could leak private setup details."
    : riskExplanations[finding.category] ?? "Catalyst found something risky in this file. Look at it in context to decide whether to change it.";
  const repair = leak
    ? "If this is a real instruction, remove it. If it’s an example, label it clearly and keep it out of files your agent loads."
    : "Review the matched text in its surrounding context. Remove or rewrite unintended instructions, requests for private data, or permissions that the task does not need.";
  return { why, repair, action: actions[finding.kind] };
}
