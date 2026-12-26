import { useCallback, useEffect, useRef, useState } from "react";
import { useApp } from "../app-context";
import { messageOf } from "../cli/bridge";
import type { SetupPrerequisites } from "../platform/types";

/** Discovery starts no ingestion, refresh jobs or configuration writes. */
export function useSetupPrerequisites(enabled = true, completed = false) {
  const { platform } = useApp();
  const [doc, setDoc] = useState<SetupPrerequisites | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [loading, setLoading] = useState(enabled);
  const [revision, setRevision] = useState(0);
  const generation = useRef(0);
  const reload = useCallback(() => {
    if (!enabled) return;
    const turn = ++generation.current;
    setRevision(turn);
    setLoading(true);
    setError(null);
    void platform.setupPrerequisites(completed).then((next) => {
      if (next.setup_blocked_reason !== undefined && typeof next.setup_blocked_reason !== "string") throw new Error(`Catalyst couldn’t check this ${platform.strings.device} is ready. Try again.`);
      if (turn === generation.current) setDoc(next);
    }).catch((e: unknown) => {
      if (turn === generation.current) setError(messageOf(e));
    }).finally(() => {
      if (turn === generation.current) setLoading(false);
    });
  }, [enabled, completed, platform]);
  useEffect(() => {
    reload();
    return () => { generation.current += 1; };
  }, [reload]);
  useEffect(() => {
    if (!enabled || !platform.agentDownloads) return;
    let live = true;
    let off: (() => void) | undefined;
    void platform.agentDownloads.subscribe((next) => {
      if (live && next.phase === "ready") reload();
    }).then((dispose) => {
      if (live) off = dispose;
      else dispose();
    }).catch(() => { /* The row handles a disconnected download subscription. */ });
    return () => { live = false; off?.(); };
  }, [enabled, platform, reload]);
  return { doc, error, loading, reload, revision };
}

/**
 * Whether setup's Remove Catalyst has anything to remove: finished or interrupted setup, paused
 * protection, or an agent with OpenBox hooks. A first run on a clean computer has none. When the
 * check itself failed nothing is known, so the way out stays.
 */
export function hasInstallToRemove({ doc, error }: { doc: SetupPrerequisites | null; error: string | null }): boolean {
  if (!doc) return error !== null;
  return doc.setup_complete === true || doc.recovery_required === true || doc.protection_suspended === true
    || !!doc.transaction
    || doc.tools.some((tool) => tool.governed || (!!tool.hooks_state && tool.hooks_state !== "missing"));
}
