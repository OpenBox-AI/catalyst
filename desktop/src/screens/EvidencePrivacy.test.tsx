// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import type { StatusDoc } from "../cli/types";
import { STATUS, doc, fakeCli, renderWith } from "../testing/harness";
import EvidencePrivacy from "./EvidencePrivacy";

const retention = (preservation: boolean) => ({
  retain_days: 7, window_basis: "utc_calendar_days", estimated_cutoff: "2026-11-09T00:00:00Z", body_cap_bytes: 524288,
  soft_limit_bytes: 1073741824, store_bytes: 52428800, size_pressure: "within_budget", availability: "present", preservation_available: preservation,
});
const status = (preservation = false): StatusDoc => ({
  ...STATUS,
  mode: "cloud",
  retention: retention(preservation),
  tools: [
    { provider: "claude-code", installed: true, selected: true, governed: true, capture: { state: "enabled" } },
    { provider: "codex", installed: true, selected: true, governed: true, capture: { state: "disabled" } },
    { provider: "muse", installed: true, selected: false, governed: false, capture: { state: "enabled" } },
  ],
});

describe("What leaves this Mac", () => {
  it("has one row per selected agent saying what is sent, and each row opens that agent's tab", () => {
    const onOpen = vi.fn();
    renderWith(<EvidencePrivacy status={status()} onOpen={onOpen} />, fakeCli({}));
    const card = screen.getByRole("region", { name: "What leaves this Mac" });
    const rows = within(card).getAllByRole("button");
    expect(rows.map((r) => r.textContent)).toEqual([
      "Claude CodePrompts and command text, secrets removedContent",
      "CodexTimes and file names onlyBasic",
    ]);
    fireEvent.click(rows[1]!);
    expect(onOpen).toHaveBeenCalledWith("codex");
    fireEvent.keyDown(rows[0]!, { key: "Enter" });
    expect(onOpen).toHaveBeenLastCalledWith("claude-code");
    // The retention figures and the model-processing note are gone: they were information, not a control.
    expect(screen.queryByText(/Kept for 7 days/)).toBeNull();
    expect(screen.queryByText(/your model provider/)).toBeNull();
  });

  it("says plainly when it cannot tell what an agent sends", () => {
    const unknown = { ...status(), tools: [{ provider: "codex", installed: true, selected: true, governed: true }] };
    renderWith(<EvidencePrivacy status={unknown} onOpen={() => undefined} />, fakeCli({}));
    expect(within(screen.getByRole("button", { name: /Codex/ })).getByText("Unknown")).toBeTruthy();
  });

  it("lists saved evidence only where this build can keep it, and only once something is saved", async () => {
    const list = { mode: "list", session_ref: "", budget_bytes: 1073741824, used_bytes: 1024, unavailable: [], items: [] as unknown[] };
    const item = { id: "e1", session_ref: "s1", source_kind: "activity", source_id: "activity1", saved_at: "2026-11-16T00:00:00Z", completeness: "complete", bytes: 1024 };
    const first = renderWith(<EvidencePrivacy status={status(false)} onOpen={() => undefined} />, fakeCli({}));
    expect(screen.queryByRole("region", { name: "Saved copies" })).toBeNull();
    first.unmount();
    const empty = fakeCli({ "evidence list": { lines: [doc(list)] } });
    const second = renderWith(<EvidencePrivacy status={status(true)} onOpen={() => undefined} />, empty);
    await waitFor(() => expect(empty.argsOf()).toContain("evidence list"));
    expect(screen.queryByRole("region", { name: "Saved copies" })).toBeNull();
    second.unmount();
    renderWith(<EvidencePrivacy status={status(true)} onOpen={() => undefined} />, fakeCli({ "evidence list": { lines: [doc({ ...list, items: [item] })] } }));
    expect(await screen.findByRole("region", { name: "Saved copies" })).toBeTruthy();
  });
});
