import type { ReactNode } from "react";
import { cn } from "cn";
import { Table, TableBody, TableCell, TableHead, TableHeader, TableRow } from "@/components/ui/table";

/** A deliberately small Markdown subset for the agent's own text: headings, lists, pipe tables,
 *  paragraphs, bold, inline code and link text. Everything renders as text nodes; no HTML from the
 *  record is ever interpreted. */
function inline(text: string): ReactNode[] {
  const out: ReactNode[] = [];
  const re = /(\*\*[^*]+\*\*|`[^`]+`|\[[^\]]+\]\([^)]+\))/g;
  let last = 0;
  for (const m of text.matchAll(re)) {
    const at = m.index;
    if (at > last) out.push(text.slice(last, at));
    const t = m[0];
    if (t.startsWith("**")) out.push(<strong key={at} className="font-semibold">{inline(t.slice(2, -2))}</strong>);
    else if (t.startsWith("`")) out.push(<code key={at} className="rounded bg-muted px-1 py-0.5 font-mono text-xs">{t.slice(1, -1)}</code>);
    else out.push(<span key={at} className="text-primary underline underline-offset-2">{t.slice(1, t.indexOf("]"))}</span>);
    last = at + t.length;
  }
  if (last < text.length) out.push(text.slice(last));
  return out;
}

export function Prose({ text }: { text: string }) {
  const blocks: ReactNode[] = [];
  let list: { ordered: boolean; items: string[] } | null = null;
  let table: string[][] | null = null;
  const flush = () => {
    if (list) {
      const Tag = list.ordered ? "ol" : "ul";
      blocks.push(<Tag key={blocks.length} className={cn("flex flex-col gap-1 pl-5", list.ordered ? "list-decimal" : "list-disc")}>{list.items.map((i, k) => <li key={k}>{inline(i)}</li>)}</Tag>);
      list = null;
    }
    if (table) {
      const [head = [], ...body] = table;
      blocks.push(<div key={blocks.length} className="overflow-x-auto rounded-lg border"><Table className="text-left text-xs">
        <TableHeader className="bg-muted/60 [&_tr]:border-b-0"><TableRow className="hover:bg-transparent">{head.map((c, k) => <TableHead key={k} className="h-auto px-3 py-2 whitespace-normal">{inline(c)}</TableHead>)}</TableRow></TableHeader>
        <TableBody>{body.map((r, k) => <TableRow key={k} className="border-t border-b-0 hover:bg-transparent">{r.map((c, j) => <TableCell key={j} className="px-3 py-2 align-top whitespace-normal">{inline(c)}</TableCell>)}</TableRow>)}</TableBody>
      </Table></div>);
      table = null;
    }
  };
  for (const para of text.replace(/…$/, " …").split(/\n/)) {
    const line = para.trimEnd();
    if (/^\s*\|.*\|?\s*$/.test(line)) {
      if (list) flush();
      if (/^\s*\|[\s:|-]+\|?\s*$/.test(line)) continue;
      (table ??= []).push(line.trim().replace(/^\||\|$/g, "").split("|").map((c) => c.trim()));
      continue;
    }
    if (table) flush();
    const bullet = /^\s*[-*]\s+(.*)$/.exec(line);
    const numbered = /^\s*\d+\.\s+(.*)$/.exec(line);
    const listed = bullet ?? numbered;
    if (listed) {
      const ordered = !bullet;
      if (!list || list.ordered !== ordered) { flush(); list = { ordered, items: [] }; }
      list.items.push(listed[1] ?? "");
      continue;
    }
    flush();
    if (!line.trim()) continue;
    const h = /^#{1,6}\s+(.*)$/.exec(line);
    blocks.push(h ? <p key={blocks.length} className="font-semibold">{inline(h[1] ?? "")}</p> : <p key={blocks.length}>{inline(line)}</p>);
  }
  flush();
  return <div data-slot="agent-text" className="flex min-w-0 flex-col gap-2 text-sm leading-relaxed wrap-anywhere">{blocks}</div>;
}
