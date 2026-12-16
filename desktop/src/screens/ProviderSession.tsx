import { useEffect, useRef, useState } from "react";
import { messageOf } from "../cli/bridge";
import type { BundledSessions, ProtectionAttempt } from "../platform/types";
import { Button } from "../ui/controls";
import { Note } from "../ui/layout";
import { Badge, ErrorNote, Modal, Spinner, toolName } from "../ui/parts";
import { useShell } from "../ui/window";

export function ProviderSession({ provider, sessions, onClose }: {
  provider: string;
  sessions: BundledSessions;
  onClose: (verified: "bundled" | "external" | null) => void;
}) {
  const shell = useShell();
  const [test, setTest] = useState<(ProtectionAttempt & { external: boolean }) | null>(null);
  const [verified, setVerified] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [copied, setCopied] = useState(false);
  const [expired, setExpired] = useState(false);
  const alive = useRef(true);
  const active = useRef<string | null>(null);
  const name = toolName(provider);
  const title = `Verify ${name} protection`;
  const verifiedSurface = verified ? (test?.external ? "external" : "bundled") : null;

  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
      if (active.current) void sessions.cancel(active.current).catch(() => undefined);
    };
  }, [sessions]);

  useEffect(() => {
    if (!test || verified || expired) return;
    let current = true;
    let pending = false;
    async function check() {
      if (!test || pending) return;
      pending = true;
      try {
        const proof = await sessions.status(test.attempt);
        if (!current) return;
        if (proof.verified === true && proof.session_id) {
          active.current = null;
          setVerified(true);
          setError(null);
        }
      } catch (e) {
        if (current) setError(messageOf(e));
      } finally {
        pending = false;
      }
    }
    const timer = window.setInterval(() => void check(), 2000);
    const timeout = window.setTimeout(() => {
      current = false;
      setExpired(true);
    }, 300_000);
    const recheck = () => { void check(); };
    window.addEventListener("focus", recheck);
    recheck();
    return () => {
      current = false;
      window.clearInterval(timer);
      window.clearTimeout(timeout);
      window.removeEventListener("focus", recheck);
    };
  }, [expired, sessions, test, verified]);

  async function start(external: boolean) {
    if (busy) return;
    setBusy(true);
    setError(null);
    setCopied(false);
    try {
      if (active.current) {
        await sessions.cancel(active.current);
        active.current = null;
      }
      setTest(null);
      setExpired(false);
      const receipt = await sessions.launch(provider, null, external);
      if (!receipt) throw new Error("OpenBox could not start the protection test.");
      if (!alive.current) {
        await sessions.cancel(receipt.attempt);
        return;
      }
      active.current = receipt.attempt;
      setTest({ ...receipt, external });
    } catch (e) {
      if (alive.current) setError(messageOf(e));
    } finally {
      if (alive.current) setBusy(false);
    }
  }

  async function restart() {
    if (!test || busy) return;
    setBusy(true);
    setError(null);
    try {
      await sessions.restart(test.attempt);
    } catch (e) {
      setError(messageOf(e));
    } finally {
      setBusy(false);
    }
  }

  async function copy() {
    if (!test) return;
    try {
      await navigator.clipboard.writeText(test.workspace);
      setCopied(true);
    } catch {
      setError("Could not copy the folder path. Select and copy it manually.");
    }
  }

  return <Modal label={title} title={title} wide actions={
    <>
      <Button variant="secondary" disabled={busy} onClick={() => onClose(verifiedSurface)}>{verified ? "Close" : "Cancel Test"}</Button>
      {verified ? <Button variant="primary" onClick={() => { onClose(verifiedSurface); shell.navigate("sessions"); }}>View Sessions</Button>
        : (!test || expired) && <>
          <Button variant="secondary" disabled={busy} onClick={() => void start(true)}>Use Existing App</Button>
          <Button variant="primary" disabled={busy} onClick={() => void start(false)}>{busy && <Spinner />}{expired ? "Try Again" : "Start Bundled Session"}</Button>
        </>}
    </>
  }>
    <Note>OpenBox waits for a fresh hook event from a new session in this test workspace.</Note>
    {provider === "muse" && <Note>Complete Muse’s workspace trust prompt. If Muse asks you to restart, close that session and open a new one in the same test folder.</Note>}
    {test?.external && !verified && !expired && <>
      <Note>Open this folder in your existing {name} app and start a new session there.</Note>
      <div className="flex items-center gap-3">
        <code className="min-w-0 flex-1 wrap-anywhere text-xs select-all">{test.workspace}</code>
        <Button size="sm" variant="secondary" onClick={() => void copy()}>{copied ? "Copied" : "Copy Folder"}</Button>
      </div>
    </>}
    {!verified && test && !expired && <div className="flex flex-wrap items-center gap-3">
      <Note role="status"><Spinner /> Waiting for {test.external ? "the existing app" : "the bundled session"} to send a hook event…</Note>
      {!test.external && provider === "muse" && <Button size="sm" variant="secondary" disabled={busy} onClick={() => void restart()}>Reopen Test Session</Button>}
    </div>}
    {verified && <div role="status"><Badge tone="ok" dot>Protection verified</Badge><Note>OpenBox received a hook event from {test?.external ? "the existing app" : "the bundled session"}.</Note></div>}
    {expired && <Note role="status">OpenBox didn’t receive a hook event. Complete the provider’s trust steps, then try again or open Diagnostics.</Note>}
    <ErrorNote message={error} />
  </Modal>;
}
