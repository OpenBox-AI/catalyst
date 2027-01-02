// @vitest-environment jsdom
import { useState } from "react";
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import Composer, { submission, type Draft } from "./Composer";
import { edit, tokens, type Catalog } from "./command-picker";

afterEach(cleanup);
const skill = { id: "one", label: "lint", description: "Check source", trigger: "$" as const, enabled: true, source: "repo", hint: "" };
const catalog: Catalog = { kind: "catalog", project: "root", provider: "codex", revision: "r1", entries: [
  skill, { ...skill, id: "two", label: "test", source: "user" },
  { ...skill, id: "three", label: "off", enabled: false },
  { ...skill, trigger: "/", id: "four", label: "compact" },
] };

function setup(initial = false) {
  const send = vi.fn();
  function Harness() {
    const [draft, change] = useState<Draft>({ text: "" });
    return <Composer provider="codex" catalog={initial ? undefined : catalog} initial={initial}
      draft={draft} onChange={change} onSend={() => send(submission(draft, catalog))} />;
  }
  render(<Harness />);
  const area = screen.getByRole<HTMLTextAreaElement>("textbox");
  area.focus();
  const type = (value: string, pos = value.length) =>
    fireEvent.change(area, { target: { value, selectionStart: pos, selectionEnd: pos } });
  const key = (key: string, shiftKey = false) => fireEvent.keyDown(area, { key, shiftKey });
  return { send, area, type, key };
}

it("inserts the highlighted skill by description, keeps surrounding text and sends the selection once", () => {
  const { area, type, key, send } = setup();
  type("Run $check here", 10);
  expect(screen.getByText("Project")).toBeTruthy();
  expect(screen.getByText("Personal")).toBeTruthy();
  key("ArrowUp");
  expect(screen.getByRole("option", { selected: true }).textContent).toContain("$test");
  key("Tab");
  expect(area.value).toBe("Run $test here");
  expect(area.selectionStart).toBe(10);
  expect(send).not.toHaveBeenCalled();
  key("Enter");
  expect(send.mock.calls).toEqual([[{ text: "Run here", entry: "two", revision: "r1" }]]);
});

it("dismisses only the picker, blocks unknown or disabled commands, and accepts pointer selection", () => {
  const { area, type, key, send } = setup();
  type("/none");
  expect(screen.getByText("No matching commands or skills")).toBeTruthy();
  expect(key("Escape")).toBe(false);
  expect(screen.queryByRole("listbox")).toBeNull();
  key("Enter");
  type("$off");
  fireEvent.click(screen.getByRole("option"));
  expect(area.value).toBe("$off");
  key("Enter");
  type("/");
  fireEvent.click(screen.getByRole("option"));
  expect(document.activeElement).toBe(area);
  expect(area.value).toBe("/compact ");
  expect(send).not.toHaveBeenCalled();
  key("Enter");
  expect(send).toHaveBeenCalledWith({ text: "", entry: "four", revision: "r1" });
});

it("waits through composition and leaves Shift+Enter to the textarea", () => {
  const { area, type, key, send } = setup();
  type("hello");
  fireEvent.compositionStart(area);
  key("Enter");
  fireEvent.compositionEnd(area);
  fireEvent.keyDown(area, { key: "Enter", keyCode: 229 });
  expect(key("Enter", true)).toBe(true);
  expect(send).not.toHaveBeenCalled();
  key("Enter");
  expect(send).toHaveBeenCalledOnce();
});

it("supports a blank first message without claiming discovery", () => {
  const { type, key, send } = setup(true);
  expect(screen.queryByRole("button", { name: "Send" })).toBeNull();
  expect(screen.getByRole("button", { name: "Attach files" })).toBeTruthy();
  expect(screen.getByRole("button", { name: "Select files from folder" })).toBeTruthy();
  // The hint sits on "/ commands" itself, not as a line under the message.
  expect(screen.getByRole("button", { name: "/ commands" }).getAttribute("title")).toMatch(/Start with an empty message/);
  key("Enter");
  type("$lint");
  key("Enter");
  expect(send).toHaveBeenCalledOnce();
  expect(screen.getByText(/Clear the message/)).toBeTruthy();
});

it("preserves literal text and only offers dollar skills in Codex", () => {
  for (const text of ["/tmp/file", "C:\\Users\\test", "go https://a/b", "$4.95", "foo$bar", "a /cmd", "```sh\n$lint\n```", "~~~\n$lint"]) {
    expect(submission({ text }, catalog)).toEqual({ text });
  }
  expect(tokens("/plugin:review.code", "claude-code")[0]?.label).toBe("plugin:review.code");
  expect(tokens("$lint", "claude-code")).toEqual([]);
  expect(tokens("/review", "muse")).toHaveLength(1);
});

