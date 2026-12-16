import { describe, expect, it, vi } from 'vitest';
import { finopsOutcome, finopsRange, finopsRequest } from './finops-client';
import { checkedBridge } from '../testing/allow-list';
import { isFinops } from './finops-types';
import { readFileSync } from 'node:fs';

const fixture = (kind: string) => JSON.parse(readFileSync(new URL(`./testdata/finops-${kind}.json`, import.meta.url),'utf8')) as unknown;
describe('FinOps CLI contract', () => {
 it('accepts real Go CLI documents for every public verb', () => {
  for (const kind of ['status','summary','items','receipt','mutate','settings','outcome']) expect(isFinops(fixture(kind)),kind).toBe(true);
 });
 it('accepts linked commits and rejects a malformed outcome', () => {
  type Outcome = {data:Record<string,unknown>&{commits:Record<string,unknown>[];linked:number;unavailable_checkouts:Record<string,unknown>[];totals:Record<string,unknown>}};
  const linked = () => {
   const doc = fixture('outcome') as Outcome;
   doc.data.commits = [{sha:'0123456789abcdef0123456789abcdef01234567',subject:'local subject',author_time:'2026-11-17T10:00:00Z',lines_added:3,lines_removed:1,checkout:'/repo'}];
   doc.data.linked = 1;
   doc.data.totals = {lines_added:3,lines_removed:1};
   doc.data.unavailable_checkouts = [{path:'/gone',reason:'missing'},{path:'/broken',reason:'unreadable'},{path:'/plain',reason:'not_a_repository'}];
   return doc;
  };
  expect(isFinops(linked())).toBe(true);
  const short = linked(); short.data.commits[0]!.sha = 'HEAD';
  expect(isFinops(short)).toBe(false);
  const miscounted = linked(); miscounted.data.linked = 2;
  expect(isFinops(miscounted)).toBe(false);
  const negative = linked(); negative.data.commits[0]!.lines_added = -1;
  expect(isFinops(negative)).toBe(false);
  const reason = linked(); reason.data.unavailable_checkouts[0]!.reason = 'deleted';
  expect(isFinops(reason)).toBe(false);
  const bound = linked(); bound.data.bound_reached = 'yes';
  expect(isFinops(bound)).toBe(false);
  const note = linked(); delete note.data.note;
  expect(isFinops(note)).toBe(false);
 });
 it('reads a task outcome by id with no stdin and refuses an id that could be a flag', async () => {
  const doc = fixture('outcome');
  const run = vi.fn(async (_args: string[], _input: string|undefined, onLine: (s:string)=>void) => { onLine(JSON.stringify(doc)); return {code:0,stderr:''}; });
  const {runCli} = checkedBridge({run});
  const id = (doc as {data:{work_item_id:string}}).data.work_item_id;
  await expect(finopsOutcome(runCli, id)).resolves.toMatchObject({work_item_id: id});
  expect(run.mock.calls[0]?.[0]).toEqual(['finops','outcome','--work-item',id]);
  expect(run.mock.calls[0]?.[1]).toBeUndefined();
  for (const bad of ['', '--json', 'work 1', 'x'.repeat(129)]) await expect(finopsOutcome(runCli, bad)).rejects.toMatchObject({code:'invalid_input'});
  expect(run).toHaveBeenCalledTimes(1);
 });
 it('rejects unsafe numeric values and unknown contracts', () => {
  const doc = fixture('status') as { finops_version: number; data: { bytes: number } };
  doc.data.bytes = Number.MAX_SAFE_INTEGER+1;
  expect(isFinops(doc)).toBe(false);
  doc.data.bytes=0;doc.finops_version=2;
  expect(isFinops(doc)).toBe(false);
 });
 it('rejects missing or malformed receipt coverage and contribution fields', () => {
  const summary = fixture('summary') as {data:Record<string,unknown>};
  delete summary.data.coverage;
  expect(isFinops(summary)).toBe(false);
  const broken = fixture('summary') as {data:{coverage:Record<string,unknown>}};
  broken.data.coverage.analysis_failed = 'unknown';
  expect(isFinops(broken)).toBe(false);
  const items = fixture('items') as {data:{project?:unknown;items:Record<string,unknown>[]}};
  const item = items.data.items[0]!;
  delete item.whole_item_totals;
  expect(isFinops(items)).toBe(false);
  const membership = fixture('items') as {data:{items:Record<string,unknown>[]}};
  membership.data.items[0]!.memberships = {native: {provider:'codex',provenance:'developer',created_at:'2026-11-16T00:00:00Z',updated_at:'2026-11-16T00:00:00Z'}};
  expect(isFinops(membership)).toBe(false);
  const project = fixture('items') as {data:{project:unknown}};
  project.data.project = 42;
  expect(isFinops(project)).toBe(false);
 });
 it('accepts the re-reading cost on totals and estimates, and rejects it malformed', () => {
  const items = fixture('items') as {data:{items:Record<string,Record<string,unknown>>[]}};
  Object.assign(items.data.items[0]!.totals!, {estimated_cache_read_usd_nanos: 600, split_recorded_usd_nanos: 900, split_unrecorded_units: 1});
  expect(isFinops(items)).toBe(true);
  items.data.items[0]!.totals!.estimated_cache_read_usd_nanos = -1;
  expect(isFinops(items)).toBe(false);
  const receipt = fixture('receipt') as {data:{units:Record<string,Record<string,unknown>>[]}};
  const priced = receipt.data.units[0]!;
  priced.estimate = {currency:'USD',nanos:40,source:'https://example.test',cache_read_nanos:12};
  expect(isFinops(receipt)).toBe(true);
  priced.estimate.cache_read_nanos = '12';
  expect(isFinops(receipt)).toBe(false);
 });
 it('accepts a task effort split and baseline, and rejects them malformed', () => {
  const items = fixture('items') as {data:{items:Record<string,unknown>[]}};
  const totals = items.data.items[0]!.totals;
  items.data.items[0]!.effort = {by_activity:[{key:'rework',totals},{key:'unlabelled',totals}],labelled_usd_nanos:300,unlabelled_usd_nanos:100,rework_share_bp:3333,partial:false};
  items.data.items[0]!.baseline = {work_type:'bugfix',median_usd_nanos:3000,tasks:5};
  expect(isFinops(items)).toBe(true);
  (items.data.items[0]!.effort as Record<string,unknown>).rework_share_bp = 10001;
  expect(isFinops(items)).toBe(false);
  (items.data.items[0]!.effort as Record<string,unknown>).rework_share_bp = 3333;
  items.data.items[0]!.baseline = {work_type:'bugfix',median_usd_nanos:3000,tasks:'5'};
  expect(isFinops(items)).toBe(false);
 });
 it('sends labels only in stdin and distinguishes persistence conflicts', async () => {
  const run = vi.fn(async (_args: string[], _input: string|undefined, onLine: (s:string)=>void) => {
   onLine(JSON.stringify({schema_version:1,event:'error',code:'revision_conflict',message:'Reload current state.'}));
   return {code:1,stderr:''};
  });
  const {runCli} = checkedBridge({run});
  await expect(finopsRequest(runCli,'mutate',{title:'private title'})).rejects.toMatchObject({code:'revision_conflict'});
  expect(run.mock.calls[0]?.[0]).toEqual(['finops','mutate','--request-stdin']);
  expect(run.mock.calls[0]?.[1]).toBe('{"title":"private title"}');
 });
 it('explains old CLI without displaying arbitrary CLI output', async () => {
  const {runCli} = checkedBridge({run:async () => ({code:1,stderr:'unknown command "finops"'})});
  await expect(finopsRequest(runCli,'status')).rejects.toMatchObject({code:'upgrade_required'});
 });
});
describe('local calendar boundaries', () => {
 it('moves Today to the next local day at midnight', () => {
  const before = finopsRange('today', new Date(2026,10,16,23,59,59));
  const atMidnight = finopsRange('today', new Date(2026,10,17,0,0,0));
  const after = finopsRange('today', new Date(2026,10,17,0,5,0));
  expect(before.start).toBe(new Date(2026,10,16).toISOString());
  expect(before.end).toBe(new Date(2026,10,17).toISOString());
  expect(atMidnight.start).toBe(before.end);
  expect(atMidnight.end).toBe(new Date(2026,10,18).toISOString());
  expect(after).toEqual(atMidnight);
 });
 it('uses Monday and validates custom calendar dates', () => {
  const date=new Date(2026,10,15,18,0,0);
  const week=finopsRange('week',date);
  expect(new Date(week.start).getDay()).toBe(1);
  expect(new Date(week.start).getHours()).toBe(0);
  expect(() => finopsRange('custom',date,'2026-02-30','2026-03-01')).toThrow();
  expect(() => finopsRange('custom',date,'2026-03-02','2026-03-01')).toThrow();
 });
 it('uses adjacent local midnights across DST', () => {
  const now=new Date(2026,2,8,12);
  const result=finopsRange('today',now);
  const start=new Date(result.start),end=new Date(result.end);
  expect(start.getDate()).toBe(8);expect(end.getDate()).toBe(9);
  expect(start.getHours()).toBe(0);expect(end.getHours()).toBe(0);
  const hours=(end.getTime()-start.getTime())/3600000;
  expect(hours).toBe(24+(end.getTimezoneOffset()-start.getTimezoneOffset())/60);
 });
});
