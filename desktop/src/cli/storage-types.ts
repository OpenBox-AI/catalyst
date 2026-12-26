// `openbox storage` documents (cmd/openbox/storage.go, internal/storage): what sessions left, the trash,
// and the cleanup settings. The guards check the shape the Storage page relies on, nothing more.

export interface StorageConfig { cleanup: boolean; retention_days: number; session_tmpdir: boolean; session_gib?: number; total_gib?: number; critical_gib?: number; free_percent?: number }
/** A trash item: something a session made, moved here when the session ended. */
export interface StorageItem {
  id: string;
  original_path: string;
  /** file, dir or link */
  kind: string;
  /** The evidence the session made it: scratch, write, shell or mktemp. */
  via: string;
  provider: string;
  session_id: string;
  session_key: string;
  trashed_at: string;
  bytes: number;
  purge_at?: string;
  restore_only?: boolean;
}
/** A path a session made and OpenBox recorded. */
export interface StorageTracked {
  path: string;
  kind: string;
  via: string;
  at: string;
  exists: boolean;
  bytes: number;
  /** The session's end moves it to the trash; otherwise it is only asked about. */
  movable: boolean;
  trashed?: string;
  left?: string;
}
export interface StorageSession {
  key: string;
  provider: string;
  session_id: string;
  started_at: string;
  last_seen: string;
  ended_at?: string;
  scratch_dir?: string;
  scratch_bytes: number;
  asked: boolean;
  tracked: StorageTracked[];
  activity?: string;
  reviewable?: boolean;
  keep?: boolean;
  finished?: boolean;
  collection_error?: string;
  operations?: { id: string; state: string; bytes: number; reason?: string; updated_at: string; next_retry?: string }[];
}
export interface StoragePurge { at: string; removed: number; bytes: number; error?: string }
export interface StorageStatusDoc {
  schema_version: 1;
  supported: boolean;
  config: StorageConfig;
  trash_bytes: number;
  live_bytes: number;
  trash: StorageItem[];
  sessions: StorageSession[];
  last_purge?: StoragePurge;
  inventory_version?: number;
  scanned_at?: string;
  incomplete?: boolean;
  unknown_count?: number;
  unknown_bytes?: number;
  pending_bytes?: number;
  protected_bytes?: number;
  failed_bytes?: number;
  disk_free_percent?: number;
  warnings?: string[];
}
export interface StorageRestoreDoc { schema_version: 1; restored: StorageItem[]; failed: { id: string; error: string }[] }
export interface StorageEmptyDoc { schema_version: 1; removed: string[]; bytes: number; at: string }
export interface StorageConfigDoc extends StorageConfig { schema_version: 1 }

/** The trash id form, `20261207T101112Z-0a1b2c3d`: what the allow-list accepts as a positional. */
export const TRASH_ID = /^\d{8}T\d{6}Z-[0-9a-f]{8}$/;
/** A storage session key: what `--session` takes. */
export const STORAGE_KEY = /^[0-9a-f]{12}$/;
export const MAX_RETENTION_DAYS = 365;

type Obj = Record<string, unknown>;
const obj = (v: unknown): v is Obj => typeof v === "object" && v !== null && !Array.isArray(v);
const str = (v: unknown): v is string => typeof v === "string";
const text = (v: unknown, max = 4096): v is string => typeof v === "string" && v.length > 0 && v.length <= max;
const size = (v: unknown): v is number => typeof v === "number" && Number.isSafeInteger(v) && v >= 0;
const time = (v: unknown): v is string => text(v, 64) && Number.isFinite(Date.parse(v));
const optional = <T>(v: unknown, check: (x: unknown) => x is T) => v === undefined || check(v);

