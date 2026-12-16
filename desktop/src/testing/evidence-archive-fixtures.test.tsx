// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { isArchiveBundle, isArchiveList } from "../cli/archive-types";
import { isTimeline, type TimelineActivityDoc, type TimelineListDoc } from "../cli/timeline-types";
import { ArchiveBrowser, PreserveEvidence } from "../screens/EvidenceArchive";
import { evidenceArchive, type ReadActivity } from "./evidence-archive-fixtures";
import { fakeCli, renderWith } from "./harness";
import { previewTimelineLines } from "./timeline-preview-fixtures";

const REF = `sref1_${"1".padStart(64, "0")}`;
const OTHER = `sref1_${"2".padStart(64, "0")}`;
const SAVED_AT = new Date("2026-11-21T07:30:00Z");
const preview = (ref: string, ...flags: string[]): unknown => JSON.parse(previewTimelineLines(["timeline", "--session-ref", ref, ...flags], undefined, { index: 1, root: "/workspace/openbox" })![0]!);
/** The planning session's activity documents, exactly as the visual page's timeline serves them. */
const readActivity: ReadActivity = (ref, snapshot, id) => {
  const doc = preview(ref, "--snapshot", snapshot, "--activity-id", id);
  return isTimeline(doc) && doc.mode === "activity" ? doc : undefined;
};
const firstAction = (ref: string) => {
  const list = preview(ref, "--from-end") as TimelineListDoc;
  return { snapshot: list.snapshot, id: list.items.find((i) => !i.marker)!.activity_id };
};
function run(archive: ReturnType<typeof evidenceArchive>, verb: string, request: unknown) {
  const reply = archive(["evidence", verb], JSON.stringify(request))!;
  return { ...reply, body: JSON.parse(reply.lines[0]!) as Record<string, unknown> };
}

describe("visual acceptance evidence archive", () => {
  it("saves an activity the timeline serves and lists, reads and deletes it in the CLI's document shapes", () => {
    const archive = evidenceArchive(readActivity, () => SAVED_AT);
    // Settings → Privacy asks for every session's evidence with `{}`: the CLI reads the absent scope as "".
    const empty = run(archive, "list", {});
    expect(isArchiveList(empty.body)).toBe(true);
    expect(empty.body).toMatchObject({ mode: "list", items: [], used_bytes: 0, budget_bytes: 1073741824 });
    const { snapshot, id } = firstAction(REF);
    const saved = run(archive, "preserve", { session_ref: REF, snapshot, activity_id: id });
    expect(saved.code).toBe(0);
    expect(isArchiveBundle(saved.body)).toBe(true);
    const bundle = saved.body.bundle as Record<string, unknown>;
    expect(bundle).toMatchObject({ session_ref: REF, source_kind: "activity", source_id: id, saved_at: SAVED_AT.toISOString(), completeness: "complete", missing_parts: [] });
    const data = bundle.data as { activity: TimelineActivityDoc; records: unknown[] };
    expect(data.activity.activity.activity_id).toBe(id);
    expect(data.records).toHaveLength(1);
    for (const ref of ["", REF]) {
      const listed = run(archive, "list", { session_ref: ref });
      expect(isArchiveList(listed.body)).toBe(true);
      expect(listed.body.items).toEqual([expect.objectContaining({ id: bundle.id, source_id: id, completeness: "complete", bytes: listed.body.used_bytes })]);
    }
    // Another session's list holds nothing of this one.
    expect(run(archive, "list", { session_ref: OTHER }).body.items).toEqual([]);
    const shown = run(archive, "show", { session_ref: REF, id: bundle.id });
    expect(isArchiveBundle(shown.body)).toBe(true);
    expect(shown.body).toMatchObject({ mode: "show", bundle });
    expect(run(archive, "delete", { session_ref: REF, id: bundle.id }).body).toEqual({ schema_version: 1, mode: "delete", session_ref: REF, deleted: true, id: bundle.id });
    expect(run(archive, "list", { session_ref: "" }).body).toMatchObject({ items: [], used_bytes: 0 });
    expect(run(archive, "show", { session_ref: REF, id: bundle.id })).toMatchObject({ code: 1, body: { event: "error", code: "evidence_unavailable" } });
  });

  it("refuses what the CLI refuses, and saves with missing parts where the CLI would", () => {
    const archive = evidenceArchive(readActivity);
    const { snapshot, id } = firstAction(REF);
    for (const [verb, request] of [
      ["preserve", { session_ref: REF, snapshot }], ["preserve", { session_ref: "", snapshot, activity_id: id }], ["list", { session_ref: REF, id: "x" }],
      ["show", { session_ref: REF }], ["delete", { session_ref: "nope", id: "x" }], ["list", null], ["list", { session_ref: 1 }], ["list", { session_ref: "", extra: "x" }],
    ] as const) expect(run(archive, verb, request), `${verb} ${JSON.stringify(request)}`).toMatchObject({ code: 1, body: { event: "error", code: "invalid_request" } });
    expect(archive(["evidence", "list", "--extra"], JSON.stringify({ session_ref: "" }))?.code).toBe(1);
    expect(archive(["timeline", "--session-ref", REF], undefined)).toBeUndefined();
    expect(run(archive, "preserve", { session_ref: REF, snapshot, activity_id: "a1_missing" }).body).toMatchObject({ event: "error", code: "evidence_unavailable" });
    // A shortened field is a missing part, worded as the CLI words it.
    const shortened = evidenceArchive((ref, snap, activity) => { const doc = readActivity(ref, snap, activity)!; return { ...doc, representation_truncated: { output: true } }; });
    expect(run(shortened, "preserve", { session_ref: REF, snapshot, activity_id: id }).body.bundle).toMatchObject({ completeness: "partial", missing_parts: ["Some displayed content was truncated."] });
  });

  it("lets the detail's Keep this evidence save, after which Settings → Privacy lists the saved item", async () => {
    const archive = evidenceArchive(readActivity, () => SAVED_AT);
    const route = (verb: string) => (stdin: string | undefined) => archive(["evidence", verb], stdin)!;
    const cli = fakeCli({ "evidence list": route("list"), "evidence preserve": route("preserve"), "evidence show": route("show"), "evidence delete": route("delete") });
    const { snapshot, id } = firstAction(REF);
    const detail = renderWith(<PreserveEvidence sessionRef={REF} snapshot={snapshot} activityId={id} />, cli);
    const button = await screen.findByRole("button", { name: "Preserve evidence" });
    await waitFor(() => expect((button as HTMLButtonElement).disabled).toBe(false));
    fireEvent.click(button);
    expect((await screen.findByRole("status")).textContent).toBe("Saved locally. Find it in Settings → Privacy.");
    detail.unmount();
    renderWith(<ArchiveBrowser />, cli);
    const card = await screen.findByRole("region", { name: "Saved Evidence" });
    expect(within(card).getByText(id)).toBeTruthy();
    expect(within(card).getByText("Complete record")).toBeTruthy();
    fireEvent.click(within(card).getByRole("button", { name: "Read saved evidence" }));
    expect(await within(card).findByRole("heading", { name: "Saved contents" })).toBeTruthy();
  });
});
