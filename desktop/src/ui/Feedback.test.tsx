// @vitest-environment jsdom
import { configure, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { describe, expect, it, vi } from "vitest";
import { fakeCli, fakePlatform, renderWith } from "../testing/harness";
import Feedback from "./Feedback";
import { windowsStrings } from "../platform/windows/strings";

const mocks = vi.hoisted(() => ({
  captureApp: vi.fn(async () => "data:image/png;base64,YXBw"),
  imageFromFile: vi.fn(async (f: File) => `data:image/png;base64,${btoa(f.name)}`),
}));
vi.mock("./images", () => ({ ...mocks, IMAGE_TYPES: ["image/png", "image/jpeg", "image/gif", "image/webp"] }));

const png = (name: string) => new File(["x"], name, { type: "image/png" });
const asUrl = (name: string) => `data:image/png;base64,${btoa(name)}`;
const SHOT = "data:image/png;base64,YXBw";

function open(over: Parameters<typeof fakePlatform>[1] = {}) {
  const cli = fakeCli({});
  const platform = fakePlatform(cli, over);
  const onClose = vi.fn();
  renderWith(<Feedback mode="standalone" onClose={onClose} />, cli, platform);
  return { platform, onClose };
}

const type = (label: string, value: string) => fireEvent.change(screen.getByLabelText(label), { target: { value } });
const attached = () => within(screen.getByRole("list", { name: "Attached images" })).getAllByRole("img") as HTMLImageElement[];
const screenshot = () => screen.getByRole("checkbox", { name: "Include a screenshot of this window" });

describe("Feedback", () => {
  it("shows the available Windows feedback options", async () => {
    open({ strings: windowsStrings, screenCaptureAllowed: vi.fn(async () => false) });
    expect(screen.getByLabelText("Include Catalyst version")).toBeTruthy();
    expect(screen.queryByText(/Screen Recording/)).toBeNull();
    expect(screen.queryByRole("button", { name: "Capture an area…" })).toBeNull();
    expect(screen.getByRole("button", { name: "Send" }).title).toBe("Ctrl+Enter");
  });

  it("is the Send feedback form: the message, the note, a screenshot choice, Attach Image…, an optional email, then Cancel and Send", () => {
    open();
    const dialog = screen.getByRole("dialog", { name: "Send feedback" });
    expect(within(dialog).getByRole("heading", { name: "Send feedback" })).toBeTruthy();
    const message = screen.getByLabelText("Feedback") as HTMLTextAreaElement;
    expect(message.placeholder).toBe("What happened, and what did you expect?");
    expect(document.activeElement).toBe(message);
    expect(dialog.textContent).toContain("It goes straight to the team. Never include passwords or project contents.");
    expect(screenshot().getAttribute("aria-checked")).toBe("true");
    expect(screen.getByRole("button", { name: "Attach image…" })).toBeTruthy();
    expect((screen.getByLabelText("Email (optional)") as HTMLInputElement).placeholder).toBe("So we can reply");
    const footer = dialog.querySelector('[data-slot="dialog-footer"]')!;
    expect(within(footer as HTMLElement).getAllByRole("button").map((b) => b.textContent)).toEqual(["Cancel", "Send"]);
  });

  it("sends the message and email with a screenshot of this window, then thanks the developer", async () => {
    const { platform, onClose } = open();
    const send = screen.getByRole("button", { name: "Send" }) as HTMLButtonElement;
    expect(send.disabled).toBe(true);
    type("Feedback", "The Rules page is great");
    type("Email (optional)", "dev@example.com");
    fireEvent.click(send);
    await waitFor(() => expect(platform.sendFeedback).toHaveBeenCalledWith({ message: "The Rules page is great", email: "dev@example.com", images: [SHOT], mode: "standalone" }));
    expect(await screen.findByText("Thanks. We read every piece of feedback.")).toBeTruthy();
    expect(platform.track).toHaveBeenCalledExactlyOnceWith("feedback_sent");
    fireEvent.click(screen.getByRole("button", { name: "Done" }));
    expect(onClose).toHaveBeenCalled();
  });

  it("sends no image when the screenshot is turned off and nothing is attached", async () => {
    const { platform } = open();
    const captures = mocks.captureApp.mock.calls.length;
    type("Feedback", "Just words");
    fireEvent.click(screenshot());
    expect(screenshot().getAttribute("aria-checked")).toBe("false");
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(platform.sendFeedback).toHaveBeenCalledWith({ message: "Just words", email: undefined, images: undefined, mode: "standalone" }));
    expect(mocks.captureApp.mock.calls.length).toBe(captures);
  });

  it("takes images from a file, a paste and a drop, and shows each before sending, the screenshot last", async () => {
    const { platform } = open();
    type("Feedback", "Look at these");
    fireEvent.change(screen.getByLabelText("Choose images"), { target: { files: [png("picked.png")] } });
    await waitFor(() => expect(attached()).toHaveLength(1));

    const box = screen.getByLabelText("Feedback");
    fireEvent.paste(box, { clipboardData: { files: [png("pasted.png")], getData: () => "" } });
    await waitFor(() => expect(attached()).toHaveLength(2));

    fireEvent.drop(box, { dataTransfer: { files: [png("dropped.png")] } });
    await waitFor(() => expect(attached()).toHaveLength(3));

    expect(attached().map((i) => i.src)).toEqual([asUrl("picked.png"), asUrl("pasted.png"), asUrl("dropped.png")]);

    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() =>
      expect(platform.sendFeedback).toHaveBeenCalledWith(expect.objectContaining({ images: [asUrl("picked.png"), asUrl("pasted.png"), asUrl("dropped.png"), SHOT] })),
    );
  });

  it("removes an image the developer takes out", async () => {
    const { platform } = open();
    type("Feedback", "Changed my mind");
    fireEvent.click(screenshot());
    fireEvent.change(screen.getByLabelText("Choose images"), { target: { files: [png("a.png"), png("b.png")] } });
    await waitFor(() => expect(attached()).toHaveLength(2));
    fireEvent.click(screen.getByRole("button", { name: "Remove image 1" }));
    expect(attached().map((i) => i.src)).toEqual([asUrl("b.png")]);
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(platform.sendFeedback).toHaveBeenCalledWith(expect.objectContaining({ images: [asUrl("b.png")] })));
  });

  it("keeps a pasted text and leaves out what is not an image", async () => {
    open();
    const box = screen.getByLabelText("Feedback");
    const text = fireEvent.paste(box, { clipboardData: { files: [png("with-text.png")], getData: () => "copied words" } });
    expect(text).toBe(true); // not prevented: the copied words still go into the message
    await waitFor(() => expect(attached()).toHaveLength(1));
    fireEvent.change(screen.getByLabelText("Choose images"), { target: { files: [new File(["x"], "notes.pdf", { type: "application/pdf" })] } });
    expect((await screen.findByRole("alert")).textContent).toContain("Only PNG, JPEG, GIF or WebP images");
    expect(attached()).toHaveLength(1);
  });

  it("stops at five images, the screenshot included", async () => {
    const { platform } = open();
    type("Feedback", "Many pictures");
    fireEvent.change(screen.getByLabelText("Choose images"), { target: { files: ["1", "2", "3", "4", "5", "6"].map((n) => png(`${n}.png`)) } });
    await waitFor(() => expect(attached()).toHaveLength(5));
    expect(screen.getByRole("alert").textContent).toContain("up to 5 images");
    expect((screen.getByRole("button", { name: "Attach image…" }) as HTMLButtonElement).disabled).toBe(true);
    expect(screenshot().hasAttribute("disabled")).toBe(true);
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(platform.sendFeedback).toHaveBeenCalledWith(expect.objectContaining({ images: ["1", "2", "3", "4", "5"].map((n) => asUrl(`${n}.png`)) })));
  });

  it("keeps the window and the text when the screenshot cannot be taken", async () => {
    mocks.captureApp.mockRejectedValueOnce(new Error("canvas tainted"));
    const { platform } = open();
    type("Feedback", "Keep this");
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    expect((await screen.findByRole("alert")).textContent).toContain("couldn’t take a screenshot");
    expect(platform.sendFeedback).not.toHaveBeenCalled();
    expect((screen.getByLabelText("Feedback") as HTMLTextAreaElement).value).toBe("Keep this");
  });

  it("keeps the window and the text when sending fails", async () => {
    const { onClose, platform } = open({ sendFeedback: vi.fn(async () => Promise.reject(new Error("Catalyst couldn't send your feedback."))) });
    type("Feedback", "Draft that must not be lost");
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    expect((await screen.findByRole("alert")).textContent).toContain("couldn't send your feedback");
    expect(platform.track).not.toHaveBeenCalled();
    expect((screen.getByLabelText("Feedback") as HTMLTextAreaElement).value).toBe("Draft that must not be lost");
    expect(onClose).not.toHaveBeenCalled();
  });

  it("says so when an image cannot be read", async () => {
    mocks.imageFromFile.mockRejectedValueOnce(new Error("not an image"));
    open();
    fireEvent.change(screen.getByLabelText("Choose images"), { target: { files: [png("broken.png")] } });
    expect((await screen.findByRole("alert")).textContent).toContain("couldn’t read one of the images");
    expect(screen.queryByRole("list", { name: "Attached images" })).toBeNull();
  });

  describe("from ⇧⌘F", () => {
    const AREA = "data:image/png;base64,QVJFQQ==";
    const AGAIN = "data:image/png;base64,QUdBSU4=";

    it("takes a pending capture only once when React replays the effect", async () => {
      configure({ reactStrictMode: true });
      try {
        const take = vi.fn().mockResolvedValueOnce(AREA).mockResolvedValue(null);
        open({ takeFeedbackCapture: take });
        expect((await screen.findByRole("img", { name: "Your capture" })).getAttribute("src")).toBe(AREA);
        expect(take).toHaveBeenCalledTimes(1);
      } finally {
        configure({ reactStrictMode: false });
      }
    });

    it("opens with the area the shortcut captured, in place of this window's screenshot, and sends only that", async () => {
      const { platform } = open({ takeFeedbackCapture: vi.fn(async () => AREA) });
      const capture = await screen.findByRole("img", { name: "Your capture" }) as HTMLImageElement;
      expect(capture.src).toBe(AREA);
      expect(screen.getByText("Only the area you selected is sent.")).toBeTruthy();
      expect(screen.queryByRole("checkbox", { name: "Include a screenshot of this window" })).toBeNull();
      const captures = mocks.captureApp.mock.calls.length;
      type("Feedback", "This rule fired twice");
      fireEvent.click(screen.getByRole("button", { name: "Send" }));
      await waitFor(() => expect(platform.sendFeedback).toHaveBeenCalledWith({ message: "This rule fired twice", email: undefined, images: [AREA], mode: "standalone" }));
      expect(mocks.captureApp.mock.calls.length).toBe(captures);
    });

    it("retakes the area, keeps it when the retake is cancelled, and sends no screenshot when removed", async () => {
      const retake = vi.fn().mockResolvedValueOnce(AGAIN).mockResolvedValueOnce(null);
      const { platform } = open({ takeFeedbackCapture: vi.fn(async () => AREA), captureScreenArea: retake });
      await screen.findByRole("img", { name: "Your capture" });
      fireEvent.click(screen.getByRole("button", { name: "Retake" }));
      await waitFor(() => expect((screen.getByRole("img", { name: "Your capture" }) as HTMLImageElement).src).toBe(AGAIN));
      fireEvent.click(screen.getByRole("button", { name: "Retake" }));
      await waitFor(() => expect(retake).toHaveBeenCalledTimes(2));
      expect((screen.getByRole("img", { name: "Your capture" }) as HTMLImageElement).src).toBe(AGAIN);
      fireEvent.click(screen.getByRole("button", { name: "Remove" }));
      expect(screen.queryByRole("img", { name: "Your capture" })).toBeNull();
      expect(screenshot().getAttribute("aria-checked")).toBe("false");
      type("Feedback", "Text only");
      fireEvent.click(screen.getByRole("button", { name: "Send" }));
      await waitFor(() => expect(platform.sendFeedback).toHaveBeenCalledWith(expect.objectContaining({ images: undefined })));
    });

    it("captures an area from Help too, with Capture an Area…", async () => {
      open({ captureScreenArea: vi.fn(async () => AREA) });
      fireEvent.click(await screen.findByRole("button", { name: "Capture an area…" }));
      expect(await screen.findByRole("img", { name: "Your capture" })).toBeTruthy();
    });

    it("says how to allow capturing other apps when macOS has not, and offers no area capture", async () => {
      open({ screenCaptureAllowed: vi.fn(async () => false) });
      expect(await screen.findByText(/allow Catalyst in System Settings › Privacy & Security › Screen Recording/)).toBeTruthy();
      expect(screen.queryByRole("button", { name: "Capture an area…" })).toBeNull();
      expect(screenshot().getAttribute("aria-checked")).toBe("true");
    });
  });

  it("sends what kind of feedback it is, and leaves the versions out when asked", async () => {
    const { platform } = open();
    type("Feedback", "Confusing wording");
    fireEvent.click(screen.getByRole("radio", { name: "Confusing" }));
    fireEvent.click(screenshot());
    fireEvent.click(screen.getByRole("checkbox", { name: "Include Catalyst and macOS versions" }));
    fireEvent.click(screen.getByRole("button", { name: "Send" }));
    await waitFor(() => expect(platform.sendFeedback).toHaveBeenCalledWith({ message: "Confusing wording", email: undefined, images: undefined, mode: "standalone", kind: "confusing", include_versions: false }));
  });

  it("sends with ⌘↩, and offers Send Another, which starts a fresh form", async () => {
    const { platform } = open();
    type("Feedback", "Quick one");
    fireEvent.click(screenshot());
    fireEvent.keyDown(screen.getByLabelText("Feedback"), { key: "Enter", metaKey: true });
    await waitFor(() => expect(platform.sendFeedback).toHaveBeenCalled());
    expect(await screen.findByText("Press ⇧⌘F any time you spot something else.")).toBeTruthy();
    fireEvent.click(screen.getByRole("button", { name: "Send another" }));
    expect(((await screen.findByLabelText("Feedback")) as HTMLTextAreaElement).value).toBe("");
    expect(screenshot().getAttribute("aria-checked")).toBe("true");
  });
});
