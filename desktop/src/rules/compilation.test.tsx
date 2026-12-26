// @vitest-environment jsdom
import { act, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { AppProvider, useApp } from "../app-context";
import { type CliTransport } from "../cli/bridge";
import { checkedBridge } from "../testing/allow-list";
import { ev, fakeCli, fakePlatform, renderWith } from "../testing/harness";
import { CompilationStatus } from "./CompilationStatus";

const recoveredFile = { file: "/r/.openbox/constraints.yaml", compiled: ["first-rule"], failed: ["second-rule: request timed out; retry compilation"], cancelled: ["third-rule"], remaining_unchecked: 2 };

function Panel() {
  const { compilation } = useApp();
  return <>
    <button onClick={() => void compilation.start("/r")}>Start recovery</button>
    <output data-testid="revision">{compilation.revision}</output>
    <CompilationStatus operation={compilation} />
  </>;
}
function Navigation() {
  const [visible, setVisible] = useState(true);
  return <><button onClick={() => setVisible(v => !v)}>Navigate</button>{visible && <Panel />}</>;
}

function controlledCompilation() {
  let finish!: () => void;
  const gate = new Promise<void>(resolve => { finish = resolve; });
  let cancelled = false;
  const run = vi.fn<CliTransport["run"]>(async (_args, _stdin, onLine, signal) => {
    onLine(ev("compilation", { id: "second-rule", model: "selected-model", progress: { state: "retry_wait", attempt: 1, max_attempts: 3 } }));
    signal?.addEventListener("abort", () => { cancelled = true; finish(); }, { once: true });
    await gate;
    onLine(ev("result", { ok: false, kind: "rule_compilation", cancelled, files: [recoveredFile] }));
    return { code: 1, stderr: "" };
  });
  const bridge = checkedBridge({ run });
  return { run, bridge, finish, isCancelled: () => cancelled };
}

describe("rule compilation recovery", () => {
  it("retains partial results when cancellation finishes and prevents duplicate starts", async () => {
    const cli = controlledCompilation();
    render(<AppProvider runCli={cli.bridge.runCli} platform={fakePlatform(fakeCli({}))}><Panel /></AppProvider>);
    fireEvent.click(screen.getByRole("button", { name: "Start recovery" }));
    fireEvent.click(screen.getByRole("button", { name: "Start recovery" }));
    await screen.findByText(/second-rule/);
    expect(cli.run).toHaveBeenCalledTimes(1);
    expect(cli.run.mock.calls[0]?.[0]).toEqual(["rules", "compile", "--all", "--repo", "/r"]);
    expect(screen.getByText("Model: selected-model")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Stop checking rules" }));
    expect(await screen.findByText("1 checked · 2 rules still to check · Cancelled")).toBeTruthy();
    expect(cli.isCancelled()).toBe(true);
    expect(screen.getByText("1 cancelled. Completed checks were kept.")).toBeTruthy();
    expect(screen.getByText(recoveredFile.failed[0] as string)).toBeTruthy();
    expect(screen.getByTestId("revision").textContent).toBe("1");
    expect(screen.queryByRole("button", { name: "Stop checking rules" })).toBeNull();
  });

  it("keeps an operation alive across navigation and restores its completed result", async () => {
    const cli = controlledCompilation();
    render(<AppProvider runCli={cli.bridge.runCli} platform={fakePlatform(fakeCli({}))}><Navigation /></AppProvider>);
    fireEvent.click(screen.getByRole("button", { name: "Start recovery" }));
    await screen.findByText(/second-rule/);
    fireEvent.click(screen.getByRole("button", { name: "Navigate" }));
    expect(screen.queryByText("Restoring rules")).toBeNull();
    expect(cli.isCancelled()).toBe(false);
    await act(async () => { cli.finish(); });
    fireEvent.click(screen.getByRole("button", { name: "Navigate" }));
    expect(await screen.findByText("1 checked · 2 rules still to check")).toBeTruthy();
    expect(screen.getByText(recoveredFile.failed[0] as string)).toBeTruthy();
    expect(cli.run).toHaveBeenCalledTimes(1);
  });

  it("cancels its owned process when the app session unmounts", async () => {
    const cli = controlledCompilation();
    const view = render(<AppProvider runCli={cli.bridge.runCli} platform={fakePlatform(fakeCli({}))}><Panel /></AppProvider>);
    fireEvent.click(screen.getByRole("button", { name: "Start recovery" }));
    await screen.findByText(/second-rule/);
    await act(async () => { view.unmount(); });
    expect(cli.isCancelled()).toBe(true);
  });

  it("shows an upgrade action for a CLI without structured recovery results", async () => {
    const cli = fakeCli({ "rules compile --all --repo /r": { lines: [ev("result", { ok: true })] } });
    renderWith(<Panel />, cli);
    fireEvent.click(screen.getByRole("button", { name: "Start recovery" }));
    expect((await screen.findByRole("alert")).textContent).toBe("Update Catalyst to restore rules.");
  });

  it("shows the actual compilation error and allows a new attempt", async () => {
    const cli = fakeCli({ "rules compile --all --repo /r": [
      { lines: [], code: 1, stderr: "Select a default model in Settings before retrying." },
      { lines: [ev("result", { ok: true, kind: "rule_compilation", files: [{ file: "/r/.openbox/constraints.yaml", compiled: ["first-rule"], remaining_unchecked: 0 }] })] },
    ] });
    renderWith(<Panel />, cli);
    fireEvent.click(screen.getByRole("button", { name: "Start recovery" }));
    expect((await screen.findByRole("alert")).textContent).toBe("Select a default model in Settings before retrying.");
    fireEvent.click(screen.getByRole("button", { name: "Start recovery" }));
    await screen.findByText("1 checked · 0 rules still to check");
    expect(screen.queryByRole("alert")).toBeNull();
    await waitFor(() => expect(screen.getByTestId("revision").textContent).toBe("2"));
  });
});
