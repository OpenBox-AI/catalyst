
export type OnboardingMode = "standalone" | "org";

/** The setup steps, in order: the private beta's welcome (beta builds only, once), Welcome, the
 *  administrator step, who OpenBox is for, the agents, protection's settings, installing, then a first
 *  run's scan, Vault, Multiplayer and summary. */
export type OnboardingStep = "beta" | "welcome" | "admin" | "account" | "agents" | "settings" | "done" | "scan" | "vault" | "multiplayer" | "ready";

/** Setup is finished in this build. Nothing else is saved: an unfinished setup starts again at Welcome. */
export interface OnboardingProgress {
  schema_version: 2;
  complete: true;
  mode: OnboardingMode;
}

const STORAGE_KEY = "openbox.onboarding.v2";
/** What earlier builds saved. It is never read, so a Mac set up before goes through setup once more. */
const LEGACY_KEY = "openbox.onboarding.v1";
const MODES = new Set<OnboardingMode>(["standalone", "org"]);

/** The finished setup, or null when setup has to run, including when storage cannot be read. */
export function readOnboardingProgress(): OnboardingProgress | null {
  try {
    const raw = window.localStorage.getItem(STORAGE_KEY);
    if (!raw) return null;
    const value: unknown = JSON.parse(raw);
    if (!value || typeof value !== "object") return null;
    const progress = value as Record<string, unknown>;
    if (progress.schema_version !== 2 || progress.complete !== true || !MODES.has(progress.mode as OnboardingMode)) return null;
    return { schema_version: 2, complete: true, mode: progress.mode as OnboardingMode };
  } catch {
    return null;
  }
}

export function markOnboardingComplete(mode: OnboardingMode) {
  const progress: OnboardingProgress = { schema_version: 2, complete: true, mode };
  window.localStorage.setItem(STORAGE_KEY, JSON.stringify(progress));
  window.localStorage.removeItem(LEGACY_KEY);
}

/** Forgets the finished setup, so setup runs again. */
export function clearOnboardingProgress() {
  window.localStorage.removeItem(STORAGE_KEY);
  window.localStorage.removeItem(LEGACY_KEY);
}
