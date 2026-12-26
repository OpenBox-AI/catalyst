// @vitest-environment jsdom
import { fireEvent, screen, waitFor } from "@testing-library/react";
import { expect, it, vi } from "vitest";
import type { BackupTransfer } from "../platform/types";
import { STATUS, doc, fail, fakeCli, fakePlatform, ok, renderWith } from "../testing/harness";
import { RestoredSetupChoices } from "./RestoredSetupChoices";

const claude = { provider: "claude-code", changes: { content_capture: true, "local_constraints.enabled": false } };
const codex = { provider: "codex", changes: { finops: false } };

function start(governed: boolean, settingReply = ok()) {
  const cli = fakeCli({
    "status --summary": { lines: [doc({
      ...STATUS, tools: [
        { provider: "claude-code", installed: true, selected: governed, governed },
        { provider: "codex", installed: true, selected: false, governed: false },
      ],
    })] },
    "config set": settingReply,
  });
  const transfer: BackupTransfer = {
    status: vi.fn().mockResolvedValue({ historyAvailable: true, recoveryRequired: false, setupChoices: [claude, codex] }),
    recover: vi.fn(), choose: vi.fn(), export: vi.fn(), preview: vi.fn(), apply: vi.fn(), cancel: vi.fn(),
  };
  renderWith(<RestoredSetupChoices />, cli, fakePlatform(cli, { backupTransfer: transfer }));
  return cli;
}

it("reviews saved settings without writing and applies only the explicitly chosen connected provider", async () => {
  const cli = start(true);
  const apply = await screen.findByRole<HTMLButtonElement>("button", { name: "Apply Claude Code preferences" });
  await waitFor(() => expect(apply.disabled).toBe(false));
  expect(screen.getByText("Send prompts and command text")).toBeTruthy();
  expect(screen.getAllByText(/If you’re connected to an organization, they’re also sent to OpenBox/)).toHaveLength(1);
  expect(screen.getByText("Local rule checks")).toBeTruthy();
  expect((screen.getByRole("button", { name: "Apply Codex preferences" }) as HTMLButtonElement).disabled).toBe(true);
  expect(cli.argsOf()).not.toContain("config set");
  fireEvent.click(apply);
  expect(await screen.findByText("Claude Code preferences applied.")).toBeTruthy();
  expect(cli.calls.filter((call) => call.args.join(" ") === "config set").map((call) => JSON.parse(call.stdin!))).toEqual([claude]);
});

it("leaves preferences unapplied when normal protection confirmation is declined", async () => {
  const cli = start(true, fail("not_confirmed", "Approval canceled."));
  const apply = await screen.findByRole<HTMLButtonElement>("button", { name: "Apply Claude Code preferences" });
  await waitFor(() => expect(apply.disabled).toBe(false));
  fireEvent.click(apply);
  expect(await screen.findByText("Approval canceled.")).toBeTruthy();
  expect(cli.argsOf().filter((call) => call === "config set")).toHaveLength(1);
  expect(screen.queryByText("Claude Code preferences applied.")).toBeNull();
});
