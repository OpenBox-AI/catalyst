import type { Section } from "./sections";

/** One capability in Help › Explore features, under its stable handbook ID (F01–F48). Availability
 *  is the app's: `open` is where it lives; a guide or a feature outside this release has no control. */
export interface Feature {
  id: string;
  name: string;
  /** Former and technical names a person may search by. */
  aliases?: readonly string[];
  area: string;
  /** What it does for you, in one line. */
  benefit: string;
  /** What it can't do, where the register says so in a person's terms. */
  limits?: string;
  open?: Section;
  /** "guide": a written guide, never a control. "outside": not in this release. "setup": part of setup. */
  kind?: "guide" | "outside" | "setup";
}

/** The handbook's eight register groups, in its order. */
export const FEATURE_AREAS = ["Setup, Home and goals", "Agents and rules", "Decisions and parallel work", "Safety", "Accounts, privacy and sessions", "History and costs", "Tasks and device health", "Team and terminal"] as const;

export const FEATURES: readonly Feature[] = [
  { id: "F01", name: "Agent connections", area: "Setup, Home and goals", benefit: "See which agents Catalyst can actually see.", open: "protection" },
  { id: "F02", name: "Personal mode", area: "Setup, Home and goals", benefit: "Use Catalyst on your own.", limits: "No OpenBox account needed. You still need your agent’s own sign-in.", open: "settings" },
  { id: "F03", name: "Home", area: "Setup, Home and goals", benefit: "Find the chat that’s waiting for you.", open: "overview" },
  { id: "F04", name: "Guided setup", area: "Setup, Home and goals", benefit: "Practice a decision before it matters in your own project.", kind: "setup" },
  { id: "F05", name: "Session goals", area: "Setup, Home and goals", benefit: "Correct an agent’s brief before it shapes the work.", limits: "A goal Catalyst inferred can be wrong. You can see where each goal came from.", open: "sessions" },
  { id: "F06", name: "Goal checks", area: "Setup, Home and goals", benefit: "See exactly where an agent’s work departs from its brief.", open: "sessions" },
  { id: "F07", name: "Protected files", area: "Agents and rules", benefit: "Keep deployment or payment files out of an agent’s reach.", limits: "Works when the agent says which file it will change.", aliases: ["Protect files"], open: "sessions" },
  { id: "F08", name: "Component reuse", area: "Agents and rules", benefit: "Reuse a component your project already has instead of building a second one.", open: "rules" },
  { id: "F09", name: "Rules", area: "Agents and rules", benefit: "Apply a rule to the projects where it belongs.", open: "rules" },
  { id: "F10", name: "Reminders", area: "Agents and rules", benefit: "Give an agent guidance once, where it helps most.", limits: "A reminder guides the agent. It cannot block an action.", open: "rules" },
  { id: "F11", name: "What a rule does", area: "Agents and rules", benefit: "Choose whether a matching action continues, waits for you or stops.", aliases: ["Rule actions", "Block", "Ask", "Warn"], open: "rules" },
  { id: "F12", name: "Rule testing", area: "Agents and rules", benefit: "Test a rule before it starts interrupting routine work.", aliases: ["Probation", "Preview", "Testing"], open: "rules" },
  { id: "F13", name: "Decisions", area: "Decisions and parallel work", benefit: "Answer what an agent is waiting on, and see what actually happened.", aliases: ["Attention", "Waiting", "Allow once", "Keep blocked"], open: "attention" },
  { id: "F14", name: "Let my agent decide", area: "Decisions and parallel work", benefit: "Let an agent handle routine retries itself.", open: "settings" },
  { id: "F15", name: "Rule follow-through", area: "Decisions and parallel work", benefit: "See whether a rule was followed, not just acknowledged.", open: "sessions" },
  { id: "F16", name: "Completion review", area: "Decisions and parallel work", benefit: "Catch missing changes before an agent calls the work done.", limits: "A final message can arrive before verification finishes.", open: "attention" },
  { id: "F17", name: "Agent Sync", area: "Decisions and parallel work", benefit: "See which agent is working on what, before two collide.", limits: "Works for agents in the same project on this Mac.", aliases: ["Multiplayer", "Live now"], open: "sessions" },
  { id: "F18", name: "Overlapping edits", area: "Decisions and parallel work", benefit: "Spot two agents editing the same file.", limits: "An overlap is a warning about a possible merge conflict, not a block.", open: "sessions" },
  { id: "F19", name: "Session handover", area: "Safety", benefit: "Hand a task to another agent without losing what’s left to do.", limits: "A handover to a new chat expires after an hour.", open: "sessions" },
  { id: "F20", name: "See teammates’ agents", aliases: ["Team presence"], area: "Safety", benefit: "See what colleagues are working on across devices.", limits: "Team plan on macOS or Linux. Check who can see your work first.", open: "sessions" },
  { id: "F21", name: "Safety checks", area: "Safety", benefit: "Flag risky commands, manipulation attempts and secrets as agents work.", aliases: ["Built-in checks"], open: "protection" },
  { id: "F22", name: "Sensitive data checks", area: "Safety", benefit: "Find a possible leak without copying the sensitive value.", limits: "Detection can miss things. Some saved reports include the raw text.", open: "activity" },
  { id: "F23", name: "Connected tools", area: "Safety", benefit: "Let an agent read from a tool while you keep the final say.", limits: "Needs a supported connected tool on this Mac.", aliases: ["MCP"], open: "rules" },
  { id: "F24", name: "Security Check", area: "Safety", benefit: "Check your agents’ settings, instructions and tools in one go.", limits: "Guided on supported Macs. The report says what it did not check.", aliases: ["Scan", "ATR", "Semgrep"], open: "protection" },
  { id: "F25", name: "Vault", area: "Accounts, privacy and sessions", benefit: "Give agents accounts without showing them the secret.", limits: "Personal Vault uses Keychain on macOS.", aliases: ["Accounts & secrets", "Grants", "API keys"], open: "vault" },
  { id: "F26", name: "Team Vault", area: "Accounts, privacy and sessions", benefit: "Request a shared account without passing its password around.", limits: "Needs the Team plan and your organization’s approval for this Mac.", aliases: ["Team accounts"], open: "vault" },
  { id: "F27", name: "On-device AI", area: "Accounts, privacy and sessions", benefit: "Check proposed changes on your own computer.", aliases: ["Model and privacy", "Default model"], open: "settings" },
  { id: "F28", name: "Browser chats", area: "Accounts, privacy and sessions", benefit: "Know which browser chats Catalyst cannot see.", limits: "Not in this version.", kind: "outside" },
  { id: "F29", name: "Privacy controls", area: "Accounts, privacy and sessions", benefit: "Decide separately what is recorded, shared and reported.", open: "settings" },
  { id: "F30", name: "Sessions", area: "Accounts, privacy and sessions", benefit: "Follow each request, answer and change in order.", open: "sessions" },
  { id: "F31", name: "Activity", area: "History and costs", benefit: "Look into noisy warnings without weakening other checks.", aliases: ["Findings"], open: "activity" },
  { id: "F32", name: "Saved copies", aliases: ["Evidence archive"], area: "History and costs", benefit: "Keep the record of an important decision after routine history expires.", open: "activity" },
  { id: "F33", name: "File recovery", area: "History and costs", benefit: "Preview a file restore before it overwrites newer edits.", limits: "Recovery is offered only for files with a supported saved snapshot.", open: "sessions" },
  { id: "F34", name: "Encrypted backups", area: "History and costs", benefit: "Move your history to another Mac, encrypted.", limits: "Only the exported archive is encrypted. Keep its passphrase safe.", open: "settings" },
  { id: "F35", name: "Costs & usage", area: "History and costs", benefit: "See what your agents’ work cost, and what is not priced yet.", aliases: ["FinOps", "Usage & costs", "Cost"], open: "finops" },
  { id: "F36", name: "Usage breakdown", area: "History and costs", benefit: "See why two similar requests cost different amounts.", limits: "Which token types appear depends on what your provider reports.", aliases: ["Tokens", "Model detail"], open: "finops" },
  { id: "F37", name: "Task tracking", area: "Tasks and device health", benefit: "See the combined cost of work spread across several chats.", limits: "A task can span several chats. Costs follow the links between them.", open: "finops" },
  { id: "F38", name: "Changes made", area: "Tasks and device health", benefit: "Judge a finished change’s cost alongside what it produced.", aliases: ["Work receipts", "Receipts"], open: "finops" },
  { id: "F39", name: "Resources", area: "Tasks and device health", benefit: "See which chat started a program before you stop it.", limits: "Desktop on Mac. Linux uses the CLI.", open: "resources" },
  { id: "F40", name: "Workload controls", area: "Tasks and device health", benefit: "Free memory without stopping a server you still need.", limits: "Works only on processes Catalyst can link to a session. Windows only stops runaway commands.", aliases: ["Runaway protection"], open: "resources" },
  { id: "F41", name: "Storage", area: "Tasks and device health", benefit: "Clean up temporary files, with time to undo a mistake.", open: "storage" },
  { id: "F42", name: "Protection and diagnostics", area: "Tasks and device health", benefit: "Check that protection still works after a tool update.", limits: "Closing the window doesn’t pause checks.", aliases: ["Diagnostics", "Health", "Verify", "Repair"], open: "protection" },
  { id: "F43", name: "Organization policies", area: "Team and terminal", benefit: "See which settings your organization controls, and why.", open: "settings" },
  { id: "F44", name: "Organization approvals", area: "Team and terminal", benefit: "Know who can approve a request, and what happens while you wait.", open: "attention" },
  { id: "F45", name: "Shared context", area: "Team and terminal", benefit: "Share a decision with your team without the conversation behind it.", limits: "Needs your organization’s permission. Copies already shared may remain.", aliases: ["Command-line guide", "CLI guide"], kind: "guide" },
  { id: "F46", name: "Software lineage", area: "Team and terminal", benefit: "Tell a claimed link apart from one backed by evidence.", limits: "Deployment links need an integration. A signature shows where code came from, not that it is safe.", open: "finops" },
  { id: "F47", name: "Managed installation", area: "Team and terminal", benefit: "Find devices that need repair after installation.", limits: "Your device management tools are still needed alongside it.", open: "protection" },
  { id: "F48", name: "Terminal guide", area: "Team and terminal", benefit: "Script Catalyst with predictable output, and know when a person must confirm.", limits: "Linux uses this route. Some actions need a person present.", aliases: ["Command line", "Terminal", "CLI"], kind: "guide" },
];

