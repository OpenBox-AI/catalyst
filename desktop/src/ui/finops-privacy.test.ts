// @vitest-environment jsdom
import { expect, it, vi } from 'vitest';
import { toPng } from 'html-to-image';
import { captureApp } from './images';
vi.mock('html-to-image',()=>({toPng:vi.fn(async()=> 'data:image/png;base64,test'),toJpeg:vi.fn()}));
it('excludes FinOps records and receipt titles from feedback screenshots',async()=>{
 document.body.innerHTML='<div data-capture-root><header>OpenBox</header><div data-finops-private="true"><h2>private work name</h2><p>USD 42</p></div></div>';
 await captureApp();
 const options=vi.mocked(toPng).mock.calls[0]?.[1];
 expect(options?.filter?.(document.querySelector('[data-finops-private]')!)).toBe(false);
 expect(options?.filter?.(document.querySelector('header')!)).toBe(true);
 document.body.innerHTML='';
});
