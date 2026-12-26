import type { SessionListEntry } from "../../cli/types";
import type { SessionsListState } from "../Sessions";
import { groupProjects } from "./useWorkspaceSessions";

export interface SessionItem {
  row: SessionListEntry;
  depth: number;
  children: number;
  expanded: boolean;
  required: boolean;
}

function sameHistory(parent: SessionListEntry, child: SessionListEntry) {
  if (parent.tool !== child.tool) return false;
  if (parent.archived || child.archived || parent.backup_id || child.backup_id)
    return !!parent.backup_id && parent.backup_id === child.backup_id;
  return true;
}

// A page can arrive before its parent. Rebuild links from loaded refs only,
// keeping every member of a malformed cycle independently reachable.
function parentLinks(rows: SessionListEntry[]) {
  const byRef = new Map(rows.map(row => [row.session_ref, row]));
  const parents = new Map<SessionListEntry, SessionListEntry>();
  for (const row of rows) {
    const parent = row.origin === "subagent" && row.parent_session_ref && byRef.get(row.parent_session_ref);
    if (parent && sameHistory(parent, row)) parents.set(row, parent);
  }
  const checked = new Set<SessionListEntry>();
  for (const row of rows) {
    const path = new Set<SessionListEntry>();
    let node: SessionListEntry | undefined = row;
    while (node && !checked.has(node)) {
      checked.add(node);
      path.add(node);
      node = parents.get(node);
    }
    while (node && path.has(node)) {
      const next = parents.get(node);
      parents.delete(node);
      node = next;
    }
  }
  return parents;
}

export function sessionTree(loaded: SessionListEntry[], state: SessionsListState, selected?: string, ancestors: SessionListEntry[] = []) {
  const context = new Set(ancestors.map(row => row.session_ref));
  // A projected response already includes exactly the eligible rows and parent context.
  const rows = state.view ? loaded : loaded.filter(row => row.origin !== "background" || state.showBackground ||
    row.pending_question || row.session_ref === selected);
  const parents = parentLinks(rows);
  const children = new Map<SessionListEntry, SessionListEntry[]>();
  const required = new Set<SessionListEntry>();
  const expanded = new Set(state.expandedSessions);
  const filtering = !!state.query.trim() || state.filter !== "all";
  for (const row of rows) {
    const parent = parents.get(row);
    if (!parent) continue;
    const siblings = children.get(parent) ?? [];
    siblings.push(row);
    children.set(parent, siblings);
    if (filtering || row.pending_question || row.session_ref === selected) {
      for (let p: SessionListEntry | undefined = parent; p && !required.has(p); p = parents.get(p)) required.add(p);
    }
  }

  const projectByRef = new Map<string, string>();
  const projects = groupProjects(rows.filter(row => !parents.has(row))).map(project => {
    const items: SessionItem[] = [];
    let total = 0, waiting = 0;
    // Sessions that need a look come first; otherwise the order stays latest first.
    const roots = [...project.rows.filter(row => row.pending_question), ...project.rows.filter(row => !row.pending_question)];
    const stack = roots.map(row => ({ row, depth: 0, visible: true })).reverse();
    while (stack.length) {
      const { row, depth, visible } = stack.pop()!;
      projectByRef.set(row.session_ref, project.key);
      if (!context.has(row.session_ref)) {
        total++;
        if (row.pending_question) waiting++;
      }
      const nested = children.get(row) ?? [];
      const open = required.has(row) || expanded.has(row.session_ref);
      if (visible) items.push({ row, depth, children: nested.length, expanded: open, required: required.has(row) });
      for (let i = nested.length - 1; i >= 0; i--)
        stack.push({ row: nested[i]!, depth: depth + 1, visible: visible && open });
    }
    return { ...project, items, total, waiting };
  });
  return { projects, projectByRef, rows };
}
