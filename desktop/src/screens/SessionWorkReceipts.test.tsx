// @vitest-environment jsdom
import { afterEach, expect, it, vi } from 'vitest';
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { readFileSync } from 'node:fs';
import SessionWorkReceipts from './SessionWorkReceipts';
import { createBridge } from '../cli/bridge';
import { checkedBridge } from '../testing/allow-list';
import { macosStrings } from '../platform/macos/strings';
const fixtures = Object.fromEntries(['status','items','receipt','outcome'].map(k => [k, JSON.parse(readFileSync(`src/cli/testdata/finops-${k}.json`, 'utf8'))]));
let services: ReturnType<typeof createBridge>;
vi.mock('../app-context', () => ({ useApp: () => ({ ...services, platform: { strings: macosStrings } }) }));
afterEach(cleanup);
const ref = `sref1_${'a'.repeat(64)}`;
function setup(empty = false) {
 const calls: { kind: string; input: Record<string, unknown> }[] = [];
 const docs: Record<string, any> = structuredClone(fixtures);
 docs.receipt.data.units = []; docs.receipt.data.total = 0; delete docs.receipt.data.item;
 docs.receipt.data.summary.coding = { ...docs.receipt.data.summary.coding, priced_units: 1, unpriced_units: 0, estimated_usd_nanos: 2_500_000_000, tokens: { ...docs.receipt.data.summary.coding.tokens, total: 1234 } };
 docs.items.data.project = 'test-project';
 docs.mutate = { schema_version: 1, finops_version: 1, kind: 'mutate', data: { epoch: 1, revision: 2, work_item_id: 'w', duplicate: false } };
 if (empty) { docs.items.data.items = []; docs.items.data.total = 0; }
 services = checkedBridge({ run: async (args,input,line) => {
  const kind = args[1]!; calls.push({kind,input:JSON.parse(input ?? '{}')});
  line(JSON.stringify(docs[kind])); return {code:0,stderr:''};
 }});
 const timeline = vi.fn();
 render(<SessionWorkReceipts sessionRef={ref} onOpenTimeline={timeline}/>);
 return {calls,timeline};
}
const metric = (label: string) => screen.getAllByText(label).find(el => el.nextElementSibling?.tagName === 'B')!.nextElementSibling!.textContent;

it('shows the session’s cost, tokens and tasks, then its tasks in the shared table', async () => {
 const {calls} = setup();
 await screen.findByText('Invoice export');
 expect(metric('Estimated cost')).toBe('$2.50');
 expect(metric('Tokens')).toBe('1,234');
 expect(metric('Tasks')).toBe('1');
 const table = screen.getByRole('table');
 expect(within(table).getAllByRole('columnheader').map(h => h.textContent)).toEqual(['Task', 'Session Cost', 'Commits', 'vs. Typical', 'Actions']);
 expect(screen.getByText('What is recorded')).toBeTruthy();
 expect(screen.queryByText('Today')).toBeNull();
 for (const call of calls.filter(c => c.kind === 'receipt' || c.kind === 'items')) {
  expect(call.input.session_ref).toBe(ref);
  expect(call.input).not.toHaveProperty('start'); expect(call.input).not.toHaveProperty('session_id');
  expect(call.input).not.toHaveProperty('end');
 }
});

it('has no subtitle, caption or refresh button', async () => {
 setup();
 await screen.findByText('Invoice export');
 expect(screen.queryByText('Grouped automatically from your prompts.')).toBeNull();
 expect(screen.queryByRole('button', { name: /Refresh/ })).toBeNull();
 expect(screen.queryByText(/each task in this session/)).toBeNull();
});

it('shows an empty session with nothing to fill in', async () => {
 const {calls} = setup(true);
 await screen.findByText('No tasks yet');
 expect(screen.queryByText('Name or link work')).toBeNull();
 expect(screen.queryByRole('checkbox')).toBeNull();
 expect(calls.some(c=>c.kind==='mutate' || c.kind==='settings')).toBe(false);
});

it('opens a task’s receipt from its row, with the session’s timeline a click away, and comes back to a fresh list', async () => {
 const {calls,timeline} = setup();
 fireEvent.click((await screen.findByText('Invoice export')).closest('tr')!);
 fireEvent.click(await screen.findByRole('button', { name: 'Open Timeline' }));
 expect(timeline).toHaveBeenCalled();
 fireEvent.click(screen.getByRole('button', { name: 'Tasks' }));
 await screen.findByText('Invoice export');
 await waitFor(() => expect(calls.filter(c => c.kind === 'items' && !c.input.work_item_id).length).toBe(2));
});

it('changes a task’s status from its row and reads the session again', async () => {
 const {calls} = setup();
 await screen.findByText('Invoice export');
 fireEvent.pointerDown(screen.getByRole('button', { name: 'Task Actions' }), { button: 0, pointerType: 'mouse' });
 fireEvent.click(within(await screen.findByRole('menu')).getByRole('menuitem', { name: 'Mark Completed' }));
 await waitFor(() => expect(calls.find(c => c.kind === 'mutate')?.input).toMatchObject({ status: 'completed' }));
 await waitFor(() => expect(calls.filter(c => c.kind === 'items' && !c.input.work_item_id).length).toBe(2));
});
