import { useEffect, useRef, useState, type ReactNode } from "react";
import { Switch } from "@/components/ui/switch";
import { STATUS_SUMMARY_ARGS, useApp, useCli, useDocument } from "../app-context";
import { isStatus } from "../cli/types";
import { Button } from "../ui/controls";
import { Explain } from "../ui/explain";
import { Note, SettingRow } from "../ui/layout";
import { Card, ErrorNote, Modal, Spinner, adminManualOf, adminPlanOf, toolName, useAdminFlow } from "../ui/parts";

const SWITCH = "Check Claude and ChatGPT chats in your browser and desktop apps";

const relaySources: Record<string, string> = {
  "claude-ai-browser": "Claude in browser",
  "claude-ai-desktop": "Claude Desktop",
  "chatgpt-browser": "ChatGPT in browser",
  "chatgpt-desktop": "ChatGPT desktop chat",
  "claude-code": "Claude Code",
  codex: "Codex",
  muse: "Muse Code",
};

export type RelayChange = "enable" | "disable";

/** The question each direction asks before anything changes. */
const QUESTION: Record<RelayChange, string> = {
  enable: "Turn on browser chats?",
  disable: "Turn off browser chats?",
};

/**
 * Browser Chats' saved state and the change that turns it on or off. `change` asks first; Continue
 * runs `relay enable` or `relay disable`, then the administrator step it stages (the macOS prompt)
 * right away. `relay disable` restores the system proxy in that step and stops the relay once it is
 * done, so it runs once more after it. The promise settles true once the change is made, false when
 * it is cancelled. Settings calls it on Save and shows `dialog` while it runs.
 */
export function useBrowserChats() {
  const { platform, uninstallPending, documents } = useApp();
  const status = useDocument(uninstallPending ? null : STATUS_SUMMARY_ARGS, isStatus);
  const vpn = status.doc?.relay?.vpn_active === true;
  useEffect(() => {
    if (uninstallPending || !platform.onRelayVpnChanged) return;
    // A network change invalidates status. Only the CLI can confirm recovery.
    const stop = platform.onRelayVpnChanged(status.reload).catch(() => undefined);
    return () => { void stop.then((off) => off?.()); };
  }, [platform, status.reload, uninstallPending]);
  const cli = useCli();
  const [asking, setAsking] = useState<RelayChange | null>(null);
  const [pending, setPending] = useState<RelayChange | null>(null);
  const approveStaged = useRef(false);
  const settle = useRef<((done: boolean) => void) | null>(null);
  const admin = useAdminFlow(() => void afterAdmin(), () => {
    setPending(null);
    status.reload();
    finish(false);
  });

  function finish(done: boolean) {
    settle.current?.(done);
    settle.current = null;
  }

  async function verify(to: RelayChange) {
    const fresh = (await documents.load(STATUS_SUMMARY_ARGS, isStatus))?.relay;
    const verified = !!fresh && !fresh.problem && !fresh.pending &&
      (to === "enable" ? fresh.consent === "granted" && fresh.active : fresh.consent === "declined" && !fresh.active);
    if (!verified && !fresh?.problem && !fresh?.pending) cli.setError("Couldn’t confirm the change. Refresh and try again.");
    setPending(null);
    finish(verified);
  }

  async function afterAdmin() {
    if (!pending) return;
    if (pending === "disable") {
      const out = await cli.run(["relay", "disable"]);
      if (!out || out.kind !== "result" || !out.ok) {
        setPending(null);
        status.reload();
        finish(false);
        return;
      }
    }
    await verify(pending);
  }

  async function proceed(to: RelayChange) {
    const out = await cli.run(["relay", to]);
    if (!out || out.kind !== "result" || !out.ok) {
      status.reload();
      return;
    }
    setAsking(null);
    const plan = adminPlanOf(out.events);
    if (!plan) {
      setPending(to);
      await verify(to);
      return;
    }
    setPending(to);
    approveStaged.current = true;
    admin.request(plan, adminManualOf(out.events));
  }

  // The macOS prompt follows the answer at once: the plan is in state only from the next render.
  useEffect(() => {
    if (!approveStaged.current || !admin.plan) return;
    approveStaged.current = false;
    void admin.approve();
  }, [admin.plan]);

  function cancel() {
    if (admin.plan) admin.cancel();
    setAsking(null);
    cli.setError(null);
    finish(false);
  }

  function change(to: RelayChange): Promise<boolean> {
    finish(false);
    cli.setError(null);
    if (to === "enable" && vpn) return Promise.resolve(false);
    setAsking(to);
    return new Promise((resolve) => {
      settle.current = resolve;
    });
  }

  const r = status.doc?.relay;
  const unavailable = (admin.readiness !== null && !admin.readiness.ready) || (r !== undefined && !r.available);
  const on = r?.consent === "granted";
  const busy = cli.busy || admin.busy || (pending !== null && !admin.plan);
  const shown = asking ?? pending;
  const question = shown && (asking !== null || admin.plan !== null) ? QUESTION[shown] : null;
  const blocked = shown === "enable" && vpn;
  const error = blocked ? "Turn off your VPN to use browser chats." : admin.plan ? admin.error : cli.error;
  const manual = admin.plan !== null && admin.error !== null && admin.manual.length > 0;

  const dialog: ReactNode = shown && question && (
    <Modal
      label={question}
      title={question}
      actions={
        <>
          {manual && (
            <Button variant="secondary" className="sm:mr-auto" onClick={() => void admin.checkAgain()} disabled={busy}>
              Check again
            </Button>
          )}
          <Button variant="secondary" onClick={cancel} disabled={busy}>
            Cancel
          </Button>
          <Button variant="primary" onClick={() => void (admin.plan ? admin.approve() : proceed(shown))} disabled={busy || blocked}>
            {busy && <Spinner />}
            Continue
          </Button>
        </>
      }
    >
      <p className="text-sm text-secondary-foreground">{platform.strings.relayConfirm[shown]}</p>
      <ErrorNote message={error} />
      {manual && (
        <div className="flex flex-col gap-2">
          <p className="text-xs text-muted-foreground">{platform.strings.adminManualIntro}</p>
          <pre className="overflow-auto rounded-md bg-snippet p-3 font-mono text-xs whitespace-pre-wrap text-snippet-foreground">{admin.manual.join("\n")}</pre>
        </div>
      )}
    </Modal>
  );

  return {
    /** Saved: watching is on. */
    on,
    vpn,
    /** The status and this build's readiness are known, so the switch can be offered. */
    ready: status.doc !== null && admin.readiness !== null,
    unavailable,
    /** Watching is on, waiting for macOS. */
    waiting: r?.pending === true,
    active: on && !vpn && !status.error && r?.active === true,
    problem: r?.problem ?? (on && !r?.active && !r?.pending ? "Browser chats setup isn’t finished." : undefined),
    lastCapture: r?.last_capture,
    lastSource: relaySources[r?.last_source ?? ""],
    reload: status.reload,
    loading: status.loading,
    watching: on && r?.active && r.providers.length > 0 ? `Watching ${new Intl.ListFormat("en", { type: "conjunction" }).format(r.providers.map(toolName))}` : undefined,
    statusError: status.error ?? (!question ? cli.error : null),
    busy,
    change,
    dialog,
  };
}

