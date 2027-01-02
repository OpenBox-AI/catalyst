// @vitest-environment jsdom
import { act, cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import type { WorkspaceReply, WorkspaceSession } from "../../platform/workspace";
import { fakeCli, fakePlatform, renderWith } from "../../testing/harness";
import { toolName } from "../../ui/parts";
import NewSession, { MODE_TEXT, StartView, SUGGESTIONS } from "./NewSession";
import { requestStart, takeStartRequest } from "./start-request";

afterEach(cleanup);

it("ignores a late inspection, keeps the folder on cancellation and requires billing consent", async () => {
  let resolve!: (reply: WorkspaceReply) => void;
  const late = new Promise<WorkspaceReply>(done => { resolve = done; });
  const folder = { kind: "project", path: "/app", project: "key" } as const;
  const disclosure = { kind: "disclosure", path: "/app", ticket: "abc", account: "Test", apiBilling: true, signIn: false, resume: false } as const;
  const host = vi.fn<WorkspaceSession>().mockResolvedValueOnce(folder).mockReturnValueOnce(late)
    .mockResolvedValueOnce({ ...disclosure, provider: "codex" }).mockResolvedValueOnce({ kind: "cancelled" })
    .mockResolvedValueOnce({ kind: "unsupported", reason: "busy" });
  const cli = fakeCli({});
  const started = vi.fn();
  renderWith(<NewSession rows={[]} started={started} close={vi.fn()} />, cli, fakePlatform(cli, { workspaceSession: host }));
  const pick = screen.getByText("Choose folder…");
  fireEvent.click(pick);
  await waitFor(() => expect(host).toHaveBeenCalledTimes(2));
  fireEvent.click(screen.getByRole("radio", { name: /Codex/ }));
  await screen.findByRole("checkbox");
  await act(async () => resolve({ kind: "unsupported", reason: "unknownBilling" }));
  fireEvent.click(pick);
  await waitFor(() => expect(pick.hasAttribute("disabled")).toBe(false));
  const button = screen.getByText("Start chat");
  expect(button.hasAttribute("disabled")).toBe(true);
  fireEvent.click(screen.getByRole("checkbox"));
  fireEvent.change(screen.getByLabelText("First message (optional)"), { target: { value: "Hello" } });
  fireEvent.click(button);
  await screen.findByText(/agent is busy/);
  expect(host).toHaveBeenLastCalledWith(expect.objectContaining({ action: "start", ticket: "abc", consent: true }));
  expect(started).not.toHaveBeenCalled();
  expect((screen.getByLabelText("First message (optional)") as HTMLTextAreaElement).value).toBe("Hello");
});

const selected = { kind: "project", project: "key", path: "/project" } as const;
const info = { kind: "disclosure", path: "/project", ticket: "test", account: "Team", provider: "claude-code", apiBilling: false, signIn: false, resume: false } as const;

async function openModes(host: WorkspaceSession) {
  const cli = fakeCli({});
  const started = vi.fn();
  renderWith(<NewSession rows={[]} started={started} close={vi.fn()} />, cli, fakePlatform(cli, { workspaceSession: host }));
  fireEvent.click(screen.getByText("Choose folder…"));
  await screen.findByText(/Team ·/);
  return started;
}

it("offers only Make changes when the host provides no restricted modes", async () => {
  const host = vi.fn<WorkspaceSession>().mockResolvedValue({ kind: "closed" }).mockResolvedValueOnce(selected).mockResolvedValueOnce(info)
    .mockResolvedValueOnce({ kind: "started", run: "live", generation: 1 });
  const started = await openModes(host);
  expect(screen.getByRole("radio", { name: "Make changes" }).getAttribute("aria-checked")).toBe("true");
  for (const name of ["Ask", "Plan only"]) expect(screen.getByRole("radio", { name }).hasAttribute("disabled")).toBe(true);
  expect(screen.getByText(/Catalyst can’t limit this agent’s actions in this mode/)).toBeTruthy();
  fireEvent.click(screen.getByText("Start chat"));
  await waitFor(() => expect(started).toHaveBeenCalledWith("live"));
  expect(host.mock.calls[2]![0]).not.toHaveProperty("mode");
});

it.each(["ask", "plan"] as const)("starts %s only after disclosure and mode confirmation", async mode => {
  const host = vi.fn<WorkspaceSession>().mockResolvedValue({ kind: "closed" }).mockResolvedValueOnce(selected).mockResolvedValueOnce({ ...info, modes: [mode] })
    .mockResolvedValueOnce({ kind: "started", run: "live", generation: 1, mode });
  const started = await openModes(host);
  fireEvent.click(screen.getByRole("radio", { name: mode === "ask" ? "Ask" : "Plan only" }));
  fireEvent.click(screen.getByText("Start chat"));
  await waitFor(() => expect(started).toHaveBeenCalledWith("live"));
  expect(host).toHaveBeenLastCalledWith(expect.objectContaining({ action: "start", mode }));
});

it("never downgrades an unconfirmed plan request into an execution message", async () => {
  const host = vi.fn<WorkspaceSession>().mockResolvedValue({ kind: "closed" }).mockResolvedValueOnce(selected).mockResolvedValueOnce({ ...info, modes: ["plan"] })
    .mockResolvedValueOnce({ kind: "started", run: "wrong", generation: 3 }).mockResolvedValueOnce({ kind: "closed" });
  const started = await openModes(host);
  fireEvent.click(screen.getByRole("radio", { name: "Plan only" }));
  fireEvent.change(screen.getByLabelText("First message (optional)"), { target: { value: "Propose a change" } });
  fireEvent.click(screen.getByText("Start chat"));
  await screen.findByText(/didn’t switch to Plan only, so your message wasn’t sent/);
  expect(host.mock.calls.map(([request]) => request.action)).toEqual(["pickProject", "inspect", "start", "close"]);
  expect(started).not.toHaveBeenCalled();
});

it.each(["claude-code", "codex", "muse"] as const)("checks @ words before %s starts", async provider => {
  const host = vi.fn<WorkspaceSession>().mockImplementation(async request => {
    switch (request.action) {
      case "pickProject": return selected;
      case "inspect": return { ...info, provider: request.provider };
      case "checkFiles": return { kind: "files", present: request.paths.map(path => path === "README.md") };
      case "previewFile": return { kind: "context", text: "Read me" };
      case "start": return { kind: "started", run: "live", generation: 1 };
      case "send": return { kind: "accepted", turn: request.id };
      default: return { kind: "closed" };
    }
  });
  const sent = (action: string) => host.mock.calls.map(([request]) => request).filter(request => request.action === action);
  const started = await openModes(host);
  fireEvent.click(screen.getByRole("radio", { name: toolName(provider) }));
  const message = screen.getByLabelText<HTMLTextAreaElement>("First message (optional)");
  const start = screen.getByRole<HTMLButtonElement>("button", { name: "Start chat" });
  await waitFor(() => expect(start.disabled).toBe(false));
  fireEvent.change(message, { target: { value: "Check @README.md" } });
  // Pressed before the check behind the editor ran.
  fireEvent.click(start);
  await screen.findByText(/README.md is a file in this project/);
  expect(sent("start")).toHaveLength(0);
  fireEvent.click(await screen.findByRole("button", { name: "Preview @README.md" }));
  await screen.findByRole("button", { name: "@README.md" });
  expect(message.value).toBe("Check");
  fireEvent.change(message, { target: { value: "Update @types/node" } });
  fireEvent.click(start);
  await waitFor(() => expect(started).toHaveBeenCalledWith("live"));
  expect(sent("send")).toEqual([expect.objectContaining({ text: "Update @types/node", attachments: [expect.objectContaining({ name: "@README.md", data: "Read me" })] })]);
});

it("drops a previewed file when another project is chosen", async () => {
  const other = { ...selected, project: "other", path: "/other" };
  let picks = 0;
  const host = vi.fn<WorkspaceSession>().mockImplementation(async request => {
    switch (request.action) {
      case "pickProject": return picks++ ? other : selected;
      case "inspect": return { ...info, path: request.project === "other" ? "/other" : info.path };
      case "checkFiles": return { kind: "files", present: request.paths.map(() => true) };
      case "previewFile": return { kind: "context", text: "Read me" };
      default: return { kind: "closed" };
    }
  });
  await openModes(host);
  fireEvent.change(screen.getByLabelText("First message (optional)"), { target: { value: "Check @README.md" } });
  fireEvent.click(await screen.findByRole("button", { name: "Preview @README.md" }));
  await screen.findByRole("button", { name: "@README.md" });
  fireEvent.click(screen.getByRole("button", { name: /Choose (another )?folder|Other folder/i }));
  await screen.findByRole("radio", { name: "other" });
  await waitFor(() => expect(screen.queryByRole("button", { name: "@README.md" })).toBeNull());
});

it("lays out the dialog as Project, Coding agent, Mode and an optional first message", async () => {
  const host = vi.fn<WorkspaceSession>().mockResolvedValue({ kind: "closed" });
  const cli = fakeCli({});
  renderWith(<NewSession rows={[]} started={vi.fn()} close={vi.fn()} />, cli, fakePlatform(cli, { workspaceSession: host }));
  expect(screen.getByRole("dialog", { name: "New chat" })).toBeTruthy();
  for (const label of ["Project", "Coding agent", "Mode", "First message (optional)"]) expect(screen.getAllByText(label).length).toBeGreaterThan(0);
  expect(screen.getByRole("radiogroup", { name: "Mode" })).toBeTruthy();
  expect(screen.getByText(MODE_TEXT.execute)).toBeTruthy();
  expect(screen.getByRole("button", { name: "Cancel" })).toBeTruthy();
});

it("starts from the Workspace's start view, checking the agent only once the developer begins", async () => {
  const host = vi.fn<WorkspaceSession>().mockResolvedValue({ kind: "closed" }).mockResolvedValueOnce(selected).mockResolvedValueOnce(info)
    .mockResolvedValueOnce({ kind: "started", run: "live", generation: 1 });
  const cli = fakeCli({});
  const started = vi.fn();
  const row = { session_id: "s", session_ref: "sref1_" + "a".repeat(64), tool: "codex", project_root: "/project", updated_at: "2026-12-17T01:00:00Z",
    goal: { text: "x", status: "active", revision: 1 }, active_constraints: 0, pending_extraction: false, pending_question: false };
  renderWith(<StartView rows={[row]} started={started} />, cli, fakePlatform(cli, { workspaceSession: host }));
  expect(screen.getByRole("heading", { name: "Start a new chat" })).toBeTruthy();
  expect(host).not.toHaveBeenCalled();
  const send = screen.getByRole("button", { name: "Send" });
  expect(send.hasAttribute("disabled")).toBe(true);
  fireEvent.pointerDown(screen.getByRole("button", { name: SUGGESTIONS[0]! }));
  fireEvent.click(screen.getByRole("button", { name: SUGGESTIONS[0]! }));
  expect((screen.getByLabelText("Message") as HTMLTextAreaElement).value).toBe(SUGGESTIONS[0]);
  await screen.findByText(/Signed in to Team/);
  await waitFor(() => expect(send.hasAttribute("disabled")).toBe(false));
  fireEvent.click(send);
  await waitFor(() => expect(started).toHaveBeenCalledWith("live"));
  expect(host.mock.calls.slice(0, 3).map(([request]) => request.action)).toEqual(["selectProject", "inspect", "start"]);
});

it("opens from Open {agent} elsewhere in the app with that agent chosen and the first prompt written, unsent", async () => {
  const host = vi.fn<WorkspaceSession>().mockResolvedValue({ kind: "closed" });
  const cli = fakeCli({});
  requestStart({ provider: "codex", text: SUGGESTIONS[0]! });
  renderWith(<StartView rows={[]} started={vi.fn()} />, cli, fakePlatform(cli, { workspaceSession: host }));
  expect((screen.getByLabelText("Message") as HTMLTextAreaElement).value).toBe(SUGGESTIONS[0]);
  expect(screen.getByRole("radio", { name: "Codex" }).getAttribute("aria-checked")).toBe("true");
  // Arriving from Open, nothing is chosen for you: the project is the first step, and Send waits for it.
  expect(screen.getByRole("region", { name: "Step 1: Project" }).getAttribute("data-step-state")).toBe("current");
  expect(screen.getByRole("region", { name: "Step 3: Message" }).getAttribute("data-step-state")).toBe("waiting");
  expect(screen.getByText("Choose a project, then send it. Nothing runs until you do.")).toBeTruthy();
  expect(screen.getByRole("button", { name: "Send" }).hasAttribute("disabled")).toBe(true);
  // The request is used once: the next visit starts blank.
  expect(takeStartRequest()).toBeNull();
  // Nothing runs until the developer picks the project and sends.
  expect(host.mock.calls.map(([request]) => request.action)).not.toContain("start");
});

it("arriving from Open with recent projects still chooses none, and a later visit starts from the last one", () => {
  const cli = fakeCli({});
  const row = { session_id: "s", session_ref: "sref1_" + "c".repeat(64), tool: "codex", project_root: "/project", updated_at: "2026-12-17T01:00:00Z",
    goal: { text: "x", status: "active", revision: 1 }, active_constraints: 0, pending_extraction: false, pending_question: false };
  requestStart({ provider: "claude-code", text: SUGGESTIONS[0]! });
  const first = renderWith(<StartView rows={[row]} started={vi.fn()} />, cli, fakePlatform(cli, {}));
  expect(screen.getByRole("region", { name: "Step 1: Project" }).getAttribute("data-step-state")).toBe("current");
  expect(screen.getByRole("radiogroup", { name: "Recent projects" })).toBeTruthy();
  first.unmount();
  renderWith(<StartView rows={[row]} started={vi.fn()} />, cli, fakePlatform(cli, {}));
  const project = screen.getByRole("region", { name: "Step 1: Project" });
  expect(project.getAttribute("data-step-state")).toBe("done");
  expect(project.textContent).toContain("/project");
  fireEvent.click(within(project).getByRole("button", { name: "Change" }));
  expect(screen.getByRole("button", { name: "Use this folder" })).toBeTruthy();
});
