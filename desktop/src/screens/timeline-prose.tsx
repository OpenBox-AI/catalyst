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

type ListItem = { text: string; /** The number to show, as the agent wrote it. */ number?: string; lists: List[] };
type List = { ordered: boolean; indent: number; items: ListItem[]; /** The number last written, before any counting on. */ written?: string };
/** How deep lists nest. Deeper points stay on the last level. */
const MAX_DEPTH = 6;
/** The largest number a list marker can show. */
const MAX_NUMBER = 2_147_483_647;

/** Spaces before a list marker; a tab is four. */
const indentOf = (space: string) => space.replaceAll("\t", "    ").length;

/** Adds one list line to the open lists, outermost first. A line indented further than the last one's
 *  marker is a point under it. False when it starts a list of its own. */
function addItem(open: List[], item: ListItem, ordered: boolean, indent: number): boolean {
  while (open.length > 1 && indent < open.at(-1)!.indent) open.pop();
  let list = open.at(-1);
  if (!list) return false;
  const under = list.items.at(-1);
  if (under && indent >= list.indent + 2 && open.length < MAX_DEPTH) {
    list = { ordered, indent, items: [] };
    under.lists.push(list);
    open.push(list);
  } else if (list.ordered !== ordered) {
    open.pop();
    const parent = open.at(-1)?.items.at(-1);
    if (!parent) return false;
    list = { ordered, indent, items: [] };
    parent.lists.push(list);
    open.push(list);
  }
  const last = list.items.at(-1);
  const written = item.number;
  // Markdown may number every step "1." and leave the counting to the reader's app.
  if (written && last?.number && written === list.written && Number(last.number) < MAX_NUMBER) item.number = String(Number(last.number) + 1);
  list.written = written;
  list.items.push(item);
  return true;
}

function ProseList({ list, nested = false }: { list: List; nested?: boolean }) {
  const Tag = list.ordered ? "ol" : "ul";
  const digits = Math.max(0, ...list.items.map((item) => (markerOf(item) === undefined ? 0 : item.number!.length)));
  return <Tag className={cn("flex flex-col gap-1 pl-5", list.ordered ? "list-decimal" : "list-disc", nested && "mt-1")}
    style={{
      // Room for a long number, which hangs to the left of its text.
      ...(digits > 2 && { paddingInlineStart: `${digits + 1.5}ch` }),
      // Points whose step is further up, past a code block or a paragraph, keep their depth.
      ...(!nested && list.indent >= 2 && { marginInlineStart: `${Math.min(MAX_DEPTH, Math.floor(list.indent / 2)) * 1.25}rem` }),
    }}>
    {list.items.map((item, k) => {
      const value = markerOf(item);
      return <li key={k} value={value} className={cn(item.number && value === undefined && "list-none")}>
        {item.number && value === undefined && `${item.number}. `}{inline(item.text)}
        {item.lists.map((child, j) => <ProseList key={j} list={child} nested />)}
      </li>;
    })}
  </Tag>;
}
/** The number for a list marker; undefined for one too large for it, which the text then carries. */
const markerOf = (item: ListItem) => (item.number && Number(item.number) <= MAX_NUMBER ? Number(item.number) : undefined);

export function Prose({ text }: { text: string }) {
  const blocks: ReactNode[] = [];
  let lists: List[] = [];
  let root: List | null = null;
  let table: string[][] | null = null;
  const flush = () => {
    if (root) blocks.push(<ProseList key={blocks.length} list={root} />);
    root = null;
    lists = [];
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
      if (root) flush();
      if (/^\s*\|[\s:|-]+\|?\s*$/.test(line)) continue;
      (table ??= []).push(line.trim().replace(/^\||\|$/g, "").split("|").map((c) => c.trim()));
      continue;
    }
    if (table) flush();
    const listed = /^(\s*)(?:[-*]|(\d+)\.)\s+(.*)$/.exec(line);
    if (listed) {
      const indent = indentOf(listed[1]!);
      const ordered = listed[2] !== undefined;
      const item: ListItem = { text: listed[3]!, number: listed[2], lists: [] };
      if (!addItem(lists, item, ordered, indent)) {
        flush();
        root = { ordered, indent, items: [item], written: item.number };
        lists = [root];
      }
      continue;
    }
    // A blank line between points doesn't end their list.
    if (!line.trim()) continue;
    flush();
    const h = /^#{1,6}\s+(.*)$/.exec(line);
    blocks.push(h ? <p key={blocks.length} className="font-semibold">{inline(h[1] ?? "")}</p> : <p key={blocks.length}>{inline(line)}</p>);
  }
  flush();
  return <div data-slot="agent-text" className="flex min-w-0 flex-col gap-2 text-sm leading-relaxed wrap-anywhere">{blocks}</div>;
}
