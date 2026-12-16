// @vitest-environment jsdom
import { fireEvent, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { windowsStrings } from "../platform/windows/strings";
import { STATUS, doc, ev, fail, fakeCli, fakePlatform, ok, renderWith } from "../testing/harness";
import { Button } from "../ui/controls";
import BrowserChats, { useBrowserChats } from "./Relay";

const SWITCH = "Watch Claude and ChatGPT in browsers and desktop apps";
const plan = "/Users/dev/.openbox/admin/relay.json";
const withRelay = (consent: string, active: boolean) => ({ lines: [doc({ ...STATUS, relay: { consent, available: true, active, providers: active ? ["claude-code"] : [] } })] });
const needsAdmin = (verb: string) => ({ lines: [ev("step", { name: "system PAC", status: "needs_admin", plan }), ev("result", { ok: true, pending_admin: true, verb })] });

/** Settings' part, cut down: the switch is held until Save, which makes the change. */
function Harness({ onSaved = () => undefined }: { onSaved?: (done: boolean) => void }) {
  const chats = useBrowserChats();
  const [held, setHeld] = useState<boolean | null>(null);
  async function save() {
    const done = await chats.change(held ? "enable" : "disable");
    if (done) setHeld(null);
    onSaved(done);
  }
  return (
    <>
      <BrowserChats chats={chats} checked={held ?? chats.on} disabled={false} onChange={setHeld} />
      <Button variant="primary" onClick={() => void save()}>
        Save
      </Button>
      {chats.dialog}
    </>
  );
}

async function ready() {
  const toggle = await screen.findByRole("switch", { name: SWITCH });
  await waitFor(() => expect((toggle as HTMLButtonElement).disabled).toBe(false));
  return toggle;
}
const save = () => fireEvent.click(screen.getByRole("button", { name: "Save" }));

describe("Browser Chats", () => {
  it("only holds the switch until Save, then asks and turns watching on through the administrator step", async () => {
    const cli = fakeCli({
      status: [withRelay("declined", false), withRelay("granted", true)],
      "relay enable": needsAdmin("enable"),
      [`admin-apply --plan ${plan}`]: ok(),
      [`admin-finalize --plan ${plan}`]: ok({ confirmed: true }),
    });
    const onSaved = vi.fn();
    renderWith(<Harness onSaved={onSaved} />, cli);
    const toggle = await ready();
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    // One card, no title repeating the tab and no On/Off badge.
    expect(screen.queryByRole("heading", { name: "Relay" })).toBeNull();
    expect(screen.queryByText("Off")).toBeNull();
    fireEvent.click(toggle);
    expect(toggle.getAttribute("aria-checked")).toBe("true");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(cli.argsOf()).toEqual(["status --summary"]);
    save();
    const dialog = await screen.findByRole("dialog", { name: "Watch Browser Chats?" });
    expect(cli.argsOf()).toEqual(["status --summary"]);
    expect(within(dialog).getAllByRole("button").map((b) => b.textContent)).toEqual(["Cancel", "Continue"]);
    fireEvent.click(within(dialog).getByRole("button", { name: "Continue" }));
    await waitFor(() => expect(onSaved).toHaveBeenCalledWith(true));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() => expect(screen.getByRole("switch", { name: SWITCH }).getAttribute("aria-checked")).toBe("true"));
    expect(cli.argsOf()).toEqual(["status --summary", "relay enable", `admin-apply --plan ${plan}`, `admin-finalize --plan ${plan}`, "status --summary"]);
  });

  it("changes nothing when the question is cancelled, and keeps the change held", async () => {
    const cli = fakeCli({ status: withRelay("declined", false) });
    const onSaved = vi.fn();
    renderWith(<Harness onSaved={onSaved} />, cli);
    fireEvent.click(await ready());
    save();
    fireEvent.click(within(await screen.findByRole("dialog", { name: "Watch Browser Chats?" })).getByRole("button", { name: "Cancel" }));
    await waitFor(() => expect(screen.queryByRole("dialog")).toBeNull());
    await waitFor(() => expect(onSaved).toHaveBeenCalledWith(false));
    expect(cli.argsOf()).toEqual(["status --summary"]);
    expect(screen.getByRole("switch", { name: SWITCH }).getAttribute("aria-checked")).toBe("true");
  });

  it("turns it off by restoring the system proxy first, then stopping the relay", async () => {
    const cli = fakeCli({
      status: [withRelay("granted", true), withRelay("declined", false)],
      "relay disable": [needsAdmin("disable"), ok()],
      [`admin-apply --plan ${plan}`]: ok(),
      [`admin-finalize --plan ${plan}`]: ok({ confirmed: true }),
    });
    renderWith(<Harness />, cli);
    const toggle = await ready();
    await waitFor(() => expect(toggle.getAttribute("aria-checked")).toBe("true"));
    fireEvent.click(toggle);
    save();
    fireEvent.click(within(await screen.findByRole("dialog", { name: "Stop Watching Browser Chats?" })).getByRole("button", { name: "Continue" }));
    await waitFor(() => expect(cli.argsOf().filter((a) => a === "relay disable")).toHaveLength(2));
    const order = cli.argsOf();
    expect(order.indexOf(`admin-finalize --plan ${plan}`)).toBeLessThan(order.lastIndexOf("relay disable"));
  });

  it("keeps the question up with the reason and the terminal route when the password step does not finish", async () => {
    const cli = fakeCli({
      status: withRelay("declined", false),
      "relay enable": { lines: [ev("step", { name: "system PAC", status: "needs_admin", plan, manual: ["sudo networksetup -setautoproxyurl Wi-Fi http://127.0.0.1:8790/proxy.pac"] }), ev("result", { ok: true, pending_admin: true })] },
      [`admin-apply --plan ${plan}`]: fail("failed", "User canceled. (-128)"),
    });
    const { platform } = renderWith(<Harness />, cli);
    fireEvent.click(await ready());
    save();
    const dialog = await screen.findByRole("dialog", { name: "Watch Browser Chats?" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Continue" }));
    expect(await within(dialog).findByText(platform.strings.adminCancelled)).toBeTruthy();
    expect(within(dialog).getByText(/networksetup/)).toBeTruthy();
    // Check Again is a third answer, so it sits on the leading edge.
    expect(within(dialog).getAllByRole("button").map((b) => b.textContent)).toEqual(["Check Again", "Cancel", "Continue"]);
  });

  it("offers no switch in a build that cannot change the system proxy", async () => {
    const cli = fakeCli({ status: withRelay("not_asked", false) });
    const platform = fakePlatform(cli, { adminReadiness: vi.fn(async () => ({ ready: false, reason: "no signing team" })) });
    renderWith(<Harness />, cli, platform);
    expect(await screen.findByText("This copy of OpenBox can't watch browser chats. Agent protection keeps working.")).toBeTruthy();
    expect(screen.queryByRole("switch", { name: SWITCH })).toBeNull();
  });

  it("explains browser chat availability on Windows", async () => {
    const cli = fakeCli({ status: withRelay("not_asked", false) });
    renderWith(<Harness />, cli, fakePlatform(cli, { strings: windowsStrings, adminReadiness: async () => ({ ready: false, reason: null }) }));
    expect(await screen.findByText("Browser Chats isn’t available on Windows. Agent protection keeps working.")).toBeTruthy();
    expect(screen.queryByRole("switch", { name: SWITCH })).toBeNull();
  });

  it("says when it waits for macOS, and keeps How It Works closed until asked", async () => {
    const { platform } = renderWith(<Harness />, fakeCli({ status: withRelay("granted", false) }));
    expect(await screen.findByText("Waiting for administrator approval")).toBeTruthy();
    expect(screen.queryByText(platform.strings.relayHowItWorks)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "How It Works" }));
    expect(screen.getByText(platform.strings.relayHowItWorks)).toBeTruthy();
  });

  it("names the agents it watches, not their provider keys", async () => {
    renderWith(<Harness />, fakeCli({ status: withRelay("granted", true) }));
    expect(await screen.findByText("Watching Claude Code")).toBeTruthy();
    expect(screen.queryByText(/claude-code/)).toBeNull();
  });
});
