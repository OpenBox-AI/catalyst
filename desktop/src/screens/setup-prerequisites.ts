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
      if (next.setup_blocked_reason !== undefined && typeof next.setup_blocked_reason !== "string") throw new Error("Prerequisite checks returned an invalid setup restriction.");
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
