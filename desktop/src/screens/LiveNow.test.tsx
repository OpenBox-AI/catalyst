// @vitest-environment jsdom
import { fireEvent, screen, within } from "@testing-library/react";
import { readFileSync } from "node:fs";
import { join } from "node:path";
import { describe, expect, it, vi } from "vitest";
import { isSessionPeers, type SessionPeersDoc } from "../cli/types";
import { fakeCli, fakeShell, inShell, renderWith } from "../testing/harness";
import LiveNow, { activeAgo, isStale, liveCount, repoName } from "./LiveNow";

const fixture = (name: string) => readFileSync(join(__dirname, "../cli/__fixtures__", `session__${name}.json.golden`), "utf8").trim();
const peers = JSON.parse(fixture("peers")) as SessionPeersDoc;
const reply = (body: unknown) => ({ lines: [JSON.stringify(body)] });

describe("Live Now", () => {
  it("reads the CLI's peers document", () => {
    expect(isSessionPeers(peers)).toBe(true);
    expect(isSessionPeers({ ...peers, repos: [{ repo: "/r", sessions: [{ session_id: "x" }] }] })).toBe(false);
  });

  it("shows a repository's live sessions with their goals and edits, and offers no hand-off", async () => {
    renderWith(<LiveNow />, fakeCli({ "session peers": { lines: [fixture("peers")] } }));
    const repo = await screen.findByRole("region", { name: "repo" });
    expect(repo.textContent).toContain("Claude Code sess-b");
    expect(repo.textContent).toContain("rework the OpenBox login page");
    expect(repo.textContent).toContain("Editing web/login.tsx");
    expect(screen.queryByRole("button", { name: /Hand off/i })).toBeNull();
  });

  it("is the room: each session's to-do list and claims, and the questions the agents sent each other", async () => {
    const [a, b] = peers.repos[0]!.sessions;
    const room = {
      ...peers,
      repos: [{
        ...peers.repos[0]!,
        sessions: [
          { ...a!, todo: ["Refactor web/login.tsx token refresh", "Add tests for the session cookie"], claims: [{ path: "web/auth", reason: "moving auth to the new client", at: new Date().toISOString() }] },
          b!,
        ],
        messages: [
          { id: "M-1a2b3c4d", kind: "ask", from_session_id: b!.session_id, from_tool: "Claude Code", to_session_id: a!.session_id, text: "Can I change web/login.tsx?", release: [], at: new Date().toISOString(), answered: true },
          { id: "M-5e6f7a8b", kind: "reply", from_session_id: a!.session_id, from_tool: "Claude Code", to_session_id: b!.session_id, in_reply_to: "M-1a2b3c4d", text: "Yes, it's yours.", release: ["web/login.tsx"], at: new Date().toISOString() },
        ],
      }],
    };
    expect(isSessionPeers(room)).toBe(true);
    renderWith(<LiveNow />, fakeCli({ "session peers": reply(room) }));
    await screen.findByRole("region", { name: "repo" });
    expect(screen.getByText("Refactor web/login.tsx token refresh")).toBeTruthy();
    const claims = screen.getByRole("list", { name: `Claude Code ${a!.session_id.slice(0, 8)} plans to work on` });
    expect(claims.textContent).toContain("web/auth");
    expect(claims.textContent).toContain("moving auth to the new client");
    const msgs = screen.getByRole("list", { name: "Messages between chats" });
    expect(msgs.textContent).toContain(`Claude Code ${b!.session_id.slice(0, 8)} asked Claude Code ${a!.session_id.slice(0, 8)}`);
    expect(msgs.textContent).toContain("Can I change web/login.tsx?");
    expect(msgs.textContent).not.toContain("waiting for an answer");
    expect(msgs.textContent).toContain("Finished working on: web/login.tsx");
  });

  it("shows a repository with one live session too, and says when nothing is running", async () => {
    const alone = { ...peers, repos: [{ ...peers.repos[0]!, sessions: peers.repos[0]!.sessions.slice(0, 1) }] };
    const view = renderWith(<LiveNow />, fakeCli({ "session peers": reply(alone) }));
    expect(await screen.findByRole("region", { name: "repo" })).toBeTruthy();
    view.unmount();
    renderWith(<LiveNow />, fakeCli({ "session peers": reply({ ...peers, repos: [] }) }));
    expect(await screen.findByText("Nothing running")).toBeTruthy();
    expect(screen.getByText("Sessions that are still working appear here.")).toBeTruthy();
  });

  it("says when Agent Sync is off, and opens Settings to turn it on", async () => {
    const onSettings = vi.fn();
    renderWith(<LiveNow onSettings={onSettings} />, fakeCli({ "session peers": reply({ ...peers, enabled: false }) }));
    expect(await screen.findByText("Agent Sync is off, so your chats don’t check each other’s edits.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Turn it on in Settings" }));
    expect(onSettings).toHaveBeenCalledOnce();
  });

  it("opens a live session's conversation", async () => {
    const onOpen = vi.fn();
    renderWith(<LiveNow onOpen={onOpen} />, fakeCli({ "session peers": { lines: [fixture("peers")] } }));
    const repo = await screen.findByRole("region", { name: "repo" });
    fireEvent.click(within(repo).getAllByRole("button", { name: "Open conversation" })[0]!);
    expect(onOpen).toHaveBeenCalledWith(peers.repos[0]!.sessions[0]);
  });

  it("counts the sessions still working", () => {
    const now = Date.parse(peers.repos[0]!.sessions[0]!.last_active_at);
    expect(liveCount(peers, now)).toBeGreaterThan(0);
    expect(liveCount(null)).toBe(0);
  });

  it("shows teammates working in the repository, even beside one session of yours", async () => {
    const withTeam = {
      ...peers,
      repos: [{
        ...peers.repos[0]!, remote: "github.com/example-co/example-fe",
        sessions: [{ ...peers.repos[0]!.sessions[0]!, shared: { repo: "github.com/example-co/example-fe", branch: "main", areas: ["web"], tool: "claude-code", goal_title: "rework login", audience_type: "org" } }],
        teammates: [{ name: "Bob", tool: "Codex", branch: "feat/invoice", goal_title: "ship the invoice page", areas: ["web/invoice"], last_seen_at: new Date().toISOString() }],
      }],
    };
    expect(isSessionPeers(withTeam)).toBe(true);
    renderWith(<LiveNow />, fakeCli({ "session peers": reply(withTeam) }));
    const team = await screen.findByRole("list", { name: "Teammates" });
    expect(team.textContent).toContain("Bob · Codex on feat/invoice · active just now");
    expect(team.textContent).toContain("ship the invoice page");
    expect(team.textContent).toContain("Working in web/invoice");
    expect(screen.getByText(/Shared with your organization: main, in web, "rework login"/)).toBeTruthy();
  });

  it("says team presence needs the Team plan, and opens the plans the CLI names for a hosted organization", async () => {
    const upgradeUrl = "https://platform.openbox.ai/billing";
    const needsPlan = { ...peers, team: "needs_plan", upgrade_url: upgradeUrl, repos: [{ ...peers.repos[0]!, sessions: peers.repos[0]!.sessions.slice(0, 1) }] };
    expect(isSessionPeers(needsPlan)).toBe(true);
    const { platform } = renderWith(<LiveNow />, fakeCli({ "session peers": reply(needsPlan) }));
    const note = await screen.findByRole("region", { name: "Team presence needs the Team plan" });
    expect(note.textContent).toContain("Your own chats still share with each other for free");
    expect(note.textContent).toContain("An administrator can upgrade the organization’s plan.");
    fireEvent.click(within(note).getByRole("button", { name: "See plans" }));
    expect(platform.openUrl).toHaveBeenCalledWith(upgradeUrl);
  });

  it("sends a self-hosted organization to its administrator, with no link", async () => {
    const needsPlan = { ...peers, team: "needs_plan", repos: [{ ...peers.repos[0]!, sessions: peers.repos[0]!.sessions.slice(0, 1) }] };
    renderWith(<LiveNow />, fakeCli({ "session peers": reply(needsPlan) }));
    const note = await screen.findByRole("region", { name: "Team presence needs the Team plan" });
    expect(note.textContent).toContain("Ask your administrator to turn on the Team plan.");
    expect(within(note).queryByRole("button", { name: "See plans" })).toBeNull();
  });

  it("names times and repositories plainly", () => {
    const now = Date.parse("2026-12-08T10:10:00Z");
    expect(activeAgo("2026-12-08T10:09:30Z", now)).toBe("just now");
    expect(activeAgo("2026-12-08T10:03:00Z", now)).toBe("7 min ago");
    expect(activeAgo("2026-12-08T07:00:00Z", now)).toBe("3 h ago");
    expect(repoName("/Users/dev/code/billing-api/.git")).toBe("billing-api");
    expect(repoName("/tmp/repo")).toBe("repo");
  });

  it("labels a peer quiet for half an hour as possibly stopped, without hiding it", () => {
    const now = Date.parse("2026-12-08T10:10:00Z");
    expect(isStale("2026-12-08T09:45:00Z", now)).toBe(false);
    expect(isStale("2026-12-08T09:40:00Z", now)).toBe(true);
  });

  describe("team suggestion", () => {
    const TITLE = "Is anyone else editing this project?";
    const [a, b] = peers.repos[0]!.sessions;
    const room = (over: Partial<SessionPeersDoc["repos"][number]> = {}, top: Partial<SessionPeersDoc> = {}) => ({
      ...peers, ...top,
      repos: [{ ...peers.repos[0]!, sessions: [{ ...a!, recent_edits: ["web/a.tsx"], claims: [] }, { ...b!, recent_edits: ["web/b.tsx"], claims: [] }], messages: [], ...over }],
    });
    const show = (doc: unknown, teamSuggestions = true) => {
      localStorage.clear();
      const cli = fakeCli({ "session peers": reply(doc) });
      renderWith(inShell(<LiveNow />, fakeShell({ teamSuggestions })), cli);
      return cli;
    };

    it("asks about teammates beside two sessions that do not overlap, with no CLI call of its own", async () => {
      const cli = show(room());
      await screen.findByRole("region", { name: "repo" });
      const card = screen.getByRole("region", { name: TITLE });
      expect(card.textContent).toContain("It’s off until you turn it on and never shows prompts, files or file names.");
      expect(cli.argsOf()).toEqual(["session peers"]);
    });

    it("is not shown while an overlap is shown: a shared file, a claim or an unanswered question", async () => {
      for (const doc of [
        room({ sessions: [{ ...a!, recent_edits: ["web/x.tsx"], claims: [] }, { ...b!, recent_edits: ["web/x.tsx"], claims: [] }] }),
        room({ sessions: [{ ...a!, recent_edits: [], claims: [{ path: "web", reason: "r", at: new Date().toISOString() }] }, { ...b!, recent_edits: [], claims: [] }] }),
        room({ messages: [{ id: "M-1", kind: "ask", from_session_id: b!.session_id, from_tool: "Claude Code", to_session_id: a!.session_id, text: "?", release: [], at: new Date().toISOString(), answered: false }] }),
      ]) {
        show(doc);
        await screen.findAllByRole("region", { name: "repo" });
        expect(screen.queryByRole("region", { name: TITLE })).toBeNull();
      }
    });

    it("is not shown in Organization mode or where team presence already has a state", async () => {
      show(room(), false);
      show(room({}, { team: "needs_plan" }));
      expect((await screen.findAllByRole("region", { name: "repo" })).length).toBe(2);
      expect(screen.queryByRole("region", { name: TITLE })).toBeNull();
    });
  });
});
