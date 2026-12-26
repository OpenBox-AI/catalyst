// @vitest-environment jsdom
import { cleanup, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import type { AgentSupport } from "../../platform/types";
import { fakeCli, fakePlatform, renderWith } from "../../testing/harness";
import { StartView } from "./NewSession";
import { notSupportedText } from "./support";

afterEach(cleanup);

const incompatible = (provider: string): AgentSupport => provider === "claude-code"
  ? { provider, installed: true, version: "2.1.353", source: "external-verified", ok: false, missing: "streaming JSON input" }
  : { provider, installed: true, version: "0.172.0", source: "bundled", ok: provider === "codex", missing: provider === "codex" ? null : "source" };

it("names the missing capability, before a project is chosen, and offers an agent that works", async () => {
  const cli = fakeCli({});
  const workspaceAgentSupport = vi.fn(async (p: string) => incompatible(p));
  renderWith(<StartView rows={[]} started={vi.fn()} />, cli, fakePlatform(cli, { workspaceAgentSupport }));
  const card = await screen.findByRole("region", { name: "Claude Code 2.1.353 can’t run in the Workspace yet" });
  expect(card.textContent).toContain("Catalyst couldn’t verify support for streaming JSON input.");
  expect(card.textContent).not.toContain("verified for live sessions");
  fireEvent.click(within(card).getByRole("button", { name: "What does Catalyst check?" }));
  expect((await screen.findByRole("dialog", { name: "What does Catalyst check?" })).textContent).toContain("repeats the check when you start a session");
  fireEvent.click(screen.getByRole("button", { name: "Done" }));
  fireEvent.click(within(card).getByRole("button", { name: "Use Codex" }));
  await waitFor(() => expect(screen.queryByRole("region", { name: /can’t run in the Workspace/ })).toBeNull());
  expect(screen.getByRole("radio", { name: /^Codex/ }).getAttribute("aria-checked")).toBe("true");
});

it("distinguishes installation, source and build restrictions", () => {
  expect(notSupportedText({ provider: "muse", installed: false, ok: false }).title).toBe("Muse Code isn’t ready for the Workspace");
  expect(notSupportedText({ provider: "codex", installed: false, ok: false, missing: "trial" }).title)
    .toBe("Live Workspace chats are unavailable");
  expect(notSupportedText({ provider: "muse", installed: true, ok: false, missing: "source" }).body)
    .toContain("supported installation of Muse Code");
});
