import { useSyncExternalStore } from "react";
import { windowStorage } from "./memory-storage";

/**
 * The first five minutes after setup, kept on this Mac: the Getting Started card on Overview, and the
 * first-session tour, which is offered once, the first time a session shows up.
 *
 * - `started`: this Mac finished setup in a build with Getting Started, so Overview shows the card.
 * - `dismissed`: the person hid the card.
 * - `sessionTour`: the first-session tour was offered (and put off), or taken to the end.
 * - `scanned`: the person ran a protection scan from the card.
 * - `toured`: the pages whose own tour has shown (finished, skipped or closed), which it does by itself
 *   only the first time the person opens each page. Show Onboarding empties it.
 */
export interface GettingStarted {
  started: boolean;
  dismissed: boolean;
  sessionTour: "not_offered" | "offered" | "done";
  scanned: boolean;
  toured: readonly string[];
}

const KEY = "openbox.getting-started.v1";
const EMPTY: GettingStarted = { started: false, dismissed: false, sessionTour: "not_offered", scanned: false, toured: [] };
const TOURS = new Set<GettingStarted["sessionTour"]>(["not_offered", "offered", "done"]);

function rawState(): string | null {
  try {
    return windowStorage().getItem(KEY);
  } catch {
    return null;
  }
}

function parse(raw: string | null): GettingStarted {
  try {
    if (!raw) return EMPTY;
    const value = JSON.parse(raw) as Partial<Record<keyof GettingStarted, unknown>>;
    return {
      started: value.started === true,
      dismissed: value.dismissed === true,
      sessionTour: TOURS.has(value.sessionTour as GettingStarted["sessionTour"]) ? (value.sessionTour as GettingStarted["sessionTour"]) : "not_offered",
      scanned: value.scanned === true,
      toured: Array.isArray(value.toured) ? [...new Set(value.toured.filter((page): page is string => typeof page === "string"))] : [],
    };
  } catch {
    return EMPTY;
  }
}

/** The last state read and what it was read from, so a reader sees the same object until storage
 *  changes (useSyncExternalStore needs that), and a reset of storage elsewhere is still seen. */
let current: { raw: string | null; state: GettingStarted } | null = null;
/** Changes not saved because storage could not be written: they hold until the window closes. */
let unsaved: GettingStarted | null = null;
const listeners = new Set<() => void>();

export function readGettingStarted(): GettingStarted {
  if (unsaved) return unsaved;
  const raw = rawState();
  if (current?.raw !== raw) current = { raw, state: parse(raw) };
  return current.state;
}

/** Saves `change` over the current state and tells every reader. Unsaved (storage closed), it still
 *  holds until the window closes. */
export function updateGettingStarted(change: Partial<GettingStarted>) {
  const next = { ...readGettingStarted(), ...change };
  try {
    windowStorage().setItem(KEY, JSON.stringify(next));
    unsaved = null;
  } catch {
    unsaved = next;
  }
  for (const listener of listeners) listener();
}

/** Records that `page`'s own tour has shown, so it does not show by itself again. */
export function markPageToured(page: string) {
  const { toured } = readGettingStarted();
  if (!toured.includes(page)) updateGettingStarted({ toured: [...toured, page] });
}

/** Forgets Getting Started (a reset of the app's data, and tests). */
export function clearGettingStarted() {
  current = null;
  unsaved = null;
  try {
    windowStorage().removeItem(KEY);
  } catch {
    // Nothing saved to forget.
  }
  for (const listener of listeners) listener();
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => void listeners.delete(listener);
}

/** Getting Started, kept current. */
export function useGettingStarted(): GettingStarted {
  return useSyncExternalStore(subscribe, readGettingStarted, readGettingStarted);
}