function config(v: unknown): v is StorageConfig {
  return obj(v) && typeof v.cleanup === "boolean" && typeof v.session_tmpdir === "boolean" && Number.isSafeInteger(v.retention_days) && (v.retention_days as number) >= 1 && (v.retention_days as number) <= MAX_RETENTION_DAYS;
}
function item(v: unknown): v is StorageItem {
  return obj(v) && str(v.id) && TRASH_ID.test(v.id) && text(v.original_path) && text(v.kind, 16) && text(v.via, 16) && str(v.provider) && str(v.session_id)
    && str(v.session_key) && STORAGE_KEY.test(v.session_key) && time(v.trashed_at) && size(v.bytes) && optional(v.purge_at, time)
    && (v.restore_only === undefined || typeof v.restore_only === "boolean");
}
function tracked(v: unknown): v is StorageTracked {
  return obj(v) && text(v.path) && text(v.kind, 16) && text(v.via, 16) && time(v.at) && typeof v.exists === "boolean" && size(v.bytes) && typeof v.movable === "boolean"
    && optional(v.trashed, str) && optional(v.left, str);
}
function session(v: unknown): v is StorageSession {
  return obj(v) && str(v.key) && STORAGE_KEY.test(v.key) && str(v.provider) && str(v.session_id) && time(v.started_at) && time(v.last_seen) && optional(v.ended_at, time)
    && optional(v.scratch_dir, str) && size(v.scratch_bytes) && typeof v.asked === "boolean" && Array.isArray(v.tracked) && v.tracked.every(tracked)
    && optional(v.activity, str) && optional(v.collection_error, str)
    && [v.keep, v.finished, v.reviewable].every(x => x === undefined || typeof x === "boolean")
    && (v.operations === undefined || (Array.isArray(v.operations) && v.operations.every(op =>
      obj(op) && str(op.id) && str(op.state) && size(op.bytes) && optional(op.reason, str) && time(op.updated_at) && optional(op.next_retry, time))));
}
function purge(v: unknown): v is StoragePurge {
  return obj(v) && time(v.at) && size(v.removed) && size(v.bytes) && optional(v.error, str);
}

export function isStorageStatus(v: unknown): v is StorageStatusDoc {
  return obj(v) && v.schema_version === 1 && typeof v.supported === "boolean" && config(v.config) && size(v.trash_bytes) && size(v.live_bytes)
    && Array.isArray(v.trash) && v.trash.every(item) && Array.isArray(v.sessions) && v.sessions.every(session) && optional(v.last_purge, purge)
    && optional(v.scanned_at, time) && [v.unknown_count, v.unknown_bytes, v.pending_bytes, v.protected_bytes, v.failed_bytes,
      v.config.session_gib, v.config.total_gib, v.config.critical_gib, v.config.free_percent].every(x => optional(x, size))
    && (v.disk_free_percent === undefined || typeof v.disk_free_percent === "number")
    && (v.warnings === undefined || (Array.isArray(v.warnings) && v.warnings.every(str)));
}
export function isStorageRestore(v: unknown): v is StorageRestoreDoc {
  return obj(v) && v.schema_version === 1 && Array.isArray(v.restored) && v.restored.every(item) && Array.isArray(v.failed) && v.failed.every((f) => obj(f) && str(f.id) && str(f.error));
}
export function isStorageEmpty(v: unknown): v is StorageEmptyDoc {
  return obj(v) && v.schema_version === 1 && Array.isArray(v.removed) && v.removed.every((id) => str(id) && TRASH_ID.test(id)) && size(v.bytes) && time(v.at);
}
export function isStorageConfig(v: unknown): v is StorageConfigDoc {
  return obj(v) && v.schema_version === 1 && config(v);
}

/** A size as people read it: "0 bytes", "820 bytes", "4.2 MB", "1.3 GB" (powers of 1000, as Finder shows them). */
export function bytesLabel(bytes: number): string {
  if (bytes < 1000) return `${bytes} ${bytes === 1 ? "byte" : "bytes"}`;
  const units = ["KB", "MB", "GB", "TB"];
  let value = bytes / 1000;
  let unit = 0;
  while (value >= 1000 && unit < units.length - 1) {
    value /= 1000;
    unit++;
  }
  return `${value >= 100 ? Math.round(value) : value.toFixed(1)} ${units[unit]}`;
}

export type StorageAction = "keep" | "release" | "finish" | "retry" | "restore" | "empty";
export interface StoragePreview {
  action: StorageAction;
  key: string;
  token: string;
  paths: string[];
  excluded: string[];
  bytes: number;
}

export function matchesStoragePreview(v: unknown, action: StorageAction, key: string): v is StoragePreview {
  return obj(v) && v.action === action && v.key === key && str(v.token) && /^[a-f0-9]{64}$/.test(v.token)
    && size(v.bytes) && Array.isArray(v.paths) && v.paths.every(str) && Array.isArray(v.excluded) && v.excluded.every(str);
}