it("revalidates identity and refuses stale, multiple, ambiguous or edited choices", () => {
  const d = { text: "$lint ", selection: { start: 0, end: 5, revision: "r1", entry: "one" } };
  expect(submission(edit(d, "Run $lint "), catalog)).toEqual({ text: "Run ", entry: "one", revision: "r1" });
  expect(submission(d, { ...catalog, revision: "r2" })).toHaveProperty("error");
  expect(submission(d, { ...catalog, entries: [skill, { ...skill, id: "new" }] })).toHaveProperty("error");
  expect(submission(edit(d, "$test "), catalog)).toHaveProperty("error");
  expect(submission(edit(d, "$lint $test"), catalog)).toHaveProperty("error");
});

it("pastes and removes local evidence while preserving the draft", async () => {
  const { area, type } = setup();
  type("Diagnose");
  fireEvent.paste(area, { clipboardData: { files: [new File(["failed test"], "build.log")] } });
  const remove = await screen.findByRole("button", { name: "Remove build.log" });
  expect(area.value).toBe("Diagnose");
  type("Diagnose this");
  fireEvent.click(screen.getByRole("button", { name: "build.log" }));
  expect(screen.getByText("failed test")).toBeTruthy();
  fireEvent.click(remove);
  expect(screen.queryByText("failed test")).toBeNull();
  expect(area.value).toBe("Diagnose this");
});

it("accepts dropped text as a standalone attachment and refuses a command combination", async () => {
  const { area, type, key, send } = setup();
  fireEvent.drop(area, { dataTransfer: { files: [new File(["content"], "note.txt")] } });
  await screen.findByText("note.txt");
  key("Enter");
  expect(send).toHaveBeenCalledOnce();
  type("/compact");
  key("Enter");
  key("Enter");
  expect(send).toHaveBeenCalledOnce();
  expect(screen.getByText(/Send attachments separately/)).toBeTruthy();
});

it("keeps a project reference local until the exact selected lines have been reviewed", async () => {
  const read = vi.fn().mockResolvedValue("selected");
  const send = vi.fn();
  const check = vi.fn().mockResolvedValue({ kind: "files", present: [true] });
  function Harness() {
    const [draft, change] = useState<Draft>({ text: "Check @src/main.rs:3-5" });
    return <Composer provider="muse" draft={draft} onChange={change} onSend={() => send(draft)} readContext={read} checkFiles={check} />;
  }
  render(<Harness />);
  const button = screen.getByRole("button", { name: "Send" });
  const preview = await screen.findByRole("button", { name: /Preview @src/ });
  fireEvent.click(button);
  expect(send).not.toHaveBeenCalled();
  fireEvent.click(preview);
  fireEvent.click(await screen.findByRole("button", { name: "@src/main.rs:3-5" }));
  await screen.findByText("selected");
  expect(read).toHaveBeenCalledWith("src/main.rs", 3, 5);
  fireEvent.click(button);
  expect(send).toHaveBeenCalledWith(expect.objectContaining({ text: "Check", attachments: [
    { name: "@src/main.rs:3-5", mime: "text/plain", data: "selected" },
  ] }));
});

it("sends words that name no project file, and remembers a choice until the mention changes", async () => {
  const send = vi.fn();
  const check = vi.fn(async (paths: string[]) => ({ kind: "files" as const, present: paths.map(path => path === "README.md") }));
  function Harness() {
    const [draft, change] = useState<Draft>({ text: "" });
    return <Composer provider="codex" draft={draft} onChange={change} onSend={() => send(draft)} readContext={vi.fn()} checkFiles={check} />;
  }
  render(<Harness />);
  const area = screen.getByRole<HTMLTextAreaElement>("textbox");
  const type = (value: string) => fireEvent.change(area, { target: { value } });
  const keep = () => screen.queryByRole("button", { name: "Keep @ mentions as text" });
  type("Update @types/node, then @Injectable().");
  await waitFor(() => expect(check).toHaveBeenCalledWith(["types/node", "Injectable()"]));
  await Promise.resolve();
  expect(keep()).toBeNull();
  fireEvent.keyDown(area, { key: "Enter" });
  expect(send).toHaveBeenCalledOnce();

  type("Check @README.md.");
  fireEvent.click(await screen.findByRole("button", { name: "Keep @ mentions as text" }));
  type("Please check @README.md. Then @types/node");
  await waitFor(() => expect(check).toHaveBeenLastCalledWith(["types/node"]));
  expect(keep()).toBeNull();
  type("Please check @README.md:1-2");
  await screen.findByRole("button", { name: "Preview @README.md:1-2" });
  type("Please check @READ.md:1-2");
  await screen.findByText(/READ.md wasn’t found in this project/);
  expect(screen.getByRole<HTMLButtonElement>("button", { name: "Send" }).disabled).toBe(true);
  fireEvent.click(keep()!);
  fireEvent.keyDown(area, { key: "Enter" });
  expect(send).toHaveBeenCalledTimes(2);
});

it("starts a command from the / commands button in an empty message", () => {
  const { area } = setup();
  fireEvent.click(screen.getByRole("button", { name: "/ commands" }));
  expect(area.value).toBe("/");
  expect(screen.getByRole("listbox", { name: "Commands and skills" })).toBeTruthy();
});
