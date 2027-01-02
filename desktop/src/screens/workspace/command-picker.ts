import { mentions } from "./attachments";
import type { WorkspaceAttachment, WorkspaceCommand, WorkspaceProvider, WorkspaceReply } from "../../platform/workspace";

export type Catalog = Extract<WorkspaceReply, { kind: "catalog" }>;
export interface Draft {
  text: string;
  attachments?: WorkspaceAttachment[];
  preparing?: boolean;
  /** The @ mentions to send as written: the developer chose it, or they name no project file. */
  asText?: string[];
  selection?: { entry: string; revision: string; start: number; end: number };
}

interface Token { start: number; end: number; trigger: "/" | "$"; label: string }

// Use the same token boundaries for suggestions and submission, including pasted text.
export function tokens(text: string, provider?: WorkspaceProvider): Token[] {
  const result: Token[] = [];
  const first = text.search(/\S/);
  let fence = "";
  for (const line of text.matchAll(/^.*$/gm)) {
    const marker = /^\s*(`{3,}|~{3,})/.exec(line[0])?.[1];
    if (fence) {
      if (marker?.startsWith(fence) && line[0].trim() === marker) fence = "";
      continue;
    }
    if (marker) {
      fence = marker;
      continue;
    }
    for (const match of line[0].matchAll(/(?<!\S)([/$])((?:[\p{L}\p{M}\d_:-]|\.(?=[\p{L}\d_-]))*)(?=$|[\s,;!?)]|\.(?=\s|$))/gu)) {
      const start = line.index + match.index;
      const trigger = match[1] as Token["trigger"];
      const label = match[2]!;
      if (trigger === "/" ? start !== first : provider !== "codex" || /^\d/.test(label)) continue;
      result.push({ start, end: start + match[0].length, trigger, label });
    }
  }
  return result;
}

export function choices(catalog: Catalog, token: Token, caret: number) {
  const query = token.label.slice(0, caret - token.start - 1).toLowerCase();
  return catalog.entries.filter(e => e.trigger === token.trigger &&
    (e.label.toLowerCase().includes(query) || e.description.toLowerCase().includes(query)));
}

export function insert(text: string, token: Token, command: WorkspaceCommand, revision: string): Draft {
  const prefix = text.slice(0, token.start) + command.trigger + command.label;
  return {
    text: prefix + (text.slice(token.end) || " "),
    selection: { entry: command.id, revision, start: token.start, end: prefix.length },
  };
}

export function edit(draft: Draft, text: string): Draft {
  const { selection, text: previous, asText, ...rest } = draft;
  // A choice holds as long as the same mention stays in the message.
  const kept = asText?.filter(raw => mentions(text).some(m => m.raw === raw));
  if (kept?.length) Object.assign(rest, { asText: kept });
  if (!selection) return { ...rest, text };
  const { start, end } = selection;
  if (text.startsWith(previous.slice(0, end))) return { ...rest, text, selection };
  if (text.endsWith(previous.slice(start))) {
    const shift = text.length - previous.length;
    return { ...rest, text, selection: { ...selection, start: start + shift, end: end + shift } };
  }
  return { ...rest, text };
}

export function submission({ text, selection, attachments, preparing }: Draft, catalog?: Catalog, provider = catalog?.provider):
  { text: string; entry?: string; revision?: string } | { error: string } {
  if (preparing) return { error: "Finish reviewing attachments before sending." };
  const commands = tokens(text, provider);
  if (attachments?.length && (selection || commands.length)) return { error: "Send attachments separately from commands and skills." };
  if (commands.length > 1) return { error: "Choose only one command or skill per message." };
  const token = commands[0];
  if (!selection) {
    if (!token) return { text };
    return { error: "Select a command or skill from the suggestions before sending." };
  }
  const { entry, revision, start, end } = selection;
  const matches = catalog?.entries.filter(e => e.enabled && e.trigger === token?.trigger && e.label === token.label);
  if (!token || token.start !== start || token.end !== end || catalog?.provider !== provider ||
      catalog?.revision !== revision || matches?.length !== 1 || matches[0]?.id !== entry) {
    return { error: "This choice changed or is unavailable. Select it again." };
  }
  const args = text.slice(0, start) + text.slice(end).replace(/^ /, "");
  if (provider === "codex" && token.trigger === "/" && token.label === "compact" && args.trim()) {
    return { error: "/compact can’t take extra text. Remove it to continue." };
  }
  return { text: args, entry, revision };
}
