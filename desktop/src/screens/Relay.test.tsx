// @vitest-environment jsdom
import { act, fireEvent, screen, waitFor, within } from "@testing-library/react";
import { useState } from "react";
import { describe, expect, it, vi } from "vitest";
import { windowsStrings } from "../platform/windows/strings";
import { STATUS, doc, ev, fail, fakeCli, fakePlatform, ok, renderWith } from "../testing/harness";
import { Button } from "../ui/controls";
import BrowserChats, { useBrowserChats } from "./Relay";

const SWITCH = "Check Claude and ChatGPT chats in your browser and desktop apps";
const plan = "/Users/dev/.openbox/admin/relay.json";
const withRelay = (consent: string, active: boolean) => ({ lines: [doc({ ...STATUS, relay: { consent, available: true, active, pending: consent === "granted" && !active, providers: active ? ["claude-code"] : [] } })] });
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
  const vpnStatus = (consent: "granted" | "declined") => ({
    lines: [doc({ ...STATUS, relay: { consent, available: true, active: false, vpn_active: true, providers: ["codex"] } })],
  });

  it("explains a VPN block before requesting approval or writing consent", async () => {
    const cli = fakeCli({ status: vpnStatus("declined") });
    renderWith(<Harness />, cli);
    expect(await screen.findByText(/Turn off your VPN to use browser chats/)).toBeTruthy();
    const toggle = screen.getByRole("switch", { name: SWITCH }) as HTMLButtonElement;
    expect(toggle.disabled).toBe(true);
    expect(toggle.getAttribute("aria-checked")).toBe("false");
    expect(screen.queryByRole("button", { name: "Repair" })).toBeNull();
    expect(cli.argsOf()).not.toContain("relay enable");
  });

  it("blocks a pending confirmation when the VPN connects after Save", async () => {
    const cli = fakeCli({ status: [withRelay("declined", false), vpnStatus("declined")] });
    let changed!: () => void;
    const platform = fakePlatform(cli, { onRelayVpnChanged: async (listener) => { changed = listener; return () => undefined; } });
    renderWith(<Harness />, cli, platform);
    fireEvent.click(await ready());
    save();
    const dialog = within(await screen.findByRole("dialog"));
    act(() => changed());
    expect(await dialog.findByText("Turn off your VPN to use browser chats.")).toBeTruthy();
    const confirm = dialog.getByRole("button", { name: "Continue" }) as HTMLButtonElement;
    expect(confirm.disabled).toBe(true);
    fireEvent.click(confirm);
    expect(cli.argsOf()).not.toContain("relay enable");
  });

  it("keeps disable available during a VPN interruption and verifies recovery automatically", async () => {
    const cli = fakeCli({ status: [withRelay("granted", true), vpnStatus("granted"), withRelay("granted", true)] });
    let changed!: () => void;
    const stop = vi.fn();
    const platform = fakePlatform(cli, { onRelayVpnChanged: async (listener) => { changed = listener; return stop; } });
    const view = renderWith(<Harness />, cli, platform);
    const toggle = await ready();
    expect(await screen.findByText("On")).toBeTruthy();
    act(() => changed());
    expect(await screen.findByText(/Browser chats stopped/)).toBeTruthy();
    expect((toggle as HTMLButtonElement).disabled).toBe(false);
    expect(screen.queryByRole("button", { name: "Repair" })).toBeNull();
    act(() => changed());
    expect(await screen.findByText("On")).toBeTruthy();
    expect(cli.argsOf()).not.toContain("relay enable");
    view.unmount();
    await waitFor(() => expect(stop).toHaveBeenCalledOnce());
  });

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
    expect(document.querySelector('[data-slot="badge"]')).toBeNull();
    fireEvent.click(toggle);
    expect(toggle.getAttribute("aria-checked")).toBe("true");
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(cli.argsOf()).toEqual(["status --summary"]);
    save();
    const dialog = await screen.findByRole("dialog", { name: "Turn on browser chats?" });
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
    fireEvent.click(within(await screen.findByRole("dialog", { name: "Turn on browser chats?" })).getByRole("button", { name: "Cancel" }));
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
    fireEvent.click(within(await screen.findByRole("dialog", { name: "Turn off browser chats?" })).getByRole("button", { name: "Continue" }));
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
    const dialog = await screen.findByRole("dialog", { name: "Turn on browser chats?" });
    fireEvent.click(within(dialog).getByRole("button", { name: "Continue" }));
    expect(await within(dialog).findByText(platform.strings.adminCancelled)).toBeTruthy();
    expect(within(dialog).getByText(/networksetup/)).toBeTruthy();
    // Check again is a third answer, so it sits on the leading edge.
    expect(within(dialog).getAllByRole("button").map((b) => b.textContent)).toEqual(["Check again", "Cancel", "Continue"]);
  });

  it("offers no switch in a build that cannot change the system proxy", async () => {
    const cli = fakeCli({ status: withRelay("not_asked", false) });
    const platform = fakePlatform(cli, { adminReadiness: vi.fn(async () => ({ ready: false, reason: "no signing team" })) });
    renderWith(<Harness />, cli, platform);
    expect(await screen.findByText("This copy of Catalyst can’t see browser chats. Agent checks keep working.")).toBeTruthy();
    expect(screen.queryByRole("switch", { name: SWITCH })).toBeNull();
  });

  it("explains browser chat availability on Windows", async () => {
    const cli = fakeCli({ status: withRelay("not_asked", false) });
    renderWith(<Harness />, cli, fakePlatform(cli, { strings: windowsStrings, adminReadiness: async () => ({ ready: false, reason: null }) }));
    expect(await screen.findByText("Browser chats aren’t available on Windows yet. Agent checks keep working.")).toBeTruthy();
    expect(screen.queryByRole("switch", { name: SWITCH })).toBeNull();
  });

  it("says when it waits for macOS, and keeps How It Works closed until asked", async () => {
    const { platform } = renderWith(<Harness />, fakeCli({ status: withRelay("granted", false) }));
    expect(await screen.findByText("Waiting for administrator approval")).toBeTruthy();
    expect(screen.queryByText(platform.strings.relayHowItWorks)).toBeNull();
    fireEvent.click(screen.getByRole("button", { name: "How does it work?" }));
    expect(within(screen.getByRole("dialog", { name: "How does it work?" })).getByText(platform.strings.relayHowItWorks)).toBeTruthy();
  });

  it("names the agents it watches, not their provider keys", async () => {
    renderWith(<Harness />, fakeCli({ status: withRelay("granted", true) }));
    expect(await screen.findByText("Watching Claude Code")).toBeTruthy();
    expect(screen.queryByText(/claude-code/)).toBeNull();
  });

  it("offers confirmed repair for a failed relay and refreshes capture evidence", async () => {
    const state = (extra: object) => ({ lines: [doc({ ...STATUS, relay: { consent: "granted", available: true, active: false, providers: ["codex"], ...extra } })] });
    const cli = fakeCli({status: [state({problem: "Proxy disabled."}), state({active:true,last_source:"chatgpt-browser",last_capture:"2026-12-16T15:00:00Z"})], "relay enable":ok()});
    renderWith(<Harness />,cli);
    expect(await screen.findByText("Failed. Proxy disabled.")).toBeTruthy();
    expect(screen.queryByText(/Watching Codex/)).toBeNull();
    fireEvent.click(screen.getByRole("button",{name:"Repair"}));
    expect(cli.argsOf()).not.toContain("relay enable");
    fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button",{name:"Continue"}));
    expect(await screen.findByText(/Last chat seen.*ChatGPT in browser/)).toBeTruthy();
    expect(screen.getByText("On")).toBeTruthy();
  });

  it("does not confirm a saved change if the live proxy failed", async () => {
    const cli = fakeCli({
      status: [withRelay("declined", false), { lines: [doc({ ...STATUS, relay: { consent: "granted", available: true, active: false, providers: [], problem: "Relay stopped." } })] }],
      "relay enable": ok(),
    });
    const onSaved = vi.fn();
    renderWith(<Harness onSaved={onSaved} />, cli);
    fireEvent.click(await ready());
    save();
    fireEvent.click(within(await screen.findByRole("dialog")).getByRole("button", { name: "Continue" }));
    expect(await screen.findByText("Failed. Relay stopped.")).toBeTruthy();
    expect(onSaved).toHaveBeenCalledWith(false);
  });
});
