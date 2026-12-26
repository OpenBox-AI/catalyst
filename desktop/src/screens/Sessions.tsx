import { useEffect, useRef, useState, useSyncExternalStore, type Dispatch, type ReactNode, type SetStateAction } from "react";
import { Icon } from "../ui/icons";
import { sessionTree, type SessionItem } from "./workspace/session-tree";
import { Switch } from "@/components/ui/switch";
import { Button } from "@/components/ui/button";
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from "@/components/ui/dropdown-menu";
import { Sheet, SheetContent, SheetTitle } from "@/components/ui/sheet";
import Governance, { GOVERNANCE_TABS, matchesRun, type GovernanceTab } from "./workspace/Governance";
import SessionDecisions from "./workspace/SessionDecisions";
import { NewChatView, StartView } from "./workspace/NewSession";
import { hasStartRequest } from "./workspace/start-request";
import ConversationView, { conversationTitle, folderName } from "./workspace/Conversation";
import type { Conversation } from "./workspace/store";
import LiveNow, { liveCount } from "./LiveNow";
import { useApp, useDocument } from "../app-context";
import { isSession, isSessionPeers, WORKSPACE_VIEWS, type PeerSession, type SessionListEntry, type WorkspaceView } from "../cli/types";
import { PopUp, SearchField, SegmentedControl, type PopUpItem } from "../ui/controls";
import { Badge, ErrorNote, Loading, toolName, when, type Tone } from "../ui/parts";
import { firstLine } from "../ui/sections";
import { Toolbar, Window, useShell, type SessionTab } from "../ui/window";
import ChatListPane from "./workspace/ChatListPane";
import RecordedHistory from "./workspace/RecordedHistory";
import { groupProjects, projectKey, useWorkspaceSessions } from "./workspace/useWorkspaceSessions";

export type SessionStateFilter = "all" | "needs-you" | "on-track" | "released";

/** Where the Workspace list stands; the window keeps it while a session is open, so Back returns to it. */
export interface SessionsListState {
  /** The search applied (the toolbar field reports it once typing pauses). */
  query: string;
  filter: SessionStateFilter;
  /** An agent's provider key, or "all". */
  agent: string;
  /** Omitted until every supported integration qualifies for Chats by default. */
  view?: WorkspaceView;
  favorites?: string[];
  project?: string;
  currentRun?: string;
  inspectorOpen?: boolean;
  chatListCollapsed?: boolean;
  chatListFraction?: number;
  /** The governance panel's view. */
  governanceTab?: GovernanceTab;
  showBackground?: boolean;
  expandedSessions?: string[];
  folded?: string[];
  focusedSessionRef: string | null;
}

export const DEFAULT_SESSIONS_LIST_STATE: SessionsListState = {
  query: "",
  filter: "all",
  agent: "all",
  focusedSessionRef: null,
};

const VIEW_LABELS: Record<WorkspaceView, string> = {
  chats: "Chats", unconfirmed: "Unconfirmed", background: "Background", all: "All activity",
};
const ACTIVITY_ITEMS = [
  { value: "legacy", label: "Legacy list" },
  ...WORKSPACE_VIEWS.map(value => ({ value, label: VIEW_LABELS[value] })),
];

const VIEWS: { value: SessionStateFilter; label: string }[] = [
  { value: "all", label: "All" },
  { value: "needs-you", label: "Waiting" },
  { value: "on-track", label: "On track" },
  { value: "released", label: "Done" },
];

/** The agent pop-up's items: every agent OpenBox protects, whether or not it has sessions yet. */
export const AGENT_ITEMS: PopUpItem[] = [{ value: "all", label: "All agents" }, ...["claude-code", "codex", "muse"].map((value) => ({ value, label: toolName(value) }))];

/** A session's state in the Workspace's words. */
export function workspaceStatus(row: SessionListEntry): { label: string; tone: Tone } {
  if (row.pending_question) return { label: "Waiting for you", tone: "brand" };
  if (row.drifted) return { label: "Off goal", tone: "warn" };
  if (row.goal.status === "released" || row.goal.status === "complete") return { label: "Done", tone: "gray" };
  return { label: "On track", tone: "ok" };
}

function toggled(items: string[], key: string) {
  return items.includes(key) ? items.filter(item => item !== key) : [...items, key];
}

const originLabel = (row: SessionListEntry) => row.origin === "background" ? "Background · " : row.origin === "subagent" ? "Subagent · " : row.origin === "unknown" ? "Unconfirmed · " : "";
/** A recorded chat's title: its goal's first line, or "Goal not read yet". A chat open here is titled
 *  from its own first message instead (conversationTitle). */
