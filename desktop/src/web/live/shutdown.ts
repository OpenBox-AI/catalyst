// Stopping `npm run web` as quitting the app does: the live bridge closes (reads stop, a running change
// gets its grace period), then the server, then the process exits. It imports nothing, so a plain `node`
// process can run it as it is (the shutdown test does, to send it real signals).

/** The part of `process` the shutdown handlers need (tests pass a stand-in). */
export interface SignalTarget {
  on(signal: StopSignal, handler: () => void): unknown;
  off(signal: StopSignal, handler: () => void): unknown;
  exit(code: number): void;
}

/** Ctrl-C, `kill`, and closing the terminal. */
export type StopSignal = "SIGINT" | "SIGTERM" | "SIGHUP";
const STOP_SIGNALS: readonly StopSignal[] = ["SIGINT", "SIGTERM", "SIGHUP"];
/** The shell's exit status for each signal (128 + its number). */
const EXIT_CODE: Record<StopSignal, number> = { SIGHUP: 129, SIGINT: 130, SIGTERM: 143 };
/**
 * A stop signal this soon after the first is the same stop: a terminal Ctrl-C reaches the server twice
 * under `npm run web`, once from the terminal and once forwarded by npm, about a millisecond apart.
 */
export const REPEAT_MS = 1_000;

/**
 * Handles SIGINT, SIGTERM and SIGHUP: the first closes the bridge, then the server, then exits 130, 143
 * or 129. A repeat within REPEAT_MS is ignored; a stop signal after that is a deliberate hard stop and
 * exits at once, which can cut off a running change. Vite would otherwise exit on Ctrl-C or SIGHUP
 * without closing anything, and a change mid-write would lose its output pipe. Returns the unsubscribe.
 */
export function shutdownOnSignals(
  closeBridge: () => Promise<unknown>,
  closeServer: () => Promise<unknown>,
  proc: SignalTarget = process,
  now: () => number = Date.now,
): () => void {
  let stoppingSince: number | undefined;
  const stop = (signal: StopSignal) => {
    if (stoppingSince === undefined) {
      stoppingSince = now();
      void closeBridge()
        .catch(() => undefined)
        .then(closeServer)
        .catch(() => undefined)
        .finally(() => proc.exit(EXIT_CODE[signal]));
      return;
    }
    if (now() - stoppingSince <= REPEAT_MS) return;
    proc.exit(EXIT_CODE[signal]);
  };
  const handlers = STOP_SIGNALS.map((signal) => {
    const handler = () => stop(signal);
    proc.on(signal, handler);
    return [signal, handler] as const;
  });
  return () => handlers.forEach(([signal, handler]) => proc.off(signal, handler));
}