/** Features matching `query` by name, alias, area or benefit, case and accents ignored. */
export function searchFeatures(query: string, list: readonly Feature[] = FEATURES): Feature[] {
  const fold = (s: string) => s.normalize("NFD").replace(/\p{Diacritic}/gu, "").toLowerCase();
  const words = fold(query).split(/\s+/).filter(Boolean);
  if (!words.length) return [...list];
  return list.filter((f) => {
    const text = fold([f.id, f.name, f.area, f.benefit, ...(f.aliases ?? [])].join(" "));
    return words.every((w) => text.includes(w));
  });
}

const PINS = "catalyst.features.pins";
/** Fired on window when the pins change, so Home's pinned list follows the directory. */
export const PINS_CHANGED = "catalyst:feature-pins";

/** The feature IDs pinned in Explore features, oldest first. */
export function readPins(): string[] {
  try {
    const saved: unknown = JSON.parse(window.localStorage.getItem(PINS) ?? "[]");
    return Array.isArray(saved) ? saved.filter((id): id is string => typeof id === "string") : [];
  } catch {
    return [];
  }
}

export function writePins(pins: string[]) {
  try {
    window.localStorage.setItem(PINS, JSON.stringify(pins));
  } catch {
    // Pins are a convenience: a store that refuses them leaves them for this window only.
  }
  window.dispatchEvent(new Event(PINS_CHANGED));
}
