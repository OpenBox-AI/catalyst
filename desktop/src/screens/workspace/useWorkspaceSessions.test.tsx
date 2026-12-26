// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it } from "vitest";
import { AS_OF, doc, fail, fakeCli, pageInfo, renderWith, sessionList } from "../../testing/harness";
import { DEFAULT_SESSIONS_LIST_STATE, type SessionsListState } from "../Sessions";
import { groupProjects, projectKey, useWorkspaceSessions } from "./useWorkspaceSessions";

const row = (n: number, project_root = "/work/app") => ({
  session_id: "id-" + n, session_ref: "sref1_" + n.toString(16).padStart(64, "0"),
  project_root, tool: n === 1 ? "muse" : "codex", updated_at: AS_OF,
  goal: { text: "Goal", status: "active", revision: 1 },
  active_constraints: 0, pending_extraction: false, pending_question: false,
});

function Harness({ initialView }: { initialView?: SessionsListState["view"] }) {
  const [view, setView] = useState(initialView);
  const [query, setQuery] = useState(" private ");
  const list = useWorkspaceSessions({ ...DEFAULT_SESSIONS_LIST_STATE, filter: "on-track", agent: "codex", query, view });
  return <>
    {list.rows.map((entry) => <div key={entry.session_ref}>{entry.session_id}</div>)}
    {list.error && <div>{list.error}</div>}
    {list.partial && <span>Partial</span>}
    {list.hasMore && <button onClick={list.loadMore}>More</button>}
    <button onClick={list.refresh}>Refresh</button>
    <button onClick={() => setQuery("")}>Reset</button>
    <button onClick={() => setView("chats")}>Chats</button>
  </>;
}

