// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { doc, fail, fakeCli, renderWith } from "../testing/harness";
import { ArchiveBrowser, PreserveEvidence } from "./EvidenceArchive";
const scope = `sref1_${"a".repeat(64)}`;
const id = `ar1_${"a".repeat(64)}_${"b".repeat(48)}`;
const bundle = { schema_version: 1, id, session_ref: scope, source_kind: "activity", source_id: "activity1", saved_at: "2026-11-16T00:00:00Z", completeness: "partial", missing_parts: ["Output was truncated."], data: { test: "failed", path: "/do/not/open" } };
const list = { mode: "list", session_ref: "", budget_bytes: 1073741824, used_bytes: 1024, unavailable: [], items: [{ ...bundle, bytes: 1024 }] };
describe("preserved evidence", () => {
  it("shows budget before an explicit save and prevents duplicate submissions", async () => {
    const cli = fakeCli({ "evidence list": [{ lines: [doc({ ...list, session_ref: scope })] }, { lines: [doc({ ...list, session_ref: scope, used_bytes: 2097152 })] }], "evidence preserve": { lines: [doc({ mode: "preserve", session_ref: scope, bundle })] } });
    const release = cli.hold("evidence preserve");
    renderWith(<PreserveEvidence sessionRef={scope} snapshot="snapshot1" activityId="activity1" />, cli);
    expect(await screen.findByText(/Kept until you delete it/)).toBeTruthy();
    expect(cli.argsOf()).not.toContain("evidence preserve");
    const button = screen.getByRole("button", { name: "Preserve evidence" });
    act(() => { button.click(); button.click(); });
    await waitFor(() => expect(cli.argsOf().filter((args) => args === "evidence preserve")).toHaveLength(1));
    await act(async () => release());
    expect(await screen.findByText(/Saved with missing parts/)).toBeTruthy();
    expect(await screen.findByText(/2.0 MiB of/)).toBeTruthy();
    const call = cli.calls.find((call) => call.args.join(" ") === "evidence preserve");
    expect(JSON.parse(call?.stdin ?? "{}")).toEqual({ session_ref: scope, snapshot: "snapshot1", activity_id: "activity1" });
  });
  it("reads saved content and deletes only after confirmation with exact scope", async () => {
    const cli = fakeCli({ "evidence list": { lines: [doc(list)] }, "evidence show": { lines: [doc({ mode: "show", session_ref: scope, bundle })] }, "evidence delete": { lines: [doc({ mode: "delete", session_ref: scope, deleted: true, id })] } });
    renderWith(<ArchiveBrowser />, cli);
    fireEvent.click(await screen.findByRole("button", { name: "Read saved evidence" }));
    expect(await screen.findByText(/Output was truncated/)).toBeTruthy();
    expect(screen.getByText(/do\/not\/open/).tagName).toBe("PRE");
    fireEvent.click(screen.getByRole("button", { name: "Delete saved evidence" }));
    expect(cli.argsOf()).not.toContain("evidence delete");
    const confirm = screen.getByRole("alertdialog", { name: "Delete Saved Evidence?" });
    expect(within(confirm).getAllByRole("button").map((b) => b.textContent)).toEqual(["Cancel", "Delete"]);
    fireEvent.click(within(confirm).getByRole("button", { name: "Delete" }));
    await waitFor(() => expect(cli.argsOf()).toContain("evidence delete"));
    const call = cli.calls.find((call) => call.args.join(" ") === "evidence delete");
    expect(JSON.parse(call?.stdin ?? "{}")).toEqual({ session_ref: scope, id });
  });
});

it("clears previous contents when another saved bundle cannot be read", async () => {
 const second=`ar1_${"a".repeat(64)}_${"c".repeat(48)}`;
 const cli=fakeCli({"evidence list":{lines:[doc({...list,items:[list.items[0],{...list.items[0],id:second}]})]},"evidence show":(input)=>JSON.parse(input??"{}").id===id?{lines:[doc({mode:"show",session_ref:scope,bundle})]}:fail("evidence_unavailable","Saved evidence is unreadable.")});
 renderWith(<ArchiveBrowser/>,cli);
 fireEvent.click((await screen.findAllByRole("button",{name:"Read saved evidence"}))[0]!);
 expect(await screen.findByText(/do\/not\/open/)).toBeTruthy();
 fireEvent.click(screen.getAllByRole("button",{name:"Read saved evidence"})[1]!);
 expect(await screen.findByText("Saved evidence is unreadable.")).toBeTruthy();
 expect(screen.queryByText(/do\/not\/open/)).toBeNull();
});
