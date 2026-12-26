import { useMemo, useState } from "react";
import { useDocument } from "../../app-context";
import { isSessionList, type SessionListEntry } from "../../cli/types";
import type { SessionsListState } from "../Sessions";

interface Cursor {
  key: string;
  page: number;
  asOf?: string;
  previous: SessionListEntry[];
  ancestors: SessionListEntry[];
}

function firstPage(key: string): Cursor {
  return { key, page: 1, previous: [], ancestors: [] };
}

export function useWorkspaceSessions({ query: input, filter, agent, view }: SessionsListState) {
  const query = input.trim();
  const key = JSON.stringify([query, filter, agent, view]);
  const [cursor, setCursor] = useState(() => firstPage(key));
  // Like usePagedDocument, change subscriptions before rendering the new filters.
  const current = cursor.key === key ? cursor : firstPage(key);
  if (current !== cursor) setCursor(current);

  const args = ["session", "list"];
  if (view) {
    args.push("--workspace-view", view);
    if (agent !== "all") args.push("--workspace-agent", agent);
  }
  if (filter !== "all") args.push("--state", filter);
  if (query) args.push("--query-stdin");
  if (current.asOf) args.push("--page", String(current.page), "--as-of", current.asOf);
  const { doc, error, loading, reload } = useDocument(args, isSessionList, query ? { query } : undefined, current.page === 1 ? 5_000 : 0);
  const mismatch = doc && (doc.workspace_view !== view || doc.page.number !== current.page || !doc.page.as_of || (current.asOf && doc.page.as_of !== current.asOf));
  // A different snapshot cannot safely extend the accumulated rows or their parents.
  if (view && current.page > 1 && mismatch) setCursor(firstPage(key));
  const result = mismatch ? null : doc;
  // as_of anchors status calculations. A session updated in place can still move across pages.
  const loaded = useMemo(() => {
    if (!result) return current.previous;
    const unique = new Map<string, SessionListEntry>();
    if (current.page > 1) for (const row of current.previous) unique.set(row.session_ref, row);
    for (const row of result.sessions) unique.set(row.session_ref, row);
    return Array.from(unique.values());
  }, [current, result]);
  const ancestors = useMemo(() => {
    const context = new Map(current.ancestors.map(row => [row.session_ref, row]));
    for (const row of result?.ancestors ?? []) context.set(row.session_ref, row);
    for (const row of loaded) context.delete(row.session_ref);
    return Array.from(context.values());
  }, [current, result, loaded]);
  const rows = useMemo(() => {
    const combined = loaded.concat(ancestors);
    return agent === "all" ? combined : combined.filter(row => row.tool === agent);
  }, [loaded, ancestors, agent]);
  const hasMore = result ? result.page.number < result.page.pages : current.page > 1;
  const partial = hasMore || (result ? loaded.length !== result.page.total : loaded.length > 0);

  function loadMore() {
    if (loading || !hasMore) return;
    if (!result) return reload();
    setCursor({ key, page: current.page + 1, asOf: result.page.as_of, previous: loaded, ancestors });
  }

  function refresh() {
    if (current.page === 1 || (error && !view && !mismatch)) reload();
    else setCursor(view || mismatch ? firstPage(key) : { ...firstPage(key), previous: loaded, ancestors });
  }

  return { rows, ancestors, loading, error: error ?? (mismatch ? "The list of chats changed. Try again." : null), hasMore, loadMore, refresh, partial };
}

function groupPath(entry: SessionListEntry) {
  const root = entry.project_group_root;
  return !entry.archived && !entry.backup_id && typeof root === "string" && root.trim() ? root : entry.project_root;
}

function rootOf(entry: SessionListEntry) {
  const path = groupPath(entry);
  if (typeof path !== "string" || !path.trim()) return "";
  const windows = /^[a-z]:[\\/]/i.test(path) || path.startsWith("\\\\");
  const root = (windows ? path.replaceAll("\\", "/") : path).replace(/\/+$/, "");
  return /^[a-z]:$/i.test(root) && windows ? root + "/" : root || "/";
}

export function projectKey(entry: SessionListEntry): string {
  const archive = entry.archived || entry.backup_id ? entry.backup_id || entry.session_ref : null;
  const root = rootOf(entry);
  return JSON.stringify([archive, root, root ? null : entry.session_ref]);
}

interface Project {
  key: string;
  label: string;
  rows: SessionListEntry[];
}

export function groupProjects(rows: SessionListEntry[]): Project[] {
  const groups = new Map<string, Project>();
  const labels = new Set<string>();
  const duplicates = new Set<string>();
  for (const entry of rows) {
    const key = projectKey(entry);
    const group = groups.get(key);
    if (group) {
      group.rows.push(entry);
      continue;
    }
    const root = rootOf(entry);
    const name = root.split("/").at(-1) || root || "Unknown project";
    const label = entry.archived || entry.backup_id ? name + " (archived)" : name;
    if (labels.has(label)) duplicates.add(label);
    labels.add(label);
    groups.set(key, { key, label, rows: [entry] });
  }
  for (const group of groups.values()) {
    if (!duplicates.has(group.label)) continue;
    const entry = group.rows[0]!;
    const path = rootOf(entry) ? groupPath(entry) : "Unknown project · " + entry.session_id;
    group.label = entry.archived || entry.backup_id ? path + " (archived · " + (entry.backup_id || entry.session_ref) + ")" : path;
  }
  return Array.from(groups.values());
}
