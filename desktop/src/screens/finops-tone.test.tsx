// @vitest-environment jsdom
import { afterEach, expect, it } from 'vitest';
import { cleanup, render } from '@testing-library/react';
import { DiffLines, LINES_ADDED, LINES_REMOVED, comparedTone, costBand } from './finops-tone';

afterEach(cleanup);

it('bands a cost ratio: at most typical, up to twice typical, more than twice', () => {
 expect(costBand(0)).toBe('within');
 expect(costBand(0.4)).toBe('within');
 expect(costBand(1)).toBe('within');
 expect(costBand(1.1)).toBe('above');
 expect(costBand(2)).toBe('above');
 expect(costBand(2.1)).toBe('far-above');
 expect(costBand(7.6)).toBe('far-above');
});

it('colours a comparison from the ratio it shows: success, the text colour, warning, never error', () => {
 expect(comparedTone({ ratio: '1×' })).toBe('text-badge-success-fg');
 // A partial figure is a floor on the cost: it may read as far above typical, never as within it.
 expect(comparedTone({ ratio: '0.6× · priced so far' })).toBe('');
 expect(comparedTone({ ratio: '1.1×' })).toBe('');
 expect(comparedTone({ ratio: '2×' })).toBe('');
 expect(comparedTone({ ratio: '2.1×' })).toBe('text-badge-warning-fg');
 expect(comparedTone({ ratio: '7.6× (partial)' })).toBe('text-badge-warning-fg');
 expect(comparedTone(undefined)).toBe('');
 expect(comparedTone({ ratio: '' })).toBe('');
});

it('colours each line count and keeps the text exactly as written', () => {
 const { container } = render(<p><DiffLines text="2 commits · +7,727 −474 lines"/></p>);
 const p = container.querySelector('p')!;
 expect(p.textContent).toBe('2 commits · +7,727 −474 lines');
 expect([...p.querySelectorAll('span')].map(s => [s.textContent, s.className])).toEqual([['+7,727', LINES_ADDED], ['−474', LINES_REMOVED]]);
});

it('leaves a figure with no line counts as plain text', () => {
 const { container } = render(<p><DiffLines text="No commits"/></p>);
 expect(container.querySelector('p')!.innerHTML).toBe('No commits');
});