const titleOf = (row: SessionListEntry) => firstLine(row.goal.text) || "Goal not read yet";
const ROW = "block h-auto min-w-0 flex-1 cursor-pointer rounded-lg py-1.5 pr-2 text-left font-normal hover:bg-sidebar-accent focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-ring aria-[current=page]:bg-secondary aria-[current=page]:font-semibold";

export default function Sessions({ state, onStateChange, selected, onOpen, onBack, aside }: {
  state: SessionsListState;
  onStateChange: Dispatch<SetStateAction<SessionsListState>>;
  selected?: SessionListEntry;
  onOpen: (ref: string, id: string, entry: SessionListEntry) => void;
  onBack?: () => void;
  /** Where the window offers Live now; the Workspace draws the view itself. */
  aside?: ReactNode;
}) {
  const shell = useShell();
  const { workspace, documents } = useApp();
  const runs = useSyncExternalStore(workspace.subscribe, workspace.snapshot);
  const conversation = !selected && runs.find(r => r.run === state.currentRun);
  const [creating, setCreating] = useState(false);
  const [newChatPath, setNewChatPath] = useState<string>();
  const [newChatAgent, setNewChatAgent] = useState<string>();
  const list = useWorkspaceSessions(state);
  const peers = useDocument(aside ? ["session", "peers"] : null, isSessionPeers, undefined, 5_000);
  const running = liveCount(peers.doc);
  const selectedRef = selected?.session_ref ?? (conversation ? conversation.sessionRef : undefined);
  const tree = sessionTree(list.rows, state, selectedRef, list.ancestors);
  const hidden = list.rows.length - tree.rows.length;
  const { projects } = tree;
  const owningProject = (row: SessionListEntry) => tree.projectByRef.get(row.session_ref) ?? projectKey(row);
  const project = selected ? owningProject(selected) : state.project;
  const current = projects.find(p => p.key === project);
  const [browse, setBrowse] = useState(false);
  const [live, setLive] = useState(false);
  // The start card is for starting: arriving from an Open button elsewhere, or a Workspace with no chat
  // yet. Once a chat starts it gives way to the usual Workspace, and Back never brings it back.
  const [starting, setStarting] = useState(hasStartRequest);
  // Open {agent} elsewhere in the app lands on the start view, not on the conversation or project
  // the Workspace last showed, so the agent and first prompt it asked for are what you see.
  useEffect(() => {
    if (hasStartRequest()) onStateChange((s) => ({ ...s, project: undefined, currentRun: undefined }));
  }, []); // eslint-disable-line react-hooks/exhaustive-deps
  useEffect(() => { if (selected) setLive(false); }, [selected]);
  const [revision, setRevision] = useState(0);
  const inspect = !!state.inspectorOpen;
  const tab = state.governanceTab ?? "goal";
  function closeInspector() {
    onStateChange(prev => ({ ...prev, inspectorOpen: false }));
    window.requestAnimationFrame(() => trigger.current?.focus());
  }
  const [wide, setWide] = useState(() => window.matchMedia("(min-width: 1200px)").matches);
  const explorer = useRef<HTMLElement>(null);
  const trigger = useRef<HTMLButtonElement>(null);
  const favorites = state.favorites ?? [];
  const folded = state.folded ?? [];
  const ref = selected?.session_ref;
  const active = selected && (list.rows.find(row => row.session_ref === ref) ?? selected);
  const providerId = conversation && conversation.providerSessionId;
  const detail = useDocument(ref ? ["session", "show", "--session-ref", ref] :
    providerId ? ["session", "show", "--session", providerId] : null, isSession, undefined, providerId ? 3000 : 0);
  // A failed read may retain the previous cache entry. Never present it as
  // current evidence after deletion or a failed lookup.
  const doc = !detail.error && detail.doc && (conversation ? matchesRun(conversation, detail.doc) : detail.doc.session_ref === ref) ? detail.doc : null;
  const owner = conversation ? conversation.run : ref;
  useEffect(() => {
    if (conversation && doc && providerId && !conversation.sessionRef)
      workspace.bind(conversation.run, conversation.generation, providerId, doc.session_ref);
  }, [conversation, doc, providerId, workspace]);
  const disabled = !!active?.archived || !!active?.backup_id || !!(conversation && (conversation.disconnected || conversation.refreshingFailed || conversation.uncertainTurn));
  const pendingIds = providerId && doc && JSON.stringify(doc.questions?.map(q => q.id) ?? []);
  useEffect(() => {
    // The sidebar keeps Attention subscribed across views. Refresh on identity
    // changes so switching to Decisions cannot reuse the previous waiting list.
    if (providerId && pendingIds) documents.reloadArgs(["attention"]);
  }, [providerId, pendingIds, documents]);
  const turn = conversation && conversation.turn;
  const inspectorVisible = inspect && !!owner;
  useEffect(() => {
    if (!providerId) return;
    detail.reload();
    setRevision(value => value + 1);
  }, [providerId, turn, detail.reload]);
  useEffect(() => { if (inspectorVisible && ref) detail.reload(); }, [inspectorVisible, ref, detail.reload]);
  const favoriteRef = active?.session_ref ?? doc?.session_ref;
  const favorite = !!favoriteRef && favorites.includes(favoriteRef);
  /** Opens the session's full page on a view (the whole timeline, the full work receipts). */
  const openPage = (view: SessionTab) => {
    if (active) shell.openSession(active.session_ref, view, active);
    else if (doc) shell.openSession(doc.session_ref, view);
  };
  const showGovernance = (view: GovernanceTab) => onStateChange(prev => ({ ...prev, inspectorOpen: true, governanceTab: view }));
  const refresh = () => { detail.reload(); list.refresh(); setRevision(value => value + 1); };
  const restore = useRef(!selected && !!state.focusedSessionRef);
  useEffect(() => {
    const media = window.matchMedia("(min-width: 1200px)");
    const update = () => setWide(media.matches);
    media.addEventListener("change", update);
    return () => media.removeEventListener("change", update);
  }, []);
  useEffect(() => {
    if (!restore.current || !explorer.current) return;
    const row = Array.from(explorer.current.querySelectorAll<HTMLElement>("[data-session-row]"))
      .find(node => node.dataset.sessionRow === state.focusedSessionRef);
    if (row) { row.focus(); restore.current = false; }
  }, [list.rows, state.focusedSessionRef, ref]);
  useEffect(() => {
    if (!inspect || !wide || !owner) return;
    const escape = (e: KeyboardEvent) => {
      if (e.key !== "Escape" || e.defaultPrevented || document.querySelector('[role="menu"],[role="dialog"],[role="listbox"]')) return;
      closeInspector();
    };
    window.addEventListener("keydown", escape);
    return () => window.removeEventListener("keydown", escape);
  }, [inspect, wide, owner]);
  const reset = (change: Partial<SessionsListState>) => {
    onStateChange(prev => ({ ...prev, ...change, focusedSessionRef: null }));
    explorer.current?.querySelector("[data-project-list]")?.scrollTo?.(0, 0);
  };
  /** New chat: an empty chat in this window, in the project shown or last used. */
  function create(on: boolean) {
    if (on) {
      setNewChatPath(conversation ? conversation.folder.path : active?.project_root ?? current?.rows[0]?.project_root);
      setNewChatAgent(conversation ? conversation.provider : active?.tool ?? runs.at(-1)?.provider);
    }
    setCreating(on);
  }
  function overview(project?: string, showLive = false) {
    setCreating(false);
    setBrowse(false);
    setStarting(false);
    setLive(showLive);
    restore.current = !!active && !showLive && project === owningProject(active);
    onStateChange(prev => ({ ...prev, currentRun: undefined, project }));
    if (selected) onBack?.();
  }
  function open(row: SessionListEntry) {
    const matches = runs.filter(run => !run.disconnected && matchesRun(run, row));
    if (matches.length === 1) return viewRun(matches[0]!.run, owningProject(row));

    setCreating(false);
    setBrowse(false);
    setLive(false);
    setStarting(false);
    onStateChange(prev => ({ ...prev, currentRun: undefined, project: owningProject(row), focusedSessionRef: row.session_ref }));
    onOpen(row.session_ref, row.session_id, row);
  }
  function openPeer(peer: PeerSession) {
    const row = list.rows.find(r => peer.session_ref ? r.session_ref === peer.session_ref : r.session_id === peer.session_id && r.tool === peer.provider);
    if (row) open(row);
    else if (peer.session_ref) shell.openSession(peer.session_ref);
  }

  function viewRun(run: string, project?: string) {
    create(false);
    setStarting(false);
    setBrowse(false);
    setLive(false);
    onStateChange(prev => ({ ...prev, currentRun: run, project: project ?? prev.project, focusedSessionRef: null }));
    if (selected) onBack?.();
  }
  function sessionItem(item: SessionItem, content: ReactNode) {
    const { row, depth, children, expanded, required } = item;
    const label = (expanded ? "Collapse" : "Expand") + " subagents for " + titleOf(row);
    return <div key={row.session_ref} style={{ marginInlineStart: Math.min(depth, 4) * 12 }} className="flex min-w-0 items-center">
      {!!children && <Button variant="ghost" size="icon-sm" aria-expanded={expanded} disabled={required} aria-label={label} title={label}
        onClick={() => onStateChange(prev => ({ ...prev, expandedSessions: toggled(prev.expandedSessions ?? [], row.session_ref) }))}>
        <Icon name={expanded ? "down" : "next"} />
      </Button>}
      {content}
    </div>;
  }
  const filtered = !!state.query.trim() || state.filter !== "all" || state.agent !== "all";
  // A chat started here shows in its project as soon as it starts, before Catalyst lists its record;
  // once the record is listed, that row is the chat.
  const drawn = projects.flatMap(p => p.items.map(item => item.row));
  const recent = state.view ? projects.flatMap(p => p.rows)
    : tree.rows.filter(row => !row.archived && row.origin !== "subagent" && row.origin !== "background");
  // A live conversation started in this window is already confirmed, even
  // before its first completed turn has produced a persistent list entry.
  const unlisted = runs.filter(run => {
    if (state.view) {
      if (state.view !== "chats" && state.view !== "all") return false;
      if (state.agent !== "all" && state.agent !== run.provider) return false;
      if (state.filter !== "all" && !(state.filter === "needs-you" && run.pending)) return false;
      if (state.query.trim() || run.disconnected || !run.messages.length && !run.pending) return false;
      return !tree.rows.some(row => matchesRun(run, row));
    }
    return run.disconnected || !drawn.some(row => matchesRun(run, row));
  });
  const inProject = (p: (typeof projects)[number], run: (typeof runs)[number]) => p.rows.some(row => row.project_root === run.folder.path);
  const runsIn = (p: (typeof projects)[number]) => unlisted.filter(run => inProject(p, run));
  const folderRuns = [...unlisted.filter(run => !projects.some(p => inProject(p, run)))
    .reduce((groups, run) => groups.set(run.folder.path, [...groups.get(run.folder.path) ?? [], run]), new Map<string, typeof runs>())];
  const runRow = (run: (typeof runs)[number]) => <Button key={run.run} variant="ghost" type="button" className={ROW + " w-full pl-2"}
    aria-current={!creating && conversation && conversation.run === run.run ? "page" : undefined} onClick={() => viewRun(run.run)}>
    <span data-user-content="" className="block truncate text-sm">{conversationTitle(run)}</span>
    <span className="block truncate text-xs font-normal text-muted-foreground">{toolName(run.provider)}{run.pending || (conversation && conversation.run === run.run && doc?.questions?.length) ? <> · <span className="font-semibold text-primary">Waiting for you</span></> : run.turn ? " · Working" : run.disconnected ? " · Disconnected" : ""}</span>
  </Button>;
  const navigation = <nav ref={explorer} aria-label="Projects" className="flex h-full min-h-0 flex-col gap-3.5 bg-sidebar px-2.5 pt-3 text-sidebar-foreground">
    <div className="flex flex-col gap-2">
      <Button variant="outline" className="justify-start forced-colors:border" onClick={() => { setBrowse(false); create(true); }}><Icon name="plus" />New chat</Button>
      <SearchField label="Search chats" className="w-full" value={state.query} tour="sessions-search" onChange={query => reset({ query })} />
      <div className="flex flex-wrap gap-1.5">
        <PopUp label="Workspace view" className="flex-[1_1_8rem] px-2" items={ACTIVITY_ITEMS} value={state.view ?? "legacy"}
          onChange={value => reset({ view: WORKSPACE_VIEWS.find(view => view === value) })} />
        <PopUp label="Filter by agent" className="flex-[1_1_7rem] px-2" items={AGENT_ITEMS} value={state.agent} onChange={agent => reset({ agent })} />
      </div>
      <SegmentedControl label="Chat status" tour="sessions-views" wide value={state.filter} options={VIEWS} onChange={filter => reset({ filter })} />
    </div>
    {aside && (running > 0 || live) && <Button variant="ghost" aria-current={live && !active && !conversation ? "page" : undefined}
      className="justify-start px-2 font-semibold text-secondary-foreground aria-[current=page]:bg-secondary" onClick={() => overview(state.project, true)}>
      <Icon name="live" />Live now<span className="ml-auto text-xs font-medium text-muted-foreground">{running} running</span>
    </Button>}
    <div data-project-list="" className="flex min-h-0 flex-1 flex-col gap-1 overflow-y-auto pb-5">
      {(!!projects.length || !!folderRuns.length) && <h3 className="px-2 text-xs font-semibold text-muted-foreground">Projects</h3>}
      {folderRuns.map(([folder, group]) => <div className="flex flex-col gap-px" key={folder}>
        <span data-user-content="" className="truncate px-2 py-1 text-sm font-semibold text-secondary-foreground" title={folder}>{folderName(group[0]!)}</span>
        <div className="ml-3 flex flex-col gap-px border-l pl-1.5">{group.map(runRow)}</div>
      </div>)}
      {projects.map(p => {
        const reveal = !!state.query.trim() || (!!selectedRef && tree.projectByRef.get(selectedRef) === p.key);
        const expanded = reveal || !folded.includes(p.key);
        return <div className="flex flex-col gap-px" key={p.key}>
          <div className="flex items-center gap-0.5">
            <Button variant="ghost" size="icon-sm" disabled={reveal} aria-expanded={expanded} aria-label={(expanded ? "Collapse " : "Expand ") + p.label}
              onClick={() => onStateChange(prev => ({ ...prev, folded: toggled(prev.folded ?? [], p.key) }))}>
              {expanded ? <Icon name="down" /> : <Icon name="next" />}
            </Button>
            <Button variant="ghost" size="sm" className="min-w-0 flex-1 justify-start px-1.5 font-semibold text-secondary-foreground aria-[current=page]:bg-tint-brand"
              aria-current={!conversation && !active && !live && current?.key === p.key ? "page" : undefined} aria-label={"Open project " + p.label}
              onClick={() => overview(p.key)}><span data-user-content="" className="truncate" title={p.label}>{p.label}</span>
              <span className="ml-auto pl-1 text-xs font-normal tabular-nums text-muted-foreground" aria-label={`${p.total} ${p.total === 1 ? "chat" : "chats"}${p.waiting ? `, ${p.waiting} waiting` : ""}`}>{p.total}</span></Button>
          </div>
          {expanded && <div className="ml-3 flex flex-col gap-px border-l pl-1.5">
            {runsIn(p).map(runRow)}
            {p.items.map(item => {
              const { row } = item;
              // A chat open in this window is this row: it takes the chat's own words until Catalyst has
              // read its goal, and is the current row while it shows.
              const live = runs.find(run => !run.disconnected && matchesRun(run, row));
              const title = !firstLine(row.goal.text) && live ? conversationTitle(live) : titleOf(row);
              const here = !creating && (live ? !!conversation && conversation.run === live.run : row.session_ref === ref);
              return sessionItem(item, <Button variant="ghost" type="button" data-session-row={row.session_ref} data-tour="sessions-row"
                aria-current={here ? "page" : undefined} onClick={() => open(row)} className={ROW + " pl-2"}>
                <span className="flex items-center gap-2 text-sm">
                  <span data-user-content="" className="block min-w-0 flex-1 truncate" title={row.goal.text || title}>{title}</span>
                  {favorites.includes(row.session_ref) && <span aria-label="Favorite" className="flex-none text-xs text-tint-warning-foreground">★</span>}
                </span>
                <span className="block truncate text-xs font-normal text-muted-foreground">
                  {originLabel(row)}{toolName(row.tool)} · <time className="tabular-nums" dateTime={row.updated_at}>{when(row.updated_at)}</time>
                  {row.pending_question && <> · <span className="font-semibold text-primary">Waiting for you</span></>}
                </span>
              </Button>);
            })}
          </div>}
        </div>;
      })}
      {!list.loading && !list.error && !projects.length && !unlisted.length && <p className="px-2 text-sm text-muted-foreground">
        {filtered || hidden ? "No chats match." : state.view ? "No activity in this view." : list.partial ? "No matches in loaded chats." : "No chats yet. Your first chat appears here."}
      </p>}
      {!list.loading && !list.error && !projects.length && !unlisted.length && state.view && <>
        {state.view !== "unconfirmed" && <Button variant="ghost" onClick={() => reset({ view: "unconfirmed" })}>See unconfirmed</Button>}
        {state.view !== "all" && <Button variant="ghost" onClick={() => reset({ view: "all" })}>See all activity</Button>}
      </>}
      {list.loading && !list.rows.length && <Loading label="Loading chats…" className="px-2" />}
      {list.error && <Button variant="outline" onClick={list.refresh}>Retry</Button>}
      {list.error && state.view && <Button variant="ghost" onClick={() => reset({ view: undefined })}>Use legacy list</Button>}
      {list.partial && <p className="px-2 py-2 text-xs text-muted-foreground">{list.hasMore ? "Showing loaded chats only." : "The list changed. Refresh to check for updates."}</p>}
      {list.hasMore && <Button variant="outline" className="w-full" disabled={list.loading} onClick={list.loadMore}>Load more</Button>}
      {list.partial && <Button variant="ghost" className="w-full" onClick={list.refresh}><Icon name="refresh" />Refresh</Button>}
      {filtered && <Button variant="ghost" className="w-full" onClick={() => reset({ query: "", agent: "all", filter: "all" })}>Clear filters</Button>}
      {!state.view && (hidden > 0 || state.showBackground) && <label className="mt-2 flex cursor-pointer items-center justify-between gap-2 px-2 text-xs text-muted-foreground">
        <span>Show background chats{!!hidden && <span aria-hidden="true"> ({hidden})</span>}</span>
        <Switch aria-label="Show background chats" checked={!!state.showBackground} onCheckedChange={showBackground => reset({ showBackground })} />
      </label>}
    </div>
  </nav>;

  const panel = <>
    {doc ? <Governance key={owner + doc.session_ref} doc={doc} tab={tab} onTab={view => onStateChange(prev => ({ ...prev, governanceTab: view }))}
      blocked={disabled} revision={revision} open={openPage} refresh={refresh}
      notice={conversation && disabled && <p role="status">This chat may be out of date. Refresh to answer its decisions.</p>} />
      : <div className="flex flex-col gap-3 p-4 text-sm">{detail.loading ? <Loading label="Checking Catalyst records…" /> : <>
        <p role="status">{conversation ? "Catalyst hasn’t recorded this chat yet. Until it does, we can’t show what was checked." : "Couldn’t load this chat’s record."}</p>
        <Button variant="outline" className="self-start" disabled={!ref && !providerId} onClick={detail.reload}>Refresh</Button>
      </>}</div>}
  </>;
  const decisions = doc && <SessionDecisions key={doc.session_ref} doc={doc} blocked={disabled} refresh={refresh} />;
  const released = active && (active.goal.status === "released" || active.goal.status === "complete");
  const sessionOpen = !creating && !!(active || conversation);
  const status = conversation
    ? (doc?.questions?.length || conversation.pending ? "Waiting for you" : conversation.turn ? "Working" : "On track")
    : active ? workspaceStatus(active).label : "";
  const projectLabel = current?.label ?? "";

  return <Window toolbar={<Toolbar page="sessions"
    title={creating ? "New chat" : conversation ? <span data-user-content="">{conversationTitle(conversation)}</span> : active ? <span data-user-content="">{titleOf(active)}</span>
      : live ? "Live now" : current ? <span data-user-content="">{projectLabel}</span> : "Workspace"}
    subtitle={creating ? "Choose a project and agent, then send" : conversation ? <span data-user-content="">{folderName(conversation)} · {toolName(conversation.provider)} · {status}</span>
      : active ? <span data-user-content="">{groupProjects([active])[0]?.label} · {toolName(active.tool)} · {status}</span>
        : live ? "Chats still working, by project" : current ? `Project · ${current.total} ${current.total === 1 ? "chat" : "chats"}` : "Projects and chats"}
    onBack={creating ? () => create(false) : conversation ? () => overview(current?.key) : active ? () => overview(owningProject(active)) : live ? () => setLive(false) : current ? () => overview(undefined) : onBack}>
    <Button variant="ghost" size="icon" aria-label="Browse projects" title="Browse projects" data-browse-projects="" className="compact:hidden" onClick={() => setBrowse(true)}><Icon name="folder" /></Button>
    {sessionOpen && <Button ref={trigger} variant={inspect ? "secondary" : "ghost"} size="icon" aria-label="What Catalyst checked" title="Checks" aria-pressed={inspect}
      onClick={() => { if (inspect) closeInspector(); else onStateChange(prev => ({ ...prev, inspectorOpen: true })); }}>
      <Icon name="inspector" />
    </Button>}
    {sessionOpen && <DropdownMenu>
      <DropdownMenuTrigger asChild><Button variant="ghost" size="icon" aria-label="More actions" title="More actions"><Icon name="more" /></Button></DropdownMenuTrigger>
      <DropdownMenuContent align="end">
        {GOVERNANCE_TABS.filter(([key]) => key !== "receipts" || !(active?.archived || doc?.archived || active?.backup_id)).map(([key, label]) =>
          <DropdownMenuItem key={key} onSelect={() => showGovernance(key)}>{label}</DropdownMenuItem>)}
        <DropdownMenuItem disabled={!favoriteRef} onSelect={() => { if (favoriteRef) onStateChange(prev => ({ ...prev, favorites: toggled(prev.favorites ?? [], favoriteRef) })); }}>
          {favorite ? "Remove from favorites" : "Add to favorites"}
        </DropdownMenuItem>
        {conversation && <>
          <DropdownMenuSeparator />
          <DropdownMenuItem variant="destructive" disabled={conversation.busy || !!conversation.turn && !conversation.disconnected && !conversation.refreshingFailed && !conversation.uncertainTurn}
            onSelect={() => void workspace.act(conversation.run, "close")}>Close chat</DropdownMenuItem>
        </>}
      </DropdownMenuContent>
    </DropdownMenu>}
  </Toolbar>}>
    <div className="flex h-full min-h-0">
      <Sheet open={browse} onOpenChange={setBrowse}>
        <SheetContent side="left" className="gap-0 bg-sidebar pt-3" onOpenAutoFocus={event => { event.preventDefault(); explorer.current?.querySelector("input")?.focus(); }}>
          <SheetTitle className="pl-4">Browse projects</SheetTitle>{navigation}
        </SheetContent>
      </Sheet>
      <ChatListPane collapsed={!!state.chatListCollapsed} navigation={!browse && navigation} fraction={state.chatListFraction}
        onToggle={() => onStateChange(prev => ({ ...prev, chatListCollapsed: !prev.chatListCollapsed }))}
        onResize={chatListFraction => onStateChange(prev => ({ ...prev, chatListFraction }))}>
        <ErrorNote title="Couldn't load chats" message={list.error} />
        {creating ? <div className="min-h-0 flex-1 overflow-y-auto">
            <NewChatView rows={active ? [active, ...tree.rows] : tree.rows} path={newChatPath} agent={newChatAgent} started={viewRun} />
          </div>
          : conversation ? <ConversationView onStarted={viewRun} key={conversation.run} row={conversation} decisions={decisions} waiting={!!doc?.questions?.length} />
          : active ? <>
            <RecordedHistory key={active.session_ref} sessionRef={active.session_ref} tool={active.tool} onTimeline={() => showGovernance("timeline")} />
            <div className="mx-auto flex w-full max-w-3xl flex-col gap-3 px-5 pb-4 sm:px-8">
              {decisions}
              <div className="flex flex-wrap items-center justify-between gap-2 rounded-xl border bg-muted px-4 py-3 text-sm">
                <span className="text-muted-foreground">{released ? "This chat is closed." : `This chat runs in ${toolName(active.tool)}. Its conversation is read-only here.`}</span>
                <Button variant="outline" size="sm" onClick={() => create(true)}>New chat</Button>
              </div>
              <p className="text-center text-xs text-muted-foreground">Catalyst checks this agent’s actions as it works.</p>
            </div>
          </>
          : <div className="min-h-0 flex-1 overflow-y-auto">
            {live ? <div className="mx-auto max-w-3xl px-5 py-7 sm:px-8"><LiveNow onOpen={openPeer} onSettings={() => shell.openSettings("general")} /></div>
              : current ? <ProjectView project={current} open={open} partial={list.partial} />
                : !starting && state.view && !list.rows.length && !unlisted.length ? (list.loading ? <Loading label="Loading activity…" className="px-8 py-7" />
                  : !list.error && <p className="px-8 py-7 text-sm text-muted-foreground">No matching activity in {VIEW_LABELS[state.view]}.</p>)
                : starting || (!list.loading && !list.error && !list.rows.length && !runs.length) ? <StartView rows={tree.rows} started={viewRun} />
                  : list.rows.length || runs.length ? <RecentView rows={recent} runs={unlisted} openRun={run => viewRun(run.run)} open={open} />
                    : <Loading label="Loading chats…" className="px-8 py-7" />}
          </div>}
      </ChatListPane>
      {owner && wide && inspect && <aside aria-label="What Catalyst checked" className="flex w-96 shrink-0 flex-col border-l">
        <div className="flex items-center justify-between px-4 py-3">
          <h2 className="font-heading text-sm font-semibold">Checks</h2>
          <Button variant="ghost" size="icon-sm" aria-label="Close checks" title="Close checks" onClick={closeInspector}><Icon name="close" /></Button>
        </div>{panel}
      </aside>}
      {owner && !wide && <Sheet open={inspect} onOpenChange={open => { if (!open) closeInspector(); }}><SheetContent onCloseAutoFocus={e => e.preventDefault()} className="gap-0 pt-4"><SheetTitle className="px-4 pb-2">Checks</SheetTitle>{panel}</SheetContent></Sheet>}
    </div>
  </Window>;
}

