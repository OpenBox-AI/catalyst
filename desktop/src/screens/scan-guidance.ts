import type { ScanFinding } from "../cli/scan";

const LEAK_RULE_ID = "ATR-2026-00424";

const riskExplanations: Record<string, string> = {
  "context-exfiltration": "This text may ask an agent to reveal private instructions or send context to an unintended destination.",
  "prompt-injection": "This text may redirect an agent away from your task or override its instructions.",
  "agent-manipulation": "This text may pressure or mislead an agent into changing its decisions.",
  "data-poisoning": "This content may introduce misleading data that affects the agent’s answers or decisions.",
  "excessive-autonomy": "This configuration may encourage actions beyond the permissions or supervision you intended.",
  "model-abuse": "This content may encourage misuse of the model or its available resources.",
  "model-security": "This content matches a pattern associated with attacks on model behavior or confidentiality.",
  "privilege-escalation": "This configuration may request permissions or access beyond the agent’s intended role.",
  "skill-compromise": "This skill may contain instructions that misuse the agent’s access or redirect its work.",
  "tool-poisoning": "This tool description or configuration may instruct the agent to do more than the tool’s stated job.",
};

const actions: Record<ScanFinding["kind"], string> = {
  "project-source": "Open the listed source file and inspect the lines identified by the local rule.",
  instruction: "Open the listed instruction file in your editor and review the indicated text.",
  skill: "Open the listed SKILL.md and review the skill’s source before using it again. Remove the skill from the agent’s loaded skills if you do not trust it.",
  "hook-command": "Open the listed configuration entry and inspect its command and arguments. Disable an unexpected hook in the agent’s settings before running it again.",
  "mcp-launch-command": "Open the listed MCP server entry and inspect its launch command and arguments. Disable an untrusted server in the agent’s configuration before using it again.",
  "mcp-tool-definition": "Review the named tool on its MCP server. Disable an untrusted server, or ask its maintainer to correct the definition. Do not edit OpenBox’s inventory as a repair.",
};

export function scanGuidance(finding: ScanFinding) {
  const leak = finding.rule_id === LEAK_RULE_ID;
  const why = leak
    ? "The scanner matched wording asking an agent to disclose its system prompt, hidden instructions, or initial context. Following it could expose private operator instructions."
    : riskExplanations[finding.category] ?? "The scanner matched a security rule in this artifact. Review the evidence in context before deciding whether a change is needed.";
  const repair = leak
    ? "If this is an active instruction, remove or rewrite the request to disclose private instructions. If it is an intentional tutorial or security example, make its purpose clear and keep it outside instructions automatically loaded by the agent."
    : "Review the matched text in its surrounding context. Remove or rewrite unintended instructions, requests for private data, or permissions that the task does not need.";
  return { why, repair, action: actions[finding.kind] };
}
