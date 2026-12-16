// The page's side of the live web bridge: a CliTransport and a store reader over HTTP to the server in
// `server.ts`, standing where `tauriTransportFor("run_cli")` and `readStoreDoc` stand in the app. Lines
// arrive as they are printed (NDJSON over a streaming fetch); a refusal rejects, as `invoke` does.
import { isCancellable, type CliExit, type CliTransport } from "../../cli/bridge";
import type { StoreRead, StoreReader } from "../../cli/store-read";
import { clearUninstallPending } from "../../desktop-reset";
import { stringsFor } from "../../platform/strings";
import { standIn } from "../platform";

/** The bridge's routes; `server.ts` serves the same prefix. */
const API = "/__openbox";

type Message = { kind: "line"; line: string } | { kind: "exit"; code: number; stderr: string; mutating: boolean } | { kind: "error"; message: string };

async function refusal(res: Response): Promise<Error> {
  const body = (await res.json().catch(() => null)) as { error?: unknown } | null;
  return new Error(typeof body?.error === "string" ? body.error : `the web bridge answered ${res.status}`);
}

/** Posts JSON to a bridge route; the test seam. */
export type Post = (path: string, body: unknown) => Promise<Response>;
const post: Post = (path, body) => fetch(`${API}${path}`, { method: "POST", headers: { "content-type": "application/json" }, body: JSON.stringify(body) });

/**
 * Runs the CLI through the server. A cancellable command is cancelled as in the app (`prepare_cancellable_run`,
 * `cancel_cancellable_run`): it runs under a handle the server issues, cancelling posts that handle, and the
 * stream stays open, so the page still gets the CLI's own last lines and exit.
 */
export function httpTransport(postImpl: Post = post): CliTransport {
  return {
    async run(args, stdin, onLine, signal) {
      let handle: string | undefined;
      let cancel: (() => void) | undefined;
      if (isCancellable(args)) {
        const prepared = await postImpl("/compile/prepare", {});
        if (!prepared.ok) throw await refusal(prepared);
        handle = ((await prepared.json()) as { handle: string }).handle;
        const id = handle;
        cancel = () => void postImpl("/compile/cancel", { handle: id }).catch(() => undefined);
        if (signal?.aborted) await postImpl("/compile/cancel", { handle: id }).catch(() => undefined);
        else signal?.addEventListener("abort", cancel, { once: true });
      }
      try {
        const res = await postImpl("/cli", { args, stdin: stdin ?? null, ...(handle ? { handle } : {}) });
        if (!res.ok || !res.body) throw await refusal(res);
        const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
        let pending = "";
        let exit: CliExit | undefined;
        const handleLine = (text: string) => {
          if (text.trim() === "") return;
          const message = JSON.parse(text) as Message;
          if (message.kind === "line") onLine(message.line);
          else if (message.kind === "exit") exit = { code: message.code, stderr: message.stderr, ...(message.mutating ? { mutating: true } : {}) };
          else throw new Error(message.message);
        };
        for (;;) {
          const { value, done } = await reader.read();
          if (done) break;
          const parts = (pending + value).split("\n");
          pending = parts.pop() ?? "";
          parts.forEach(handleLine);
        }
        handleLine(pending);
        if (!exit) throw new Error("The web bridge closed before the CLI finished");
        return exit;
      } finally {
        if (cancel) signal?.removeEventListener("abort", cancel);
      }
    },
  };
}

/** The verbs only the signed app may run from the page (`DESKTOP_ONLY_VERBS` in server.ts). */
const DESKTOP_ONLY = new Set(["uninstall", "admin-finalize"]);

/**
 * The uninstall steps never run from a browser: the CLI's purge could not be finished here, so it would
 * leave a half-uninstalled Mac. The page shows the browser stand-in and the app's own refusal state (the
 * CLI's error), nothing changes on this Mac, and the uninstall the screen began is not left pending.
 */
export function desktopOnlyStandIns(inner: CliTransport): CliTransport {
  return {
    async run(args, stdin, onLine, signal) {
      if (!DESKTOP_ONLY.has(args[0] ?? "")) return inner.run(args, stdin, onLine, signal);
      standIn("Uninstall OpenBox", "Desktop only: nothing ran in the browser.");
      clearUninstallPending();
      const { device } = stringsFor(navigator.userAgent);
      onLine(JSON.stringify({ schema_version: 1, event: "error", code: "desktop_only", message: `Uninstall runs only in the OpenBox app. Nothing on this ${device} was changed.` }));
      return { code: 1, stderr: "" };
    },
  };
}

/** `read_store_doc` through the server; a failure rejects and the CLI answers instead. */
export const httpStoreReader: StoreReader = async (args, stdin) => {
  const res = await post("/store", { args, stdin: stdin ?? null });
  if (!res.ok) throw await refusal(res);
  return (await res.json()) as StoreRead;
};

/** Which CLI binary the server runs, for the page's note. */
export async function liveBinary(): Promise<{ bin: string | null; source: string | null }> {
  const res = await fetch(`${API}/info`);
  return res.ok ? ((await res.json()) as { bin: string | null; source: string | null }) : { bin: null, source: null };
}
