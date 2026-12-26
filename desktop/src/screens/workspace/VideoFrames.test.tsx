// @vitest-environment jsdom
import { cleanup, fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import * as attachments from "./attachments";
import VideoFrames from "./VideoFrames";

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

// jsdom has no media decoder. Drive the browser metadata boundary explicitly.
// These cases cover dialog behavior, not platform codec qualification.
function setup() {
  const revoke = vi.fn();
  const url = URL;
  vi.stubGlobal("URL", class extends url {
    static createObjectURL() { return "blob:local"; }
    static revokeObjectURL = revoke;
  });
  const create = vi.spyOn(document, "createElement");
  const add = vi.fn();
  const cancel = vi.fn();
  const file = new File(["clip"], "demo.mp4", { type: "video/mp4" });
  const view = render(<VideoFrames file={file} onAdd={add} onCancel={cancel} />);
  const media = create.mock.results.find(result => result.value instanceof HTMLVideoElement)?.value as HTMLVideoElement;
  function load(duration: number) {
    Object.defineProperties(media, {
      duration: { value: duration }, videoWidth: { value: 640 }, videoHeight: { value: 360 },
    });
    fireEvent.loadedMetadata(media);
  }
  return { add, cancel, load, revoke, view };
}

it("requires explicit confirmation and adds selected timestamps in order", async () => {
  const { add, load, revoke } = setup();
  vi.spyOn(attachments, "prepareFile").mockImplementation(async (file, seconds) => ({
    name: file.name + " at " + seconds, mime: "image/jpeg", data: "/9j/2Q==",
  }));
  load(10);
  const frame = await screen.findByRole("button", { name: "Frame at 9.00 s" });
  expect(revoke).toHaveBeenCalledWith("blob:local");
  expect(screen.getByText(/its audio and everything between the frames aren’t sent/)).toBeTruthy();
  fireEvent.click(frame);
  const input = screen.getByRole("spinbutton");
  fireEvent.change(input, { target: { value: "10" } });
  fireEvent.click(screen.getByRole("button", { name: "Preview frame" }));
  expect(screen.getByRole("alert").textContent).toContain("within the recording");
  fireEvent.change(input, { target: { value: "2.55" } });
  fireEvent.keyDown(input, { key: "Enter" });
  await screen.findByRole("button", { name: "Frame at 2.55 s" });
  expect(add).not.toHaveBeenCalled();
  fireEvent.click(screen.getByRole("button", { name: "Add to draft" }));
  expect(add).toHaveBeenCalledTimes(1);
  expect(add.mock.calls[0]?.[0].map((item: { name: string }) => item.name)).toEqual([
    "demo.mp4 at 1", "demo.mp4 at 2.55", "demo.mp4 at 5",
  ]);
});

it("rejects a recording over 30 minutes before extracting images", async () => {
  const { load, add, revoke } = setup();
  const prepare = vi.spyOn(attachments, "prepareFile");
  load(1801);
  expect((await screen.findByRole("alert")).textContent).toContain("30 minutes");
  expect(prepare).not.toHaveBeenCalled();
  expect(revoke).toHaveBeenCalledOnce();
  expect(add).not.toHaveBeenCalled();
});

it("releases the metadata URL when cancelled while opening", async () => {
  const { cancel, add, view, revoke } = setup();
  fireEvent.click(screen.getByRole("button", { name: "Cancel" }));
  expect(cancel).toHaveBeenCalledOnce();
  view.unmount();
  await waitFor(() => expect(revoke).toHaveBeenCalledOnce());
  expect(add).not.toHaveBeenCalled();
});
