export interface ArchiveItem { id: string; session_ref: string; source_kind: "activity" | "finding" | "test_run"; source_id: string; saved_at: string; completeness: "complete" | "partial" | "unavailable"; bytes: number }
export interface ArchiveBundle extends Omit<ArchiveItem, "bytes"> { schema_version: 1; missing_parts: string[]; data: unknown }
export interface ArchiveListDoc { schema_version: 1; mode: "list"; session_ref: string; items: ArchiveItem[]; unavailable: { id: string; bytes: number; reason: string }[]; used_bytes: number; budget_bytes: number }
export interface ArchiveBundleDoc { schema_version: 1; mode: "preserve" | "show"; session_ref: string; bundle: ArchiveBundle }
type Obj = Record<string, unknown>;
const obj = (v: unknown): v is Obj => typeof v === "object" && v !== null && !Array.isArray(v);
const text = (v: unknown, max = 512): v is string => typeof v === "string" && v.length > 0 && new TextEncoder().encode(v).length <= max;
const integer = (v: unknown): v is number => typeof v === "number" && Number.isSafeInteger(v) && v >= 0;
const scope = (v: unknown): v is string => typeof v === "string" && /^sref1_[a-f0-9]{64}$/.test(v);
export function archiveScope(id: unknown): string | null { return typeof id === "string" && /^ar1_[a-f0-9]{64}_[a-f0-9]{48}$/.test(id) ? `sref1_${id.slice(4, 68)}` : null; }
function item(v: unknown): v is ArchiveItem {
  return obj(v) && scope(v.session_ref) && archiveScope(v.id) === v.session_ref && text(v.source_id, 256) && ["activity", "finding", "test_run"].includes(v.source_kind as string) && ["complete", "partial", "unavailable"].includes(v.completeness as string) && text(v.saved_at, 64) && Number.isFinite(Date.parse(v.saved_at));
}
export function isArchiveList(v: unknown): v is ArchiveListDoc {
  if (!obj(v) || v.schema_version !== 1 || v.mode !== "list" || !(v.session_ref === "" || scope(v.session_ref)) || !integer(v.used_bytes) || !integer(v.budget_bytes) || v.budget_bytes === 0) return false;
  if (!Array.isArray(v.items) || v.items.length > 4096 || !v.items.every((x) => item(x) && integer(x.bytes) && (v.session_ref === "" || x.session_ref === v.session_ref))) return false;
  return Array.isArray(v.unavailable) && v.unavailable.length <= 4096 && v.unavailable.every((x) => obj(x) && archiveScope(x.id) !== null && (v.session_ref === "" || archiveScope(x.id) === v.session_ref) && integer(x.bytes) && text(x.reason));
}
export function isArchiveBundle(v: unknown): v is ArchiveBundleDoc {
  if (!obj(v) || v.schema_version !== 1 || !["preserve", "show"].includes(v.mode as string) || !scope(v.session_ref) || !item(v.bundle)) return false;
  const b = v.bundle as unknown as Obj;
  return b.schema_version === 1 && b.session_ref === v.session_ref && Array.isArray(b.missing_parts) && b.missing_parts.length <= 128 && b.missing_parts.every((x) => text(x)) && "data" in b && (b.completeness !== "complete" || b.missing_parts.length === 0);
}
