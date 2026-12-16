import { useEffect, useRef, type Dispatch, type ReactNode, type SetStateAction } from "react";
import { useDocument } from "../app-context";
import { isSessionList, type PageInfo, type SessionListEntry } from "../cli/types";
import { Pager } from "../ui/Pager";
import { PopUp, SearchField, type PopUpItem } from "../ui/controls";
import { Page } from "../ui/layout";
import { Card, EmptyState, ErrorNote, Loading, toolName } from "../ui/parts";
import { SessionRow } from "../ui/session-row";
import { Toolbar, Window } from "../ui/window";

export type SessionStateFilter = "all" | "needs-you" | "on-track" | "released";

/** Where the Sessions list stands; the window keeps it while a session is open, so Back returns to it. */
export interface SessionsListState {
  /** The search applied (the toolbar field reports it once typing pauses). */
  query: string;
  filter: SessionStateFilter;
  /** An agent's provider key, or "all". */
  agent: string;
  page: number;
  /** Page 1's snapshot time, which later CLI pages are read at; null until page 1 is read. */
  asOf: string | null;
  focusedSessionRef: string | null;
}

export const DEFAULT_SESSIONS_LIST_STATE: SessionsListState = {
  query: "",
  filter: "all",
  agent: "all",
  page: 1,
  asOf: null,
  focusedSessionRef: null,
};

const VIEWS: [SessionStateFilter, string][] = [
  ["all", "All"],
  ["needs-you", "Waiting on You"],
  ["on-track", "On Track"],
  ["released", "Released"],
];

/** The agent pop-up's items: every agent OpenBox protects, whether or not it has sessions yet. */
export const AGENT_ITEMS: PopUpItem[] = [{ value: "all", label: "All Agents" }, ...["claude-code", "codex", "muse"].map((value) => ({ value, label: toolName(value) }))];

/** The rows a page shows, as the CLI pages `session list`. */
const PAGE_SIZE = 10;

function emptyTitle(state: SessionsListState): string {
  if (state.query) return `No sessions match "${state.query}"`;
  if (state.filter === "needs-you") return "No sessions waiting on you";
  if (state.filter === "on-track") return "No sessions on track";
  if (state.filter === "released") return "No released sessions";
  return "No sessions";
}

/**
 * Every session on this Mac, newest first, one line each. The view and the search are applied by the
 * CLI, which pages the list ten at a time. The CLI cannot filter by agent, so with an agent chosen the
 * whole filtered list is read once (`--all`) and narrowed and paged here, ten at a time as well.
 */
export default function Sessions({
  state,
  onStateChange,
  onOpen,
  onBack,
  aside,
}: {
  state: SessionsListState;
  onStateChange: Dispatch<SetStateAction<SessionsListState>>;
  onBack?: () => void;
  onOpen: (sessionRef: string, sessionId: string, entry: SessionListEntry) => void;
  /** Shown above the list: the Live Now panel, which the window supplies. */
  aside?: ReactNode;
}) {
  const query = state.query.trim();
  const byAgent = state.agent !== "all";
  const base = ["session", "list", ...(byAgent ? ["--all"] : []), ...(state.filter === "all" ? [] : ["--state", state.filter]), ...(query ? ["--query-stdin"] : [])];
  let args: string[] | null = base;
  if (!byAgent && state.page > 1) args = state.asOf === null ? null : [...base, "--page", String(state.page), "--as-of", state.asOf];
  // Page 1 of the live list keeps itself current; a later CLI page is a fixed snapshot.
  const sessions = useDocument(args, isSessionList, query ? { query } : undefined, byAgent || state.page === 1 ? 5_000 : 0);
  const list = useRef<HTMLDivElement | null>(null);
  const restoreFocus = useRef(state.focusedSessionRef !== null);

  useEffect(() => {
    if (byAgent || !sessions.doc || sessions.doc.page.number !== 1) return;
    onStateChange((current) => current.page === 1 && current.asOf !== sessions.doc?.page.as_of ? { ...current, asOf: sessions.doc?.page.as_of ?? null } : current);
  }, [byAgent, sessions.doc, onStateChange]);

  const document = sessions.doc;
  let shown: SessionListEntry[] = [];
  let page: PageInfo | null = null;
  if (document && byAgent) {
    const mine = document.sessions.filter((entry) => entry.tool === state.agent);
    const pages = Math.max(1, Math.ceil(mine.length / PAGE_SIZE));
    const number = Math.min(state.page, pages);
    shown = mine.slice((number - 1) * PAGE_SIZE, number * PAGE_SIZE);
    page = { number, size: PAGE_SIZE, total: mine.length, pages, as_of: document.page.as_of };
  } else if (document) {
    shown = document.sessions;
    page = document.page;
  }

  // Back from a session returns keyboard focus to the row that opened it, once that row is shown.
  useEffect(() => {
    if (!restoreFocus.current || !list.current) return;
    const index = shown.findIndex((entry) => entry.session_ref === state.focusedSessionRef);
    const row = index < 0 ? null : list.current.querySelectorAll<HTMLElement>("[data-session-row]")[index];
    if (!row) return;
    row.focus();
    restoreFocus.current = false;
  });

  /** A new view, agent or search starts again at page 1. */
  const reset = (next: Partial<SessionsListState>) => onStateChange((current) => ({ ...current, ...next, page: 1, asOf: null, focusedSessionRef: null }));
  const goTo = (number: number) => onStateChange((current) => ({ ...current, page: number, focusedSessionRef: null }));
  const open = (entry: SessionListEntry) => {
    onStateChange((current) => ({ ...current, focusedSessionRef: entry.session_ref }));
    onOpen(entry.session_ref, entry.session_id, entry);
  };

  return (
    <Window
      toolbar={
        <Toolbar title="Sessions" onBack={onBack} page="sessions" views={{ label: "Show", tabs: VIEWS, current: state.filter, onChange: (filter) => reset({ filter }), tour: "sessions-views" }}>
          <PopUp label="Agent" tour="sessions-agent" value={state.agent} onChange={(agent) => reset({ agent })} items={AGENT_ITEMS} />
          <SearchField label="Search Sessions" tour="sessions-search" value={state.query} onChange={(next) => reset({ query: next })} />
        </Toolbar>
      }
    >
      <Page>
        {aside}
        <ErrorNote title="Couldn't load sessions" message={sessions.error} />
        {!document && !sessions.error && <Loading label="Loading sessions…" />}
        {document && page && (
          <Card>
            <div ref={list}>
              {shown.length === 0 && <EmptyState title={emptyTitle(state)} />}
              {shown.map((entry) => <SessionRow key={entry.session_ref} session={entry} tour="sessions-row" onOpen={() => open(entry)} />)}
            </div>
            {page.pages > 1 && (
              <div className="border-t px-6">
                <Pager page={page} onPage={goTo} summary={false} />
              </div>
            )}
          </Card>
        )}
      </Page>
    </Window>
  );
}
