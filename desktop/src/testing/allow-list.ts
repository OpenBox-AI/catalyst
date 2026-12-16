// The Rust bridge refuses any argv its allow-list (desktop/src-tauri/src/argv.rs)
// does not accept, before a process starts. Screen tests stand the bridge in
// with a fake, so this refuses what run_cli would, using the contract mirror in
// allow-list-contract.ts. Patterned values (paths, ids, timestamps) and
// positional checks stay with the Rust tests (and the web bridge's src/web/live/argv.ts).
import { createBridge, type CliTransport } from "../cli/bridge";
import { allowListRefusal } from "./allow-list-contract";

export { allowListRefusal };

/**
 * A test transport that runs only what run_cli would: the --json the bridge
 * owns and any argv its allow-list refuses throw before `inner` sees them.
 */
export function checkedTransport(inner: CliTransport): CliTransport {
  return {
    run(args, stdin, onLine, signal, registerCodeSubmission) {
      if (args.includes("--json")) return Promise.reject(new Error("The Rust bridge owns --json; UI callers must omit it"));
      const refusal = allowListRefusal(args);
      if (refusal !== null) return Promise.reject(new Error(`the desktop allow-list refuses \`${args.join(" ")}\`: ${refusal}`));
      return inner.run(args, stdin, onLine, signal, registerCodeSubmission);
    },
  };
}

/** A bridge over `inner` that refuses what run_cli would, for tests that script their own CLI. */
export const checkedBridge = (inner: CliTransport) => createBridge(checkedTransport(inner));
