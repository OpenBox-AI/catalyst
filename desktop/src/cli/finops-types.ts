export const WORK_TYPES = ['feature', 'bugfix', 'docs', 'style', 'refactor', 'test', 'other', 'unknown'] as const;
export const ACTIVITIES = ['investigate', 'implement', 'test', 'document', 'review', 'rework', 'mixed', 'unknown'] as const;
export type Tokens = Record<'input' | 'output' | 'cache_read' | 'cache_write' | 'reasoning' | 'total', number | null>;
// The re-reading fields are absent from an older CLI's documents; a screen treats that as not recorded.
export interface Totals { units: number; tokens: Tokens; unknown_units: number; priced_units: number; unpriced_units: number; estimated_usd_nanos: number; estimated_cache_read_usd_nanos?: number; split_recorded_usd_nanos?: number; split_unrecorded_units?: number; reported: Record<string, number> }
export interface FinopsStatus { version: number; epoch: number; revision: number; sequence: number; settings: { enabled: boolean; suggestions: boolean; retention_days: number; budget_bytes: number; timezone: string }; bytes: number; capacity_warning: boolean; maintenance_due: boolean; partial: boolean; health: string; observations: number; pending_jobs: number; pending_collections: number }
export interface SessionMembership { provider: string; provenance: string; created_at: string; updated_at: string }
export interface Coverage { analysis_interrupted: number; analysis_retry_pending: number; analysis_completed: number; analysis_abstained: number; incomplete_attempts: number; failed_attempts: number; source_gaps: number; unreported: number; unlinked: number; analysis_pending: number; analysis_failed: number; reasons: Record<string, number> }
export interface WorkItem { memberships?: Record<string, SessionMembership>; id: string; project: string; title: string; type: string; status: string; provenance: string; revision: number; created_at: string; updated_at: string; partial: boolean; alias_of?: string; title_source?: string; title_at?: string; status_at?: string }
// Shares are basis points (0-10000). Effort groups are activity names plus 'unlabelled'.
export interface Effort { by_activity: { key: string; totals: Totals }[]; labelled_usd_nanos: number; unlabelled_usd_nanos: number; rework_share_bp?: number; unlabelled_share_bp?: number; partial: boolean }
export interface Baseline { work_type: string; median_usd_nanos: number; tasks: number }
export interface ItemSummary extends WorkItem { whole_item_totals: Totals; sessions: number; providers: string[]; last_activity?: string; totals: Totals; analysis: Totals; effort?: Effort; baseline?: Baseline }
export interface FinopsItems { project?: string; version: number; epoch: number; revision: number; sequence: number; items: ItemSummary[]; total: number }
export interface FinopsSummary { projects: Record<string,string>; coverage: Coverage; version: number; epoch: number; revision: number; sequence: number; coding: Totals; analysis: Totals; inclusive: Totals; unassigned: Totals; uncertain: Totals; session_aggregates: Totals; groups: { key: string; totals: Totals }[]; partial: boolean; earliest_available?: string }
export interface Money { currency: string; nanos: number; source: string; rate_version?: string; cache_read_nanos?: number }
export interface ReceiptUnit { session_ref?: string; turn_id?: string; window_id?: string; granularity?: string; overlap?: string; id: string; provider: string; project: string; session_id: string; model: string; purpose: string; source_time: string; evidence: string; tokens: Tokens; raw: Tokens; accounting: string; reported?: Money; estimate?: Money; issues?: string[]; allocation?: { observation_id: string; work_item_id: string; activity: string; provenance: string } }
export interface Suggestion { job_id: string; title: string; type: string; activity: string; continuation_id?: string; confidence: string; status: string; model: string; evidence_refs: string[] }
export interface FinopsReceipt { corrections: {operation_id:string;action:string;at:string;undoable:boolean}[]; corrections_total:number; version: number; epoch: number; revision: number; sequence: number; item?: WorkItem; summary: FinopsSummary; units: ReceiptUnit[]; total: number; suggestions: Suggestion[] }
export interface MutationResult { epoch: number; revision: number; work_item_id?: string; duplicate: boolean }
/** A commit credited to one task through its OpenBox-Session trailer; the subject stays on this machine. */
export interface LinkedCommit { sha: string; subject: string; author_time: string; lines_added: number; lines_removed: number; checkout: string; landed?: boolean }
/** A status change git and inactivity propose for a task; only the developer applies it. */
export interface StatusSuggestion { kind: 'ready_to_close' | 'idle' | 'idle_unmerged' | 'active_again'; since: string; unmerged?: number; bases?: string[] }
export interface FinopsOutcome { version: number; epoch: number; revision: number; sequence: number; work_item_id: string; since?: string; commits: LinkedCommit[]; linked: number; totals: { lines_added: number; lines_removed: number }; note: string; scan_limit: number; bound_reached: boolean; checkouts: { path: string; scanned: number; bound_reached: boolean; bases?: string[]; missing_bases?: string[] }[]; unavailable_checkouts: { path: string; reason: 'missing' | 'unreadable' | 'not_a_repository' }[]; sessions_without_checkout: { provider: string; session_id: string; session_ref?: string }[]; detail_expired: boolean; suggestion?: StatusSuggestion }
export type FinopsData = { status: FinopsStatus; settings: FinopsStatus; summary: FinopsSummary; items: FinopsItems; receipt: FinopsReceipt; mutate: MutationResult; outcome: FinopsOutcome };
export type FinopsKind = keyof FinopsData;
export type FinopsDoc<K extends FinopsKind = FinopsKind> = { schema_version: number; finops_version: number; kind: K; data: FinopsData[K] };
const object = (v: unknown): v is Record<string, unknown> => typeof v === 'object' && v !== null && !Array.isArray(v);
const integer = (v: unknown): v is number => typeof v === 'number' && Number.isSafeInteger(v) && v >= 0;
const strings = (v: Record<string, unknown>, keys: string[]) => keys.every(k => typeof v[k] === 'string');
const numbers = (v: Record<string, unknown>, keys: string[]) => keys.every(k => integer(v[k]));
const optionalNumbers = (v: Record<string, unknown>, keys: string[]) => keys.every(k => v[k] === undefined || integer(v[k]));
const list = (v: unknown, guard: (v: unknown) => boolean): boolean => Array.isArray(v) && v.every(guard);
function tokens(v: unknown): boolean { return object(v) && ['input','output','cache_read','cache_write','reasoning','total'].every(k => v[k] === null || integer(v[k])); }
function totals(v: unknown): boolean { return object(v) && numbers(v, ['units','unknown_units','priced_units','unpriced_units','estimated_usd_nanos']) && optionalNumbers(v, ['estimated_cache_read_usd_nanos','split_recorded_usd_nanos','split_unrecorded_units']) && tokens(v.tokens) && object(v.reported) && Object.values(v.reported).every(integer); }
const share = (v: unknown) => v === undefined || integer(v) && v <= 10000;
function effort(v: unknown): boolean { return object(v) && list(v.by_activity, g => object(g) && typeof g.key === 'string' && totals(g.totals)) && numbers(v, ['labelled_usd_nanos','unlabelled_usd_nanos']) && share(v.rework_share_bp) && share(v.unlabelled_share_bp) && typeof v.partial === 'boolean'; }
function baseline(v: unknown): boolean { return object(v) && typeof v.work_type === 'string' && numbers(v, ['median_usd_nanos','tasks']); }
function membership(v: unknown): boolean { return object(v) && strings(v, ['provider','provenance','created_at','updated_at']); }
function coverage(v: unknown): boolean { return object(v) && numbers(v, ['source_gaps','unreported','unlinked','analysis_pending','analysis_failed','analysis_interrupted','analysis_retry_pending','analysis_completed','analysis_abstained','incomplete_attempts','failed_attempts']) && object(v.reasons) && Object.values(v.reasons).every(integer); }
function item(v: unknown): boolean { return object(v) && strings(v, ['id','project','title','type','status','provenance','created_at','updated_at']) && integer(v.revision) && WORK_TYPES.includes(v.type as typeof WORK_TYPES[number]) && typeof v.partial === 'boolean' && (v.memberships === undefined || (object(v.memberships) && Object.entries(v.memberships).every(([ref,m]) => /^sref1_[0-9a-f]{64}$/.test(ref) && membership(m)))); }
function summary(v: unknown): boolean { return object(v) && numbers(v, ['version','epoch','revision','sequence']) && ['coding','analysis','inclusive','unassigned','uncertain','session_aggregates'].every(k => totals(v[k])) && typeof v.partial === 'boolean' && object(v.projects) && Object.values(v.projects).every(p => typeof p === 'string') && coverage(v.coverage) && list(v.groups, g => object(g) && typeof g.key === 'string' && totals(g.totals)); }
function money(v: unknown): boolean { return object(v) && strings(v, ['currency','source']) && integer(v.nanos) && (v.rate_version === undefined || typeof v.rate_version === 'string') && optionalNumbers(v, ['cache_read_nanos']); }
function unit(v: unknown): boolean { return object(v) && strings(v, ['id','provider','project','session_id','model','purpose','source_time','evidence','accounting']) && (v.session_ref === undefined || typeof v.session_ref === 'string' && /^sref1_[0-9a-f]{64}$/.test(v.session_ref)) && ['turn_id','window_id','granularity','overlap'].every(k => v[k] === undefined || typeof v[k] === 'string' && (v[k] as string).length <= 512) && tokens(v.tokens) && tokens(v.raw) && (v.reported === undefined || money(v.reported)) && (v.estimate === undefined || money(v.estimate)) && (v.allocation === undefined || (object(v.allocation) && strings(v.allocation, ['observation_id','work_item_id','activity','provenance']))); }
function linkedCommit(v: unknown): boolean { return object(v) && strings(v, ['sha','subject','author_time','checkout']) && /^[0-9a-f]{40}([0-9a-f]{24})?$/.test(v.sha as string) && numbers(v, ['lines_added','lines_removed']) && (v.landed === undefined || typeof v.landed === 'boolean'); }
const names = (v: unknown) => v === undefined || list(v, n => typeof n === 'string');
function statusSuggestion(v: unknown): boolean { return object(v) && ['ready_to_close','idle','idle_unmerged','active_again'].includes(v.kind as string) && typeof v.since === 'string' && optionalNumbers(v, ['unmerged']) && names(v.bases); }
function outcome(d: Record<string, unknown>): boolean {
 return d.version === 1 && typeof d.work_item_id === 'string' && (d.since === undefined || typeof d.since === 'string') && typeof d.note === 'string' && numbers(d, ['linked','scan_limit']) && ['bound_reached','detail_expired'].every(k => typeof d[k] === 'boolean') && object(d.totals) && numbers(d.totals, ['lines_added','lines_removed'])
  && list(d.commits, linkedCommit) && (d.commits as unknown[]).length === d.linked
  && list(d.checkouts, c => object(c) && typeof c.path === 'string' && integer(c.scanned) && typeof c.bound_reached === 'boolean' && names(c.bases) && names(c.missing_bases))
  && (d.suggestion === undefined || statusSuggestion(d.suggestion))
  && list(d.unavailable_checkouts, c => object(c) && typeof c.path === 'string' && ['missing','unreadable','not_a_repository'].includes(c.reason as string))
  && list(d.sessions_without_checkout, s => object(s) && strings(s, ['provider','session_id']) && (s.session_ref === undefined || typeof s.session_ref === 'string' && /^sref1_[0-9a-f]{64}$/.test(s.session_ref)));
}
export function isFinops(v: unknown): v is FinopsDoc {
 if (!object(v) || v.schema_version !== 1 || v.finops_version !== 1 || !object(v.data)) return false;
 const d = v.data;
 if (!numbers(d, ['epoch','revision']) || (v.kind !== 'mutate' && !integer(d.sequence))) return false;
 switch (v.kind) {
 case 'status': case 'settings': return d.version === 1 && object(d.settings) && typeof d.settings.enabled === 'boolean' && typeof d.settings.suggestions === 'boolean' && numbers(d.settings, ['retention_days','budget_bytes']) && typeof d.settings.timezone === 'string' && numbers(d, ['bytes','observations','pending_jobs','pending_collections']) && ['capacity_warning','maintenance_due','partial'].every(k => typeof d[k] === 'boolean') && typeof d.health === 'string';
 case 'summary': return d.version === 1 && summary(d);
 case 'items': return d.version === 1 && (d.project === undefined || typeof d.project === 'string' && d.project.length > 0) && integer(d.total) && list(d.items, i => item(i) && object(i) && totals(i.totals) && totals(i.whole_item_totals) && totals(i.analysis) && integer(i.sessions) && list(i.providers,p=>typeof p==='string') && (i.effort === undefined || effort(i.effort)) && (i.baseline === undefined || baseline(i.baseline)));
 case 'receipt': return d.version === 1 && integer(d.total) && (d.item === undefined || item(d.item)) && summary(d.summary) && integer(d.corrections_total) && list(d.corrections,c=>object(c) && strings(c,['operation_id','action','at']) && typeof c.undoable==='boolean') && list(d.units, unit) && list(d.suggestions, s => object(s) && strings(s, ['job_id','title','type','activity','confidence','status','model']) && list(s.evidence_refs, e => typeof e === 'string'));
 case 'mutate': return typeof d.duplicate === 'boolean' && (d.work_item_id === undefined || typeof d.work_item_id === 'string');
 case 'outcome': return outcome(d);
 default: return false;
 }
}