/** A project: how many sessions and how many wait on you, then its sessions, waiting first. */
function ProjectView({ project, open, partial }: { project: ReturnType<typeof sessionTree>["projects"][number]; open: (row: SessionListEntry) => void; partial: boolean }) {
  return <div className="mx-auto flex max-w-3xl flex-col gap-6 px-5 py-7 sm:px-8">
    <div className="grid grid-cols-2 gap-3 sm:max-w-md">
      {[[project.total, partial ? "Loaded chats" : project.total === 1 ? "Chat" : "Chats"], [project.waiting, "Waiting for you"]].map(([n, label]) =>
        <div key={label} className="rounded-xl border bg-card px-4 py-3">
          <div className="font-heading text-xl font-semibold tabular-nums">{n}</div>
          <div className="text-xs text-muted-foreground">{label}</div>
        </div>)}
    </div>
    <section aria-label="Chats" className="flex flex-col gap-2">
      <div className="flex items-center justify-between"><h2 className="font-heading text-sm font-semibold">Chats</h2>
        <span className="text-xs text-muted-foreground">{project.waiting ? "Waiting for you first" : "Latest first"}</span></div>
      <ul className="flex flex-col overflow-hidden rounded-xl border bg-card">
        {project.items.map(({ row, depth }) => {
          const status = workspaceStatus(row);
          return <li key={row.session_ref} className="border-b last:border-b-0" style={{ paddingInlineStart: Math.min(depth, 4) * 16 }}>
            <Button variant="ghost" className="flex h-auto w-full items-center gap-3 rounded-none px-4 py-3 text-left font-normal whitespace-normal" onClick={() => open(row)}>
              <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                <span data-user-content="" className="truncate font-semibold">{titleOf(row)}</span>
                <span className="truncate text-xs text-muted-foreground">{originLabel(row)}{toolName(row.tool)} · <time dateTime={row.updated_at}>{when(row.updated_at)}</time>
                  {` · ${row.active_constraints} ${row.active_constraints === 1 ? "rule" : "rules"}`}{row.recent_blocks ? ` · ${row.recent_blocks} recent ${row.recent_blocks === 1 ? "block" : "blocks"}` : ""}</span>
              </span>
              <Badge tone={status.tone}>{status.label}</Badge>
            </Button>
          </li>;
        })}
      </ul>
    </section>
  </div>;
}


