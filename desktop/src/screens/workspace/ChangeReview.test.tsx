// @vitest-environment jsdom
import { act, cleanup, fireEvent, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { useApp } from "../../app-context";
import type { WorkspaceSession, WorkspaceReply } from "../../platform/workspace";
import { fakeCli, fakePlatform, fakeShell, inShell, renderWith } from "../../testing/harness";
import ChangeReview from "./ChangeReview";
import { reviewLines } from "./review-lines";
import type { Conversation } from "./store";

afterEach(cleanup);
const row: Conversation = {
  run: "run", generation: 7, folder: { kind: "project", project: "key", path: "/app" },
  provider: "codex", messages: [{ turn: "one", text: "Review", skill: false }],
  sequence: 1, events: [{ run: "run", generation: 7, turn: "one", sequence: 1, type: "completed", text: "" }],
  draft: { text: "" }, scroll: {},
};
const changed = { path: "src/file.ts", status: "modified", dirty: true, untracked: false,
  before: "keep\nold\r\n", after: "keep\nnew\n" };
const review = { kind: "review" as const, version: "v1", git: "main", drift: false, incomplete: false, changes: [changed] };

function setup(host: WorkspaceSession, state = row) {
  const cli = fakeCli({});
  const send = vi.fn().mockResolvedValue(true);
  function Harness() {
    const { workspace } = useApp();
    workspace.requestRevision = send;
    return <ChangeReview row={state} />;
  }
  renderWith(<Harness />, cli, fakePlatform(cli, { workspaceSession: host }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  return send;
}

it("compares exact line endings, adjacent inserts and separated hunks with original indexes", () => {
  const a = "one\r\n2\n3\n4\n5\n6\n7\n8\nlast";
  const b = "one\nextra\n2\n3\n4\n5\n6\n7\n8\nlast\n";
  const diff = reviewLines(a, b);
  expect(diff.rows.filter(line => line.side !== "context").map(line => [line.side, line.line, line.text])).toEqual([
    ["before", 1, "one\r\n"], ["after", 1, "one\n"], ["after", 2, "extra\n"],
    ["before", 9, "last"], ["after", 10, "last\n"],
  ]);
  expect(diff.rows.some(line => line.gap)).toBe(true);
  expect(reviewLines("", "日本語").rows[0]).toMatchObject({ side: "after", line: 1, text: "日本語" });
  expect(reviewLines("x", "").rows[0]).toMatchObject({ side: "before", line: 1 });
  expect(reviewLines(a, a).rows).toEqual([]);
});

it("limits the diff matrix without silently dropping changed content", () => {
  const diff = reviewLines("a\n".repeat(600), "b\n".repeat(600));
  expect(diff.coarse).toBe(true);
  expect(diff.rows).toHaveLength(1200);
  expect(diff.rows.at(-1)).toMatchObject({ side: "after", line: 600 });
});

it("selects a specific turn and sends only the explicitly reviewed line and version once", async () => {
  const host = vi.fn<WorkspaceSession>().mockResolvedValueOnce(review).mockResolvedValueOnce({ ...review, version: "v2" });
  const send = setup(host);
  await screen.findByText("CRLF");
  expect(host.mock.calls[0]![0]).not.toHaveProperty("turn");
  fireEvent.change(screen.getByLabelText("Review scope"), { target: { value: "one" } });
  await waitFor(() => expect(host).toHaveBeenLastCalledWith(expect.objectContaining({ action: "review", turn: "one", generation: 7 })));
  fireEvent.click(await screen.findByRole("button", { name: /Comment on after line 2/ }));
  fireEvent.change(screen.getByLabelText("Comment"), { target: { value: "Use a clearer name." } });
  expect(send).not.toHaveBeenCalled();
  const button = screen.getByRole("button", { name: "Send to agent" });
  fireEvent.click(button);
  fireEvent.click(button);
  await waitFor(() => expect(send).toHaveBeenCalledTimes(1));
  expect(send).toHaveBeenCalledWith("run", { turn: "one", version: "v2", path: "src/file.ts", side: "after", line: 2, text: "Use a clearer name." });
});

it("shows coverage and drift, blocks revision and keeps recovery read-only", async () => {
  const host = vi.fn<WorkspaceSession>().mockResolvedValue({ ...review, drift: true, incomplete: true });
  const send = setup(host);
  await screen.findByText(/Some files may be missing/);
  expect(screen.getByText(/can’t tell who made each change/)).toBeTruthy();
  fireEvent.click(screen.getByRole("button", { name: /Earlier version/ }));
  expect(document.querySelector("pre")?.textContent).toBe(changed.before);
  fireEvent.click(screen.getByRole("button", { name: /Comment on before line 2/ }));
  fireEvent.change(screen.getByLabelText("Comment"), { target: { value: "Check" } });
  const sendButton = screen.getByRole("button", { name: "Send to agent" });
  expect(sendButton.hasAttribute("disabled")).toBe(true);
  fireEvent.click(sendButton);
  expect(send).not.toHaveBeenCalled();
  expect(host).toHaveBeenCalledTimes(1);
});

it("ignores stale responses after a scope switch and never invents binary hunks", async () => {
  let resolve!: (reply: WorkspaceReply) => void;
  const host = vi.fn<WorkspaceSession>().mockReturnValueOnce(new Promise(done => { resolve = done; }))
    .mockResolvedValueOnce({ ...review, changes: [{ path: "binary.dat", status: "binary", dirty: false, untracked: true }] });
  setup(host);
  fireEvent.change(screen.getByLabelText("Review scope"), { target: { value: "one" } });
  await screen.findByText("Text comparison unavailable for this file.");
  await act(async () => resolve(review));
  expect(screen.queryByRole("button", { name: /Comment on/ })).toBeNull();
  expect(screen.getByText(/New file/)).toBeTruthy();
});

it("checks UTF-8 comment size and clears the previous binding on refresh", async () => {
  const host = vi.fn<WorkspaceSession>().mockResolvedValueOnce(review).mockResolvedValueOnce({ ...review, version: "fresh" });
  const send = setup(host);
  fireEvent.click(await screen.findByRole("button", { name: /Comment on before line 2/ }));
  const comment = screen.getByLabelText("Comment");
  fireEvent.change(comment, { target: { value: "é".repeat(2001) } });
  expect(screen.getByRole("button", { name: "Send to agent" }).hasAttribute("disabled")).toBe(true);
  fireEvent.change(comment, { target: { value: "é".repeat(2000) } });
  expect(screen.getByRole("button", { name: "Send to agent" }).hasAttribute("disabled")).toBe(false);
  fireEvent.click(screen.getByRole("button", { name: "Refresh" }));
  fireEvent.click(await screen.findByRole("button", { name: /Comment on before line 2/ }));
  expect(screen.getByLabelText<HTMLTextAreaElement>("Comment").value).toBe("");
  expect(send).not.toHaveBeenCalled();
});

it("keeps a declined proposal visible even without an observed file change", async () => {
  const host = vi.fn<WorkspaceSession>().mockResolvedValue({ ...review, changes: [] });
  const base = row.events[0]!;
  setup(host, { ...row, sequence: 3, events: [
    { ...base, type: "patch", text: "Propose src/file.ts", detail: { kind: "toolProposal", toolId: "edit" } },
    { ...base, type: "toolResult", sequence: 2, detail: { kind: "toolOutcome", toolId: "edit", proposalSequence: 1, status: "declined" } },
    { ...base, sequence: 3 },
  ] });
  await screen.findByText(/No changes found/);
  expect(screen.getByText("Propose src/file.ts")).toBeTruthy();
  expect(screen.getByText(/Codex said declined for #1/)).toBeTruthy();
  expect(screen.getByText(/Catalyst hasn’t confirmed these yet/)).toBeTruthy();
  expect(screen.queryByRole("button", { name: /See what Catalyst checked/ })).toBeNull();
});

it("separates disputed command results and never attributes a similarly named file or test pass", async () => {
  const host = vi.fn<WorkspaceSession>().mockResolvedValue(review);
  const base = row.events[0]!;
  const cmd = { kind: "commandStatus", command: "npm test src/file.ts", cwd: "/app", toolId: "job" } as const;
  setup(host, { ...row, gap: true, sequence: 5, events: [
    { ...base, type: "toolStart", detail: { ...cmd, exitCode: null, proposalSequence: null, status: "started" } },
    { ...base, type: "toolResult", sequence: 2, text: "tests passed", detail: { ...cmd, exitCode: 1, proposalSequence: 1, status: "completed" } },
    { ...base, type: "toolResult", sequence: 3, detail: { ...cmd, exitCode: 0, proposalSequence: 1, status: "failed" } },
    { ...base, type: "toolResult", sequence: 4, generation: 8, text: "other generation" },
    { ...base, sequence: 5 },
  ] });
  await screen.findByText(/Already changed/);
  expect(screen.getByText(/Conflicting results/)).toBeTruthy();
  expect(screen.getByText(/Exit 1 · Results disagree/)).toBeTruthy();
  expect(screen.getByText("Exit 0")).toBeTruthy();
  expect(screen.getByText(/We can’t tell which files this touched/)).toBeTruthy();
  expect(screen.getByText(/Earlier activity is missing/)).toBeTruthy();
  expect(screen.queryByText("other generation")).toBeNull();
  expect(screen.queryByText(/for #1/)).toBeNull();
});

it("isolates evidence by turn and opens only the bound session’s receipts", async () => {
  const cli = fakeCli({});
  const shell = fakeShell();
  const host = vi.fn<WorkspaceSession>().mockResolvedValue(review);
  const base = row.events[0]!;
  const state: Conversation = { ...row, sessionRef: "bound", sequence: 2,
    messages: [...row.messages, { turn: "two", text: "Retry", skill: false }],
    events: [
      { ...base, type: "toolStart", text: "Earlier attempt", detail: { kind: "toolProposal", toolId: "same" } },
      { ...base, turn: "two", sequence: 2, type: "toolResult", detail: { kind: "toolOutcome", toolId: "same", proposalSequence: 1, status: "completed" } },
    ] };
  renderWith(inShell(<ChangeReview row={state} />, shell), cli, fakePlatform(cli, { workspaceSession: host }));
  fireEvent.click(screen.getByRole("button", { name: "Review changes" }));
  fireEvent.change(screen.getByLabelText("Review scope"), { target: { value: "two" } });
  await screen.findByText(/Codex said completed$/);
  expect(screen.queryByText("Earlier attempt")).toBeNull();
  expect(shell.openSession).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button", { name: "See what Catalyst checked" }));
  expect(shell.openSession).toHaveBeenCalledWith("bound", "receipts");
});
