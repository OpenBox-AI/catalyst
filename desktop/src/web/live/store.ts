// The live web bridge's `read_store_doc`: the same read-only reads of the CLI's local store that
// src-tauri/src/store.rs makes (docs/architecture.md), through `v1_state` and
// `v1_doc`, with the same keys, caps and fallback reasons. A document is the CLI's own stdout, byte for
// byte; anything that cannot be trusted is a fallback and the page runs the CLI instead. Node only.
import { statSync } from "node:fs";
import { homedir } from "node:os";
import { isAbsolute, join } from "node:path";
import { zstdDecompressSync } from "node:zlib";
import type { StoreRead } from "../../cli/store-read";
import { validateArgv } from "./argv";

export const READ_CONTRACT = "1";
const READ_BUDGET_MS = 50;
const BUSY_TIMEOUT_MS = 50;
const HEARTBEAT_OLD_MS = 10_000;
const DECODED_CAP = 8 << 20;
const CODEC_ZSTD = 0x01;
const FINOPS_INPUT_CAP = 64 * 1024;
/** `cli::TIMELINE_DOCUMENT_CAP`: the largest timeline or FinOps document the page receives. */
export const TIMELINE_DOCUMENT_CAP = 2 << 20;

export const FALLBACKS = ["not_cached", "no_home", "store_missing", "open_failed", "read_contract", "no_document", "busy", "query_failed", "unknown_codec", "decode_failed", "too_large", "slow"] as const;
export type Fallback = (typeof FALLBACKS)[number];

interface CachedRead { kind: string; key: string; cap: number }

/** A stdin object as the key writes it: compact, keys sorted by their UTF-8 bytes at every depth. */
function canonical(value: unknown): unknown {
  if (Array.isArray(value)) return value.map(canonical);
  if (typeof value !== "object" || value === null) return value;
  const keys = Object.keys(value).sort((a, b) => Buffer.compare(Buffer.from(a), Buffer.from(b)));
  return Object.fromEntries(keys.map((k) => [k, canonical((value as Record<string, unknown>)[k])]));
}

function canonicalStdin(input: string): string | null {
  if (Buffer.byteLength(input) > FINOPS_INPUT_CAP || input.includes("\0")) return null;
  try {
    const value: unknown = JSON.parse(input);
    return typeof value === "object" && value !== null && !Array.isArray(value) ? JSON.stringify(canonical(value)) : null;
  } catch {
    return null;
  }
}

/** `cached_read`: the `v1_doc` kind and key that answer these UI args, or null when the store caches none. */
export function cachedRead(args: string[], stdin: string | null): CachedRead | null {
  const cmd = validateArgv(args);
  if ("refusal" in cmd) return null;
  const a = cmd.argv.filter((x) => x !== "--json" && x !== "--no-ingest");
  const joined = a.join(" ");
  let read: { kind: string; cap: number; takesStdin: boolean } | null = null;
  if (joined === "session list" || joined === "session list --all" || /^session list --state (needs-you|on-track|released)$/.test(joined)) read = { kind: "session_list", cap: DECODED_CAP, takesStdin: false };
  else if (a.length === 4 && a[0] === "timeline" && a[1] === "--session-ref" && a[3] === "--from-end") read = { kind: "timeline_list", cap: TIMELINE_DOCUMENT_CAP, takesStdin: false };
  else if (joined === "finops summary --query-stdin") read = { kind: "finops_summary", cap: TIMELINE_DOCUMENT_CAP, takesStdin: true };
  if (!read) return null;
  let key = a.join("\0");
  if (read.takesStdin !== (stdin !== null)) return null;
  if (stdin !== null) {
    const input = canonicalStdin(stdin);
    if (input === null) return null;
    key += `\0${input}`;
  }
  return { kind: read.kind, key, cap: read.cap };
}

/** `<OpenBox home>/store/openbox.db`, at the home the CLI resolves; null without one. */
export function storePathFor(env: NodeJS.ProcessEnv = process.env, home: string = homedir()): string | null {
  const configured = env.OPENBOX_HOME;
  if (configured) return isAbsolute(configured) ? join(configured, "store", "openbox.db") : null;
  return home ? join(home, ".openbox", "store", "openbox.db") : null;
}

/** `decode`: codec byte 0x01, then one zstd frame of at most 8 MiB of UTF-8. */
function decode(blob: Uint8Array, cap: number): string | Fallback {
  if (blob.length === 0) return "decode_failed";
  if (blob[0] !== CODEC_ZSTD) return "unknown_codec";
  let out: Buffer;
  try {
    out = zstdDecompressSync(blob.subarray(1), { maxOutputLength: DECODED_CAP + 1 });
  } catch (e) {
    return e instanceof RangeError || (e as { code?: string }).code === "ERR_BUFFER_TOO_LARGE" ? "too_large" : "decode_failed";
  }
  if (out.length > DECODED_CAP) return "too_large";
  let text: string;
  try {
    text = new TextDecoder("utf-8", { fatal: true }).decode(out);
  } catch {
    return "decode_failed";
  }
  if (text.trim() === "") return "decode_failed";
  if (Buffer.byteLength(text.replace(/[\r\n]+$/, "")) > cap) return "too_large";
  return text;
}

