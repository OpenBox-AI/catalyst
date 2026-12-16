import { useDocument } from "../app-context";
import { isSessionPeers, type PeerRepo, type PeerSession, type RoomMessage } from "../cli/types";
import { Icon } from "../ui/icons";
import { ToolLogo } from "../ui/parts";
import { NeedsTeamPlan, PlanBadge } from "../ui/plan";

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

/** The folder a repository is shown by: the common git dir's parent. */
export function repoName(repo: string): string {
  const folder = repo.endsWith("/.git") ? repo.slice(0, -5) : repo;
  return folder.split("/").filter(Boolean).pop() ?? folder;
}

/** Who a room message is from, or to, by session id: the card's name when it is live here. */
function sessionLabel(repo: PeerRepo, id: string, tool?: string): string {
  const s = repo.sessions.find((x) => x.session_id === id);
  if (s) return peerName(s);
  return id ? `${tool ?? "session"} ${id.slice(0, 8)}` : "an ended session";
}

function messageLine(repo: PeerRepo, m: RoomMessage): string {
  const from = sessionLabel(repo, m.from_session_id, m.from_tool);
  if (m.kind === "ask") return `${from} asked ${sessionLabel(repo, m.to_session_id)}`;
  if (m.kind === "reply") return `${from} replied`;
  return from;
}

/**
 * Live Now: the Multiplayer room. The developer's sessions running right now, by repository, each
 * with its work card (goal, to-do list, recent edits, claims), and the questions and replies the
 * agents sent each other. Coordination is automatic: before a session changes a file another one is
 * on, OpenBox stops the call and tells the agent who is there, so there is nothing to hand over by
 * hand. Only repositories with two or more live sessions, or teammates working there (team
 * presence), are shown: one session alone has no one to coordinate with.
 */
export default function LiveNow() {
  const peers = useDocument(["session", "peers"], isSessionPeers, undefined, 5_000);
  const doc = peers.doc;
  // An auxiliary panel: with nothing to show, or a CLI that cannot answer, it stays out of the way.
  if (!doc) return null;
  const shown = doc.repos.filter((r) => r.sessions.length > 1 || (r.teammates?.length ?? 0) > 0);
  const needsPlan = doc.team === "needs_plan";
  if (shown.length === 0 && !needsPlan) return null;

  return (
    <section role="region" aria-label="Live now" className="overflow-hidden rounded-xl border bg-card shadow-xs">
      <header className="flex flex-wrap items-center gap-3 border-b px-5 py-4">
        <span aria-hidden="true" className="size-2.5 flex-none rounded-full bg-tint-success-foreground ring-4 ring-tint-success" />
        <div className="flex min-w-60 flex-1 flex-col gap-0.5">
          <h3 className="font-heading text-base font-semibold">Live Now</h3>
          <span className="text-sm text-muted-foreground">Your sessions in the same repository know each other's work, and stop before changing a file another one is on.</span>
        </div>
        <PlanBadge plan="free" />
      </header>
      {needsPlan && (
        <div className="px-5 py-3">
          <NeedsTeamPlan feature="Team presence" upgradeUrl={doc.upgrade_url}>
            Your organization's plan doesn't include sharing sessions with teammates. Your own sessions still share with each other for free.
          </NeedsTeamPlan>
        </div>
      )}
      {shown.map((repo) => (
        <section key={repo.repo} className="flex flex-col gap-3 border-t bg-background px-5 py-4 first-of-type:border-t-0" aria-label={repoName(repo.repo)}>
          <div className="flex items-center gap-2" title={repo.repo}>
            <Icon name="folder" size={16} className="text-secondary-foreground" />
            <h4 className="font-mono text-sm font-semibold">{repoName(repo.repo)}</h4>
            {repo.sessions.length > 1 && <span className="text-xs text-muted-foreground">{repo.sessions.length} sessions side by side</span>}
          </div>
          <ul className="grid gap-3 md:grid-cols-2">
            {repo.sessions.map((s) => (
              <li key={s.session_id} className="flex min-w-0 flex-col gap-2.5 rounded-lg border bg-card p-3.5" data-peer-row>
                <div className="flex items-center gap-2.5">
                  <ToolLogo provider={s.provider} small />
                  <div className="flex min-w-0 flex-1 flex-col">
                    <span className="truncate text-sm font-semibold">{peerName(s)}</span>
                    <span className="flex items-center gap-1.5 text-xs text-muted-foreground">
                      <span aria-hidden="true" className="size-1.5 rounded-full bg-tint-success-foreground" />
                      active {activeAgo(s.last_active_at)}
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
                  <ul className="flex flex-col gap-1" aria-label={`Claimed by ${peerName(s)}`}>
                    {s.claims!.map((c) => (
                      <li key={c.path} className="flex min-w-0 items-center gap-1.5 text-xs" data-claim>
                        <span className="rounded-md bg-tint-brand px-1.5 py-0.5 font-mono text-tint-brand-foreground">{c.path}</span>
                        <span className="truncate text-muted-foreground" title={c.reason}>{c.reason}</span>
                      </li>
                    ))}
                  </ul>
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
            <ul className="flex flex-col gap-2 rounded-lg border bg-card px-3.5 py-3" aria-label="Room messages">
              {repo.messages!.slice(-6).map((m) => (
                <li key={m.id} className="flex flex-col gap-0.5 text-sm" data-room-message>
                  <span className="text-xs text-muted-foreground">
                    {messageLine(repo, m)} · {activeAgo(m.at)}
                    {m.kind === "ask" && !m.answered && " · waiting for an answer"}
                  </span>
                  <span className="line-clamp-2" title={m.text}>{m.text}</span>
                  {m.release.length > 0 && <span className="text-xs text-muted-foreground">Released: {m.release.join(", ")}</span>}
                </li>
              ))}
            </ul>
          )}
        </section>
      ))}
    </section>
  );
}
