import { windowStorage } from "./memory-storage";

/**
 * The private beta: a build made with `VITE_OPENBOX_BETA=1` (read when the UI is built, like every
 * `VITE_` value) shows the private beta welcome once, before setup, and a BETA badge in the sidebar.
 * Any other build shows neither.
 */
export function isBetaBuild(): boolean {
  return import.meta.env.VITE_OPENBOX_BETA === "1";
}

const WELCOME_KEY = "openbox.beta-welcome.v1";

/** The beta welcome is still to be shown on this Mac: a beta build whose welcome was never passed. */
export function showBetaWelcome(): boolean {
  if (!isBetaBuild()) return false;
  try {
    return windowStorage().getItem(WELCOME_KEY) === null;
  } catch {
    return true;
  }
}

/** The beta welcome was passed: setup starts at Welcome from now on. */
export function markBetaWelcomeSeen() {
  try {
    windowStorage().setItem(WELCOME_KEY, "seen");
  } catch {
    // Unsaved, it shows once more next time: nothing is lost.
  }
}