/** The Workspace with no project chosen, once there are chats: the latest across projects. New chat is the
 *  one at the top of the project list. */
function RecentView({ rows, runs, open, openRun }: { rows: SessionListEntry[]; runs: Conversation[]; open: (row: SessionListEntry) => void; openRun: (run: Conversation) => void }) {
  const latest = [...rows].sort((a, b) => b.updated_at.localeCompare(a.updated_at)).slice(0, 8);
  return <div className="mx-auto flex max-w-3xl flex-col gap-4 px-5 py-7 sm:px-8">
    <section aria-label="Recent chats" className="flex flex-col gap-2">
      <h2 className="font-heading text-sm font-semibold">Recent chats</h2>
      <ul className="flex flex-col overflow-hidden rounded-xl border bg-card">
        {runs.map(run => <li key={run.run} className="border-b last:border-b-0">
          <Button variant="ghost" className="flex h-auto w-full items-center gap-3 rounded-none px-4 py-3 text-left font-normal whitespace-normal" onClick={() => openRun(run)}>
            <span className="flex min-w-0 flex-1 flex-col gap-0.5">
              <span data-user-content="" className="truncate font-semibold">{conversationTitle(run)}</span>
              <span className="truncate text-xs text-muted-foreground"><span data-user-content="">{folderName(run)}</span> · {toolName(run.provider)}</span>
            </span>
            <Badge tone={run.disconnected ? "gray" : run.turn ? "ok" : "brand"}>{run.disconnected ? "Disconnected" : run.turn ? "Working" : "Open"}</Badge>
          </Button>
        </li>)}
        {latest.map(row => {
          const status = workspaceStatus(row);
          return <li key={row.session_ref} className="border-b last:border-b-0">
            <Button variant="ghost" className="flex h-auto w-full items-center gap-3 rounded-none px-4 py-3 text-left font-normal whitespace-normal" onClick={() => open(row)}>
              <span className="flex min-w-0 flex-1 flex-col gap-0.5">
                <span data-user-content="" className="truncate font-semibold">{titleOf(row)}</span>
                <span className="truncate text-xs text-muted-foreground"><span data-user-content="">{groupProjects([row])[0]?.label}</span> · {toolName(row.tool)} · <time dateTime={row.updated_at}>{when(row.updated_at)}</time></span>
              </span>
              <Badge tone={status.tone}>{status.label}</Badge>
            </Button>
          </li>;
        })}
      </ul>
    </section>
  </div>;
}
