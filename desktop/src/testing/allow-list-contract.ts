// The Rust bridge refuses any argv its allow-list (desktop/src-tauri/src/argv.rs) does not accept, before
// a process starts. This mirrors that refusal from the contract the Rust tests generate from the
// allow-list itself: verb paths, flag names, switch versus valued flags, closed value sets and required
// flags. It imports nothing but the contract, so the screen tests (allow-list.ts) and the web page's live
// bridge (src/web/live/argv.ts, loaded by the Vite config) share it without pulling in UI modules.
import contract from "./cli-allow-list.json";

export interface FlagSpec {
  name: string;
  kind: string;
  choices?: string[];
}

export interface CommandSpec {
  path: string[];
  flags: FlagSpec[];
  required: string[];
}

export const commands = contract.commands as CommandSpec[];

const unknownVerb = (args: string[]) => `\`openbox ${args.slice(0, 3).join(" ")}\` is not a command this app runs`;

/** The longest contract verb path that prefixes the args, as the bridge matches it. */
export function specOf(args: string[]): CommandSpec | undefined {
  return commands
    .filter((s) => s.path.length <= args.length && s.path.every((p, i) => p === args[i]))
    .reduce<CommandSpec | undefined>((best, s) => (best && best.path.length >= s.path.length ? best : s), undefined);
}

/** Why the desktop bridge would refuse these UI args (without --json), or null when it would run them. */
export function allowListRefusal(args: string[]): string | null {
  const first = args[0];
  if (first === undefined) return "no command given";
  const spec = specOf(args);
  if (!spec) return unknownVerb(args);
  const verb = spec.path.join(" ");
  // A known parent with an unknown child is not the parent with a positional.
  const second = args[1];
  if (spec.path.length === 1 && second !== undefined && !second.startsWith("-") && commands.some((s) => s.path.length > 1 && s.path[0] === first)) {
    return unknownVerb(args);
  }
  const rest = args.slice(spec.path.length);
  const given = new Set<string>();
  for (let i = 0; i < rest.length; ) {
    const arg = rest[i++] as string;
    if (!arg.startsWith("-")) continue;
    const eq = arg.indexOf("=");
    const name = eq < 0 ? arg : arg.slice(0, eq);
    const inline = eq < 0 ? undefined : arg.slice(eq + 1);
    const flag = spec.flags.find((f) => f.name === name);
    if (!flag) return `\`openbox ${verb}\` does not take ${name}`;
    if (given.has(flag.name) && flag.kind !== "command_prefix" && flag.kind !== "rule_about") return `${flag.name} is given more than once`;
    given.add(flag.name);
    if (flag.kind === "switch") {
      if (inline !== undefined) return `${JSON.stringify(arg)} is not a valid value for ${flag.name}`;
      continue;
    }
    let value = inline;
    if (value === undefined) {
      if (i >= rest.length) return `${flag.name} needs a value`;
      value = rest[i++] as string;
    }
    if (flag.choices && !flag.choices.includes(value)) return `${JSON.stringify(value)} is not a valid value for ${flag.name}`;
  }
  const missing = spec.required.find((r) => !given.has(r));
  return missing === undefined ? null : `\`openbox ${verb}\` needs ${missing}`;
}
