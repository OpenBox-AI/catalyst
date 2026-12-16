import { useEffect, useRef, useState, type ReactNode } from "react";
import { Switch } from "@/components/ui/switch";
import { STATUS_SUMMARY_ARGS, useApp, useCli, useDocument } from "../app-context";
import { isStatus } from "../cli/types";
import { Button } from "../ui/controls";
import { Disclosure } from "../ui/disclosure";
import { Note, SettingRow } from "../ui/layout";
import { Card, ErrorNote, Modal, Spinner, adminManualOf, adminPlanOf, toolName, useAdminFlow } from "../ui/parts";

const SWITCH = "Watch Claude and ChatGPT in browsers and desktop apps";

export type RelayChange = "enable" | "disable";

/** The question each direction asks before anything changes. */
const QUESTION: Record<RelayChange, string> = {
  enable: "Watch Browser Chats?",
  disable: "Stop Watching Browser Chats?",
};

/**
 * Browser Chats' saved state and the change that turns it on or off. `change` asks first; Continue
 * runs `relay enable` or `relay disable`, then the administrator step it stages (the macOS prompt)
 * right away. `relay disable` restores the system proxy in that step and stops the relay once it is
 * done, so it runs once more after it. The promise settles true once the change is made, false when
 * it is cancelled. Settings calls it on Save and shows `dialog` while it runs.
 */
export function useBrowserChats() {
  const { platform, uninstallPending } = useApp();
  const status = useDocument(uninstallPending ? null : STATUS_SUMMARY_ARGS, isStatus);
  const cli = useCli();
  const [asking, setAsking] = useState<RelayChange | null>(null);
  const [pending, setPending] = useState<RelayChange | null>(null);
  const approveStaged = useRef(false);
  const settle = useRef<((done: boolean) => void) | null>(null);
  const admin = useAdminFlow(() => void afterAdmin(), () => {
    setPending(null);
    finish(false);
  });

  function finish(done: boolean) {
    settle.current?.(done);
    settle.current = null;
  }

  async function afterAdmin() {
    if (pending === "disable") await cli.run(["relay", "disable"]);
    setPending(null);
    status.reload();
    finish(true);
  }

  async function proceed(to: RelayChange) {
    const out = await cli.run(["relay", to]);
    if (!out || out.kind !== "result" || !out.ok) return;
    setAsking(null);
    const plan = adminPlanOf(out.events);
    if (!plan) {
      status.reload();
      finish(true);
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
    setAsking(to);
    return new Promise((resolve) => {
      settle.current = resolve;
    });
  }

  const r = status.doc?.relay;
  const unavailable = (admin.readiness !== null && !admin.readiness.ready) || (r !== undefined && !r.available);
  const on = r?.consent === "granted";
  const busy = cli.busy || admin.busy;
  const shown = asking ?? pending;
  const question = shown && (asking !== null || admin.plan !== null) ? QUESTION[shown] : null;
  const error = admin.plan ? admin.error : cli.error;
  const manual = admin.plan !== null && admin.error !== null && admin.manual.length > 0;

  const dialog: ReactNode = shown && question && (
    <Modal
      label={question}
      title={question}
      actions={
        <>
          {manual && (
            <Button variant="secondary" className="sm:mr-auto" onClick={() => void admin.checkAgain()} disabled={busy}>
              Check Again
            </Button>
          )}
          <Button variant="secondary" onClick={cancel} disabled={busy}>
            Cancel
          </Button>
          <Button variant="primary" onClick={() => void (admin.plan ? admin.approve() : proceed(shown))} disabled={busy}>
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
    /** The status and this build's readiness are known, so the switch can be offered. */
    ready: status.doc !== null && admin.readiness !== null,
    unavailable,
    /** Watching is on, waiting for macOS. */
    waiting: on && r?.active === false,
    watching: on && r?.active && r.providers.length > 0 ? `Watching ${new Intl.ListFormat("en", { type: "conjunction" }).format(r.providers.map(toolName))}` : undefined,
    statusError: status.error,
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
          description={chats.waiting ? "Waiting for administrator approval" : chats.watching}
          control={<Switch checked={checked} aria-label={SWITCH} disabled={disabled || chats.busy || !chats.ready} onCheckedChange={onChange} />}
        />
        <div className="border-t px-6 py-4">
          <Disclosure summary="How It Works">
            <p className="max-w-(--width-md) text-xs text-muted-foreground">{platform.strings.relayHowItWorks}</p>
          </Disclosure>
        </div>
      </Card>
      <ErrorNote message={chats.statusError} />
    </>
  );
}