/**
 * Settings → Browser Chats: Claude and ChatGPT in browsers and their desktop apps, through the local
 * relay, the only lane the developer opts into. The switch is held for Settings' save bar (`checked`
 * is what it shows, saved or not); Save makes the change through `chats.change`.
 */
export default function BrowserChats({ chats, checked, disabled, onChange }: { chats: ReturnType<typeof useBrowserChats>; checked: boolean; disabled: boolean; onChange: (on: boolean) => void }) {
  const { platform } = useApp();

  if (chats.unavailable) {
    return (
      <Card>
        <Note className="px-6 py-4">{platform.strings.relayUnavailable}</Note>
      </Card>
    );
  }

  return (
    <>
      <Card>
        <SettingRow
          className="items-center"
          title={SWITCH}
          description={chats.vpn ? (
            <span role="status" id="relay-vpn-status">
              {chats.on
                ? "Browser chats stopped. Your VPN may be blocking Catalyst. It will try again when you disconnect."
                : "Turn off your VPN to use browser chats."}
            </span>
          ) : chats.statusError ? "Couldn’t check browser chats" : chats.problem ? `Failed. ${chats.problem}` : chats.waiting ? "Waiting for administrator approval" : chats.active ? (checked ? "On" : "Save to turn off") : checked ? "Save to turn on" : "Off"}
          control={<Switch checked={checked} aria-label={SWITCH} aria-describedby={chats.vpn ? "relay-vpn-status" : undefined} disabled={disabled || chats.busy || !chats.ready || (chats.vpn && !checked && !chats.on)} onCheckedChange={onChange} />}
        />
        {(chats.vpn || chats.on || chats.waiting || chats.problem) && (
          <div className="flex flex-wrap items-center gap-3 border-t px-6 py-4">
            <div className="mr-auto text-sm text-secondary-foreground" role="status">
              {chats.active && (
                <>
                  <p>{chats.watching}</p>
                  <p>{chats.lastCapture
                    ? `Last chat seen ${new Date(chats.lastCapture).toLocaleString()}${chats.lastSource ? ` · ${chats.lastSource}` : ""}`
                    : "No chats seen yet"}</p>
                </>
              )}
            </div>
            {(!chats.vpn || (chats.waiting && !chats.on)) && (chats.problem || chats.waiting) && (
              <Button variant="secondary" disabled={disabled || chats.busy} onClick={() => void chats.change(chats.waiting && !chats.on ? "disable" : "enable")}>
                {chats.waiting ? "Continue setup" : "Repair"}
              </Button>
            )}
            <Button variant="secondary" disabled={chats.loading || chats.busy} onClick={chats.reload}>Refresh status</Button>
          </div>
        )}
        <div className="border-t px-6 py-4">
          <Explain question="How does it work?"><p>{platform.strings.relayHowItWorks}</p></Explain>
        </div>
      </Card>
      <ErrorNote message={chats.statusError} />
    </>
  );
}
