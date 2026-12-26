import { Button } from "@/components/ui/button";
import { useApp, useDocument } from "../app-context";
import { TeamSuggestion } from "../ui/TeamSuggestion";
import { isSessionPeers, type SessionPeersDoc, type PeerRepo, type PeerSession, type RoomMessage } from "../cli/types";
import { Icon } from "../ui/icons";
import { Callout } from "../ui/callout";
import { EmptyState, Loading, ToolLogo, toolName } from "../ui/parts";
import { NeedsTeamPlan } from "../ui/plan";

/** A session as the panel names it: tool and the start of its id. */
export function peerName(s: Pick<PeerSession, "tool" | "session_id">): string {
  return `${s.tool} ${s.session_id.slice(0, 8)}`;
}

/** "3 min ago", from an RFC 3339 time. */
export function activeAgo(ts: string, now = Date.now()): string {
  const minutes = Math.floor((now - new Date(ts).getTime()) / 60_000);
  if (!Number.isFinite(minutes) || minutes < 1) return "just now";
  if (minutes < 60) return `${minutes} min ago`;
  return `${Math.floor(minutes / 60)} h ago`;
}

/** A peer quiet this long may have ended without saying so: it is labelled, not hidden. */
export const STALE_MINUTES = 30;
export function isStale(ts: string, now = Date.now()): boolean {
  const minutes = (now - new Date(ts).getTime()) / 60_000;
  return Number.isFinite(minutes) && minutes >= STALE_MINUTES;
}

/** The folder a repository is shown by: the common git dir's parent. */
export function repoName(repo: string): string {
  const folder = repo.endsWith("/.git") ? repo.slice(0, -5) : repo;
  return folder.split("/").filter(Boolean).pop() ?? folder;
}

/** Who a room message is from, or to, by session id: the card's name when it is live here. */
function sessionLabel(repo: PeerRepo, id: string, tool?: string): string {
  const s = repo.sessions.find((x) => x.session_id === id);
  if (s) return peerName(s);
  return id ? `${tool ?? "session"} ${id.slice(0, 8)}` : "a chat that has ended";
}

function messageLine(repo: PeerRepo, m: RoomMessage): string {
  const from = sessionLabel(repo, m.from_session_id, m.from_tool);
  if (m.kind === "ask") return `${from} asked ${sessionLabel(repo, m.to_session_id)}`;
  if (m.kind === "reply") return `${from} replied`;
  return from;
}

/** Sessions in one repository on the same file, holding a claim, or waiting on each other: what the
 *  panel shows as an overlap. */
export function hasOverlap(repo: PeerRepo): boolean {
  if (repo.sessions.some((s) => (s.claims?.length ?? 0) > 0)) return true;
  if (repo.messages?.some((m) => m.kind === "ask" && !m.answered)) return true;
  const seen = new Set<string>();
  for (const s of repo.sessions) {
    for (const file of new Set(s.recent_edits)) {
      if (seen.has(file)) return true;
      seen.add(file);
    }
  }
  return false;
}

/** Sessions still working (heard from in the last half hour), across repositories. */
export function liveCount(doc: SessionPeersDoc | null | undefined, now = Date.now()): number {
  return doc?.repos.reduce((n, r) => n + r.sessions.filter((s) => !isStale(s.last_active_at, now)).length, 0) ?? 0;
}

/**
 * Live now: the Multiplayer room. The developer's sessions running right now, by repository, each
 * with its work card (goal, to-do list, recent edits, claims), and the questions and replies the
 * agents sent each other. Coordination is automatic: before a session changes a file another one is
 * on, Catalyst stops the call and tells the agent who is there (Agent Sync), so there is nothing to
 * hand over by hand. Teammates working in the same repository are shown under team presence.
 */
