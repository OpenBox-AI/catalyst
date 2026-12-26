import type { RunCli } from '../app-context';
import { isFinops, type FinopsData, type FinopsKind, type FinopsOutcome } from './finops-types';

export class FinopsError extends Error {
 constructor(readonly code: string, message: string) { super(message); }
}
async function finopsRun<K extends FinopsKind>(run: RunCli, kind: K, args: string[], input?: Record<string, unknown>): Promise<FinopsData[K]> {
 const result = await run(['finops', kind, ...args], input).done;
 if (result.kind === 'error') throw new FinopsError(result.code, result.message);
 if (result.kind !== 'document' || !isFinops(result.body) || result.body.kind !== kind) throw new FinopsError('upgrade_required', 'Update Catalyst’s command-line tool to use local cost tracking.');
 return result.body.data as FinopsData[K];
}
export async function finopsRequest<K extends Exclude<FinopsKind, 'outcome'>>(run: RunCli, kind: K, input?: Record<string, unknown>): Promise<FinopsData[K]> {
 const flag = kind === 'status' ? [] : [kind === 'settings' || kind === 'mutate' ? '--request-stdin' : '--query-stdin'];
 return finopsRun(run, kind, flag, input);
}
/** The commits linked to one task, read from the task's own checkouts; the id goes on the command line, nothing on stdin. */
export async function finopsOutcome(run: RunCli, workItemId: string): Promise<FinopsOutcome> {
 if (!/^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$/.test(workItemId)) throw new FinopsError('invalid_input', 'This task cannot be read.');
 return finopsRun(run, 'outcome', ['--work-item', workItemId]);
}

/** Local calendar boundaries preserve DST transitions; the CLI receives UTC instants. */
export function finopsRange(range: string, now = new Date(), startDate = '', endDate = ''): { start: string; end: string } {
 const start = new Date(now); start.setHours(0,0,0,0);
 const end = new Date(start); end.setDate(end.getDate() + 1);
 if (range === 'week') start.setDate(start.getDate() - (start.getDay() + 6) % 7);
 if (range === 'month') start.setDate(1);
 if (range === 'custom') {
  const parse = (s: string) => {
   if (!/^\d{4}-\d{2}-\d{2}$/.test(s)) throw new Error('Choose valid dates.');
   const [y,m,d] = s.split('-').map(Number) as [number, number, number];
   const date = new Date(y, m-1, d);
   if (date.getFullYear() !== y || date.getMonth() !== m-1 || date.getDate() !== d) throw new Error('Choose valid dates.');
   return date;
  };
  start.setTime(parse(startDate).getTime()); end.setTime(parse(endDate).getTime()); end.setDate(end.getDate()+1);
 }
 if (start >= end || end.getTime() - start.getTime() > 367 * 86400000) throw new Error('Choose a date range of up to one year.');
 return { start: start.toISOString(), end: end.toISOString() };
}