const first = "session list --state on-track --query-stdin";
const second = first + " --page 2 --as-of " + AS_OF;
describe("workspace session history", () => {
  it("drops old matches, context and an in-flight page when switching views", async () => {
    const request = (view: string) => "session list --workspace-view " + view + " --workspace-agent codex --state on-track --query-stdin";
    const next = request("all") + " --page 2 --as-of " + AS_OF;
    const user = (id: number) => ({ ...row(id), origin: "user", origin_reason: "provider_user" });
    const child = { ...row(3), origin: "subagent", origin_reason: "linked_child", parent_session_ref: row(2).session_ref };
    const cli = fakeCli({
      [request("all")]: { lines: [doc({ workspace_view: "all", origin_version: 1, sessions: [child], ancestors: [user(2)], page: pageInfo(2, 1, 1) })] },
      [next]: { lines: [doc({ workspace_view: "all", origin_version: 1, sessions: [user(4)], page: pageInfo(2, 2, 1) })] },
      [request("chats")]: { lines: [doc({ workspace_view: "chats", origin_version: 1, sessions: [user(5)], page: pageInfo(1) })] },
    });
    const release = cli.hold(next);
    renderWith(<Harness initialView="all" />, cli);
    await screen.findByText("id-2");
    fireEvent.click(screen.getByText("More"));
    fireEvent.click(screen.getByText("Chats"));
    await screen.findByText("id-5");
    await act(async () => release());
    expect(screen.queryByText(/id-[234]/)).toBeNull();
    expect(cli.argsOf()).toEqual([request("all"), next, request("chats")]);
    for (const call of cli.calls) expect(JSON.parse(call.stdin!)).toEqual({ query: "private" });
  });

  it("removes a pending exception after resolution on refresh", async () => {
    const waiting = { ...row(2), origin: "background", origin_reason: "provider_background", pending_question: true };
    const response = (sessions: typeof waiting[]) => ({ lines: [doc({ workspace_view: "chats", origin_version: 1, sessions, page: pageInfo(sessions.length) })] });
    const cli = fakeCli({ "session list --workspace-view chats --workspace-agent codex --state on-track --query-stdin": [response([waiting]), response([])] });
    renderWith(<Harness initialView="chats" />, cli);
    await screen.findByText("id-2");
    fireEvent.click(screen.getByText("Refresh"));
    await waitFor(() => expect(screen.queryByText("id-2")).toBeNull());
  });

  it("restarts the selected view at page one when the snapshot changes", async () => {
    const request = "session list --workspace-view chats --workspace-agent codex --state on-track --query-stdin";
    const response = (id: number, page: ReturnType<typeof pageInfo>) => ({
      lines: [doc({ workspace_view: "chats", origin_version: 1, sessions: [{ ...row(id), origin: "user", origin_reason: "provider_user" }], page })],
    });
    const next = request + " --page 2 --as-of " + AS_OF;
    const cli = fakeCli({
      [request]: [response(2, pageInfo(2, 1, 1)), response(4, pageInfo(1))],
      [next]: response(3, { ...pageInfo(2, 2, 1), as_of: "2026-12-12T00:00:00Z" }),
    });
    renderWith(<Harness initialView="chats" />, cli);
    fireEvent.click(await screen.findByText("More"));
    await screen.findByText("id-4");
    expect(screen.queryByText(/id-[23]/)).toBeNull();
    expect(cli.argsOf()).toEqual([request, next, request]);
  });

  it("keeps parent context separate from matching page totals", async () => {
    const parent = row(2);
    const child = { ...row(3), origin: "subagent", parent_session_ref: parent.session_ref };
    const cli = fakeCli({
      [first]: { lines: [doc({ sessions: [child], ancestors: [parent], page: pageInfo(2, 1, 1) })] },
      [second]: sessionList([parent], pageInfo(2, 2, 1)),
    });
    renderWith(<Harness />, cli);
    await screen.findByText("id-2");
    expect(screen.getByText("id-3")).toBeTruthy();
    fireEvent.click(screen.getByText("More"));
    await waitFor(() => expect(screen.queryByText("More")).toBeNull());
    expect(screen.getAllByText("id-2")).toHaveLength(1);
    expect(screen.queryByText("Partial")).toBeNull();
  });

  it("keeps filtered rows on failure, retries the anchored page and flags overlapping results", async () => {
    const cli = fakeCli({
      [first]: sessionList([row(1), row(2)], pageInfo(4, 1, 2)),
      [second]: [fail("busy", "Read failed"), sessionList([row(2), row(3)], pageInfo(4, 2, 2))],
    });
    renderWith(<Harness />, cli);
    fireEvent.click(await screen.findByText("More"));
    await screen.findByText("Read failed");
    expect(screen.getByText("id-2")).toBeTruthy();
    fireEvent.click(screen.getByText("Refresh"));
    await screen.findByText("id-3");
    expect(screen.getAllByText("id-2")).toHaveLength(1);
    expect(screen.queryByText("id-1")).toBeNull();
    expect(screen.getByText("Partial")).toBeTruthy();
    expect(screen.queryByText("More")).toBeNull();
    expect(cli.argsOf()).toEqual([first, second, second]);
    for (const call of cli.calls) expect(JSON.parse(call.stdin!)).toEqual({ query: "private" });
  });

  it("discards an old page arriving after switching searches", async () => {
    const cli = fakeCli({
      [first]: sessionList([row(1)], pageInfo(2, 1, 1)),
      [second]: sessionList([row(2)], pageInfo(2, 2, 1)),
      "session list --state on-track": sessionList([row(3)]),
    });
    const release = cli.hold(second);
    renderWith(<Harness />, cli);
    fireEvent.click(await screen.findByText("More"));
    fireEvent.click(screen.getByText("Reset"));
    await screen.findByText("id-3");
    await act(async () => release());
    expect(screen.queryByText("id-2")).toBeNull();
    expect(screen.queryByText("Partial")).toBeNull();
  });

  it("refreshes from page one without appending a late page from the old snapshot", async () => {
    const cli = fakeCli({
      [first]: [sessionList([row(2)], pageInfo(2, 1, 1)), sessionList([row(4)])],
      [second]: sessionList([row(3)], pageInfo(2, 2, 1)),
    });
    const release = cli.hold(second);
    renderWith(<Harness />, cli);
    fireEvent.click(await screen.findByText("More"));
    fireEvent.click(screen.getByText("Refresh"));
    await screen.findByText("id-4");
    await act(async () => release());
    expect(screen.queryByText("id-2")).toBeNull();
    expect(screen.queryByText("id-3")).toBeNull();
    expect(cli.argsOf()).toEqual([first, second, first]);
  });

  it.each(["/dev/app", "C:\\dev\\app"])("groups linked checkouts under %s without redirecting sessions", root => {
    const linked = { ...row(2, "/trees/feature"), project_group_root: root };
    const other = { ...row(3, "/trees/fix"), tool: "claude-code", project_group_root: root };
    const main = row(1, root);
    expect(groupProjects([linked, other])[0]?.label).toBe("app");
    const groups = groupProjects([linked, main, other, row(4, "/clone/app")]);
    expect(groups.map(group => group.label)).toEqual([root, "/clone/app"]);
    expect(groups[0]?.rows.map(entry => entry.project_root)).toEqual(["/trees/feature", root, "/trees/fix"]);
    expect(projectKey(linked)).toBe(projectKey(main));
    expect(projectKey({ ...linked, archived: true })).not.toBe(projectKey(main));
  });

  it("keeps path and backup identities distinct and handles unknown and drive roots", () => {
    const archive = { ...row(3), archived: true, backup_id: "backup" };
    const groups = groupProjects([row(1), row(2, "/other/app"), archive, row(4, ""), row(5, "C:\\"), row(6, "\\\\server\\share\\app"), row(7)]);
    expect(groups.map((group) => group.label)).toEqual(["/work/app", "/other/app", "app (archived)", "Unknown project", "C:/", "\\\\server\\share\\app"]);
    expect(groups[0]?.rows).toHaveLength(2);
    const unknown = groupProjects([row(9, ""), row(10, " ")]);
    expect(unknown).toHaveLength(2);
    expect(unknown[0]?.label).not.toBe(unknown[1]?.label);
    expect(projectKey(archive)).not.toBe(projectKey({ ...archive, backup_id: "another" }));
    expect(projectKey(row(1, "C:\\work\\app"))).toBe(projectKey(row(1, "C:/work/app/")));
  });
});