type Db = { prepare(sql: string): { get(...params: unknown[]): Record<string, unknown> | undefined; setReadBigInts(on: boolean): void }; exec(sql: string): void; close(): void };

/** One store reader for the server's lifetime: a reused read-only connection and the fallback counts. */
export function createStoreReader(path: string | null, now: () => number = Date.now) {
  let open: { db: Db; ino: string } | null = null;
  let direct = 0;
  const fallbacks = Object.fromEntries(FALLBACKS.map((f) => [f, 0])) as Record<Fallback, number>;
  let logged: Fallback | "direct" | undefined;

  async function connection(file: string): Promise<Db | Fallback> {
    let ino: string;
    try {
      const s = statSync(file);
      ino = `${s.dev}:${s.ino}`;
    } catch (e) {
      open?.db.close();
      open = null;
      return (e as { code?: string }).code === "ENOENT" ? "store_missing" : "open_failed";
    }
    if (open?.ino === ino) return open.db;
    open?.db.close();
    open = null;
    try {
      const { DatabaseSync } = await import("node:sqlite");
      const db = new DatabaseSync(file, { readOnly: true, timeout: BUSY_TIMEOUT_MS }) as unknown as Db;
      db.exec("PRAGMA query_only=1");
      open = { db, ino };
      return db;
    } catch (e) {
      return busy(e) ? "busy" : "open_failed";
    }
  }

  const busy = (e: unknown) => /SQLITE_BUSY|SQLITE_LOCKED|database is locked|database is busy/i.test(String((e as { message?: string }).message ?? e));

  async function readDocument(read: CachedRead): Promise<{ body: string; heartbeatMs: number } | Fallback> {
    if (!path) return "no_home";
    const started = now();
    const db = await connection(path);
    if (typeof db === "string") return db;
    try {
      const contract = db.prepare("SELECT value FROM meta WHERE key = 'read_contract'").get();
      if (!contract || contract.value !== READ_CONTRACT) return "read_contract";
      // One statement, so the heartbeat and the document come from one snapshot.
      const statement = db.prepare(`SELECT s.read_contract AS contract, s.heartbeat_at AS heartbeat,
        (SELECT d.json FROM v1_doc d WHERE d.kind = ? AND d.key = ?) AS json FROM v1_state s`);
      // The heartbeat is Unix nanoseconds, past the largest exact JavaScript number.
      statement.setReadBigInts(true);
      const row = statement.get(read.kind, read.key);
      if (!row) return "query_failed";
      if (row.contract !== READ_CONTRACT) return "read_contract";
      if (row.heartbeat === null || row.heartbeat === undefined || row.json === null || row.json === undefined) return "no_document";
      if (!(row.json instanceof Uint8Array)) return "unknown_codec";
      const body = decode(row.json, read.cap);
      if (FALLBACKS.includes(body as Fallback)) return body as Fallback;
      if (now() - started > READ_BUDGET_MS) {
        // A slow connection is not trusted for the next read, as in store.rs.
        open?.db.close();
        open = null;
        return "slow";
      }
      return { body, heartbeatMs: Number(BigInt(row.heartbeat as bigint | number) / 1_000_000n) };
    } catch (e) {
      open?.db.close();
      open = null;
      return busy(e) ? "busy" : "query_failed";
    }
  }

  function record(outcome: Fallback | "direct") {
    if (outcome === "direct") direct++;
    else fallbacks[outcome]++;
    if (outcome === "not_cached" || outcome === logged) return;
    logged = outcome;
    console.info(outcome === "direct" ? "[openbox web] reading history from the local store" : `[openbox web] reading history through the CLI: the local store answered ${outcome}`);
  }

  return {
    async read(args: string[], stdin: string | null): Promise<StoreRead> {
      const cached = cachedRead(args, stdin);
      const outcome = cached ? await readDocument(cached) : "not_cached";
      if (typeof outcome === "string") {
        record(outcome);
        return { kind: "fallback", reason: outcome };
      }
      record("direct");
      const heartbeatMs = Math.max(0, outcome.heartbeatMs);
      return { kind: "document", body: outcome.body, heartbeat_at_ms: heartbeatMs, heartbeat_old: now() - heartbeatMs >= HEARTBEAT_OLD_MS };
    },
    diagnostics: () => ({ direct, fallbacks: { ...fallbacks } }),
    close() {
      open?.db.close();
      open = null;
    },
  };
}
