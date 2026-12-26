import { useEffect, useState } from 'react';
import { useApp } from '../app-context';
import { finopsRequest } from '../cli/finops-client';
import type { FinopsReceipt as Receipt, FinopsStatus, ItemSummary } from '../cli/finops-types';
import { metricRow, Note, Page } from '../ui/layout';
import { Card, ErrorNote, Loading, Metric } from '../ui/parts';
import FinopsCoverage from './FinopsCoverage';
import FinopsReceipt from './FinopsReceipt';
import { DEFAULT_COLUMNS, RenameTask, TaskTable, useOutcomes } from './FinopsTaskRow';
import { count, workCost } from './FinopsUsage';
import { renameTask, setTaskStatus, type TaskStatus } from './finops-status';

/** The CLI pages tasks 50 at a time; a session's are read in full, up to this many. */
const ITEMS_PAGE = 50;
const MAX_TASKS = 500;

type Snapshot = { status: FinopsStatus; receipt: Receipt; items: ItemSummary[]; total: number; query: Record<string, unknown> };

/**
 * A session's Work Receipts: what the session cost, its tokens and tasks; its tasks in the table
 * Costs uses (a row opens its receipt here, under a link back to these tasks); and what is recorded.
 * It reads `finops status`, the session's `receipt` (which pins a snapshot), then its `items`.
 */
export default function SessionWorkReceipts({ sessionRef, onOpenTimeline }: { sessionRef: string; onOpenTimeline: () => void }) {
 const { runCli, platform } = useApp();
 const [snapshot, setSnapshot] = useState<Snapshot | null>(null);
 const [error, setError] = useState<string | null>(null);
 const [actionError, setActionError] = useState<string | null>(null);
 const [reloads, setReloads] = useState(0);
 const [open, setOpen] = useState<string | null>(null);
 const [renaming, setRenaming] = useState<ItemSummary | null>(null);
 useEffect(() => {
  let live = true;
  if (!sessionRef) { setError('Catalyst can’t find this chat’s work. Open it again from the Workspace.'); return; }
  setError(null);
  (async () => {
   const status = await finopsRequest(runCli, 'status');
   const receipt = await finopsRequest(runCli, 'receipt', { session_ref: sessionRef, snapshot_sequence: undefined, limit: 20 });
   const query = { session_ref: sessionRef, snapshot_sequence: receipt.sequence };
   const items: ItemSummary[] = [];
   let total = 0;
   for (let offset = 0; items.length < MAX_TASKS; offset += ITEMS_PAGE) {
    const page = await finopsRequest(runCli, 'items', { ...query, limit: ITEMS_PAGE, offset });
    if (!live) return;
    items.push(...page.items);
    total = page.total;
    if (page.items.length < ITEMS_PAGE || items.length >= total) break;
   }
   if (live) setSnapshot({ status, receipt, items, total, query });
  })().catch(e => { if (live) setError(e instanceof Error ? e.message : 'This session’s tasks are unavailable.'); });
  return () => { live = false; };
 }, [runCli, sessionRef, reloads]);
 const outcomes = useOutcomes(runCli, snapshot?.items.map(i => i.id) ?? [], snapshot?.receipt.sequence);
 const changeStatus = async (item: ItemSummary, status: TaskStatus) => {
  setActionError(null);
  try { await setTaskStatus(runCli, item.id, status); }
  catch (e) { setActionError(e instanceof Error ? e.message : 'The status could not be changed.'); }
  finally { setReloads(n => n + 1); }
 };

 if (open && snapshot) {
  return <Page><FinopsReceipt workItemId={open} query={snapshot.query} sessionRef={sessionRef} onOpenTimeline={onOpenTimeline}
   onBack={() => { setOpen(null); setReloads(n => n + 1); }}/></Page>;
 }
 const coding = snapshot?.receipt.summary.coding;
 const unassigned = snapshot?.receipt.summary.unassigned;
 const cost = coding ? workCost(coding) : '';
 return <Page gap="lg" data-finops-private="true">
  <ErrorNote message={error ?? actionError}/>
  {!snapshot && !error && <Loading label="Loading tasks…"/>}
  {snapshot && coding && <>
   <div className={metricRow(3)}>
    {/* "priced so far" moves to the label, so the figure stays on one line. */}
    <Metric label={cost.includes('priced so far') ? 'Estimated cost (so far)' : 'Estimated cost'} value={cost.replace(/\s*priced so far/, '') || '—'}/>
    <Metric label="Tokens" value={count(coding.tokens.total)}/>
    <Metric label="Tasks" value={snapshot.total.toLocaleString('en-US')}/>
   </div>
   <Card title="Tasks">
    <TaskTable items={snapshot.items} outcomes={outcomes} costLabel="Chat cost" columns={DEFAULT_COLUMNS} empty="No tasks yet"
     onOpen={setOpen} onStatus={(item, s) => void changeStatus(item, s)} onRename={setRenaming}/>
   </Card>
   {unassigned && unassigned.units > 0 && <Note>{unassigned.tokens.total == null ? 'Some usage isn’t' : `${count(unassigned.tokens.total)} tokens aren’t`} linked to a task yet. Catalyst groups prompts sent a few minutes apart.</Note>}
   <FinopsCoverage summary={snapshot.receipt.summary} status={snapshot.status} device={platform.strings.device}/>
  </>}
  {renaming && <RenameTask title={renaming.title} onClose={() => setRenaming(null)} onRename={title => renameTask(runCli, renaming.id, title).then(() => setReloads(n => n + 1))}/>}
 </Page>;
}
