export interface ProtectionPreset {
  id: string;
  paths: string[];
  origin: "developer";
  lifetime: "until_session_end";
  status: "active" | "released" | "expired";
  created_at: string;
  ended_at?: string;
}
export interface SessionProtectionView {
  schema_version: 1;
  revision: number;
  presets: ProtectionPreset[];
  last_session_end?: string;
}
const record = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null && !Array.isArray(v);
const text = (v: unknown): v is string => typeof v === "string" && v.length > 0 && new TextEncoder().encode(v).length <= 4096;
const date = (v: unknown): v is string => text(v) && Number.isFinite(Date.parse(v));
export function protectionPath(v: unknown): v is string {
  if (!text(v) || new TextEncoder().encode(v).length > 512 || /[\\{}:\p{Cc}]/u.test(v)) return false;
  if (new TextDecoder().decode(new TextEncoder().encode(v)) !== v) return false;
  return v.split("/").every((segment) => {
    if (!segment || segment === "." || segment === ".." || (segment.includes("**") && segment !== "**")) return false;
    for (let i = 0; i < segment.length; i++) {
      if (segment[i] !== "[") continue;
      const end = segment.indexOf("]", i + 1);
      if (end < 0) return false;
      const content = segment.slice(i + 1, end).replace(/^\^/, "");
      if (!content || content.startsWith("-") || content.endsWith("-") || content.includes("--")) return false;
      i = end;
    }
    return true;
  });
}
export function sessionProtection(v: unknown): SessionProtectionView | undefined {
  if (!record(v) || v.schema_version !== 1 || !Number.isSafeInteger(v.revision) || (v.revision as number) < 0) return;
  if (!Array.isArray(v.presets) || v.presets.length > 96 || (v.last_session_end !== undefined && !date(v.last_session_end))) return;
  const ids = new Set<string>();
  for (const p of v.presets) {
    if (!record(p) || !text(p.id) || ids.has(p.id) || p.origin !== "developer" || p.lifetime !== "until_session_end") return;
    if (!Array.isArray(p.paths) || p.paths.length > 32 || !p.paths.every(protectionPath)) return;
    if (!["active", "released", "expired"].includes(p.status as string) || !date(p.created_at)) return;
    if (p.status === "active" && (p.paths.length === 0 || p.ended_at !== undefined)) return;
    if (p.status !== "active" && !date(p.ended_at)) return;
    ids.add(p.id);
  }
  return v as unknown as SessionProtectionView;
}