export default function LiveNow({ onOpen, onSettings }: { onOpen?: (session: PeerSession) => void; onSettings?: () => void }) {
  const peers = useDocument(["session", "peers"], isSessionPeers, undefined, 5_000);
  // Team presence is sent by the resource service, which this platform may not have.
  const presenceHere = useApp().platform.strings.resourcesUnavailable === null;
  const doc = peers.doc;
  if (!doc) return peers.error
    ? <p role="status" className="text-sm text-muted-foreground">Live sessions are unavailable right now.</p>
    : <Loading label="Loading live sessions…" />;
  const shown = doc.repos.filter((r) => r.sessions.length > 0 || (r.teammates?.length ?? 0) > 0);
  const needsPlan = doc.team === "needs_plan";

  return (
    <section role="region" aria-label="Live now" className="flex flex-col gap-4">
      <p className="text-sm text-muted-foreground">Your chats in the same project know what each other is doing, and stop before changing a file another chat is editing.</p>
      {!doc.enabled && (
        <Callout tone="warn" action={onSettings && <Button variant="link" className="h-auto p-0" onClick={onSettings}>Turn it on in Settings</Button>}>
          Agent Sync is off, so your chats don’t check each other’s edits.
        </Callout>
      )}
      <TeamSuggestion topic="presence" className="w-auto" when={presenceHere && doc.team === undefined && !peers.error && shown.some((r) => r.sessions.length > 1) && !shown.some(hasOverlap)} />
      {needsPlan && (
        <NeedsTeamPlan feature="Team presence" upgradeUrl={doc.upgrade_url}>
          Your organization’s plan doesn’t include sharing chats with teammates. Your own chats still share with each other for free.
        </NeedsTeamPlan>
      )}
      {!shown.length && <EmptyState title="Nothing running">Sessions that are still working appear here.</EmptyState>}
      {shown.map((repo) => (
        <section key={repo.repo} className="flex flex-col gap-3" aria-label={repoName(repo.repo)}>
          <div className="flex items-center gap-2" title={repo.repo}>
            <Icon name="folder" size={16} className="text-secondary-foreground" />
            <h3 className="font-heading text-sm font-semibold">{repoName(repo.repo)}</h3>
            {repo.sessions.length > 1 && <span className="text-xs text-muted-foreground">{repo.sessions.length} sessions side by side</span>}
          </div>
          <ul className="grid gap-3 md:grid-cols-2">
            {repo.sessions.map((s) => (
              <li key={s.session_id} className="flex min-w-0 flex-col gap-2.5 rounded-lg border bg-card p-3.5" data-peer-row>
                <div className="flex items-center gap-2.5">
                  <ToolLogo provider={s.provider} small />
                  <div className="flex min-w-0 flex-1 flex-col">
                    <strong className="truncate text-sm font-semibold">{toolName(s.provider)}</strong><span className="sr-only"> ({peerName(s)})</span>
                    <span className="flex items-center gap-1.5 text-xs text-muted-foreground">
                      {isStale(s.last_active_at)
                        ? <><span aria-hidden="true" className="size-1.5 rounded-full bg-muted-foreground" />Quiet, last active {activeAgo(s.last_active_at)}. It may have stopped.</>
                        : <><span aria-hidden="true" className="size-1.5 rounded-full bg-tint-success-foreground" />active {activeAgo(s.last_active_at)}</>}
                    </span>
                  </div>
                  {s.branch && (
                    <span className="flex max-w-48 items-center gap-1 rounded-full bg-muted px-2 py-0.5 font-mono text-xs text-secondary-foreground" title={s.branch}>
                      <Icon name="branch" size={12} />
                      <span className="truncate">{s.branch}</span>
                    </span>
                  )}
                </div>
                {s.goal && <p className="line-clamp-2 text-sm" title={s.goal}>{s.goal}</p>}
                {s.recent_edits.length > 0 && (
                  <div className="flex flex-col gap-1.5">
                    <span className="sr-only">Editing {s.recent_edits.slice(0, 3).join(", ")}</span>
                    <span aria-hidden="true" className="text-xs text-muted-foreground">Editing</span>
                    <div aria-hidden="true" className="flex flex-wrap gap-1.5">
                      {s.recent_edits.slice(0, 3).map((f) => (
                        <span key={f} className="max-w-full truncate rounded-md border bg-background px-1.5 py-0.5 font-mono text-xs text-secondary-foreground" title={f}>{f}</span>
                      ))}
                      {s.recent_edits.length > 3 && <span className="text-xs text-muted-foreground">+{s.recent_edits.length - 3} more</span>}
                    </div>
                  </div>
                )}
                {(s.todo?.length ?? 0) > 0 && (
                  <div className="flex flex-col gap-1" data-todo>
                    <span className="text-xs text-muted-foreground">To-do</span>
                    <ul className="flex flex-col gap-0.5 text-xs">
                      {s.todo!.slice(0, 4).map((t, i) => <li key={i} className="truncate" title={t}>{t}</li>)}
                      {s.todo!.length > 4 && <li className="text-muted-foreground">+{s.todo!.length - 4} more</li>}
                    </ul>
                  </div>
                )}
                {(s.claims?.length ?? 0) > 0 && (
                  <ul className="flex flex-col gap-1" aria-label={`${peerName(s)} plans to work on`}>
                    {s.claims!.map((c) => (
                      <li key={c.path} className="flex min-w-0 items-center gap-1.5 text-xs" data-claim>
                        <span className="rounded-md bg-tint-brand px-1.5 py-0.5 font-mono text-tint-brand-foreground">{c.path}</span>
                        <span className="truncate text-muted-foreground" title={c.reason}>{c.reason}</span>
                      </li>
                    ))}
                  </ul>
                )}
                {onOpen && (
                  <div className="flex justify-end">
                    <Button variant="outline" size="sm" onClick={() => onOpen(s)}>Open conversation</Button>
                  </div>
                )}
                {s.shared && (
                  <div className="truncate text-xs text-muted-foreground" data-shared>
                    Shared with your {s.shared.audience_type === "org" ? "organization" : "groups"}: {s.shared.branch ?? "no branch"}
                    {s.shared.areas.length > 0 && `, in ${s.shared.areas.join(", ")}`}
                    {s.shared.goal_title && `, "${s.shared.goal_title}"`}
                  </div>
                )}
              </li>
            ))}
          </ul>
          {(repo.teammates?.length ?? 0) > 0 && (
            <ul className="flex flex-col gap-1.5 rounded-lg border border-dashed px-3.5 py-3" aria-label="Teammates">
              {repo.teammates!.map((t, i) => (
                <li key={`${t.name}-${i}`} className="text-sm" data-teammate-row>
                  {t.name}
                  <span className="text-muted-foreground"> · {t.tool}{t.branch ? ` on ${t.branch}` : ""} · active {activeAgo(t.last_seen_at)}</span>
                  {t.goal_title && <div className="truncate text-xs text-muted-foreground" title={t.goal_title}>{t.goal_title}</div>}
                  {t.areas.length > 0 && <div className="truncate text-xs text-muted-foreground">Working in {t.areas.join(", ")}</div>}
                </li>
              ))}
            </ul>
          )}
          {(repo.messages?.length ?? 0) > 0 && (
            <ul className="flex flex-col gap-2 rounded-lg border bg-card px-3.5 py-3" aria-label="Messages between chats">
              {repo.messages!.slice(-6).map((m) => (
                <li key={m.id} className="flex flex-col gap-0.5 text-sm" data-room-message>
                  <span className="text-xs text-muted-foreground">
                    {messageLine(repo, m)} · {activeAgo(m.at)}
                    {m.kind === "ask" && !m.answered && " · waiting for an answer"}
                  </span>
                  <span className="line-clamp-2" title={m.text}>{m.text}</span>
                  {m.release.length > 0 && <span className="text-xs text-muted-foreground">Finished working on: {m.release.join(", ")}</span>}
                </li>
              ))}
            </ul>
          )}
        </section>
      ))}
    </section>
  );
}
