import type { RunCli } from '../app-context';
import { FinopsError, finopsRequest } from '../cli/finops-client';
import type { StatusSuggestion } from '../cli/finops-types';

export const TASK_STATUSES = ['in_progress', 'completed', 'abandoned', 'reopened'] as const;
export type TaskStatus = typeof TASK_STATUSES[number];

/** The menu wording for setting each status. */
export const STATUS_ACTIONS: Record<TaskStatus, string> = { in_progress: 'Mark in progress', completed: 'Mark completed', abandoned: 'Mark abandoned', reopened: 'Reopen' };

/** The statuses a task can move to from `current`: every other one, and Reopen only for a finished task. */
export function statusChoices(current: string): TaskStatus[] {
 return TASK_STATUSES.filter(s => s !== current && (s !== 'reopened' || current === 'completed' || current === 'abandoned'));
}

/** The longest task name the CLI stores, in bytes. */
const MAX_TITLE_BYTES = 240;

/** Why the CLI would refuse `title` as a task's name (it must have text, be one line and fit 240 bytes), or null. */
export function titleProblem(title: string): string | null {
 if (!title.trim()) return 'Enter a name.';
 if (/[\r\n\u0000]/.test(title)) return 'Use one line.';
 if (new TextEncoder().encode(title.trim()).length > MAX_TITLE_BYTES) return 'Use a shorter name.';
 return null;
}

/** One update to one task. The store's revision is read just before, so only a change made in that moment conflicts. */
async function updateTask(run: RunCli, workItemId: string, change: { status: TaskStatus } | { title: string }): Promise<void> {
 const current = await finopsRequest(run, 'status');
 try {
  await finopsRequest(run, 'mutate', { operation_id: crypto.randomUUID(), epoch: current.epoch, expected_revision: current.revision, action: 'update', work_item_id: workItemId, ...change });
 } catch (e) {
  if (e instanceof FinopsError && (e.code === 'revision_conflict' || e.code === 'stale_epoch')) throw new FinopsError(e.code, 'The list changed while you were choosing, so we’ve refreshed it. Try again.');
  throw e;
 }
}

/**
 * Sets one task's status with a status-only update. Re-sending the current status is how "Keep open"
 * and "Ignore" hide a suggestion until there is new evidence.
 */
export const setTaskStatus = (run: RunCli, workItemId: string, status: TaskStatus) => updateTask(run, workItemId, { status });

/** Renames one task with a title-only update; the name is sent trimmed. */
export const renameTask = (run: RunCli, workItemId: string, title: string) => updateTask(run, workItemId, { title: title.trim() });

export interface SuggestionView { text: string; tone: 'ok' | 'warn' | 'brand'; actions: { label: string; status: TaskStatus }[] }

const day = (iso: string) => new Date(iso).toLocaleDateString('en-US', { month: 'short', day: 'numeric' });
const asStatus = (status: string): TaskStatus => (TASK_STATUSES as readonly string[]).includes(status) ? status as TaskStatus : 'in_progress';

/** What a suggestion says and the statuses it offers, the proposed one first. */
export function suggestionView(s: StatusSuggestion, current: string): SuggestionView {
 const keep = { label: 'Keep open', status: asStatus(current) };
 switch (s.kind) {
  case 'ready_to_close':
   return { text: s.bases?.length ? `Ready to close · on ${s.bases.join(', ')}` : 'Ready to close', tone: 'ok', actions: [{ label: 'Mark completed', status: 'completed' }, keep] };
  case 'idle_unmerged': {
   const n = s.unmerged ?? 0;
   return { text: `Idle · ${n} commit${n === 1 ? '' : 's'} not merged yet`, tone: 'warn', actions: [{ label: 'Abandon', status: 'abandoned' }, keep] };
  }
  case 'idle':
   return { text: `Idle since ${day(s.since)}`, tone: 'warn', actions: [{ label: 'Mark completed', status: 'completed' }, { label: 'Abandon', status: 'abandoned' }, keep] };
  case 'active_again':
   return { text: `Active again since ${day(s.since)}`, tone: 'brand', actions: [{ label: 'Reopen', status: 'reopened' }, { label: 'Ignore', status: asStatus(current) }] };
 }
}
