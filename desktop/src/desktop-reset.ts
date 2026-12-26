const UNINSTALL_PENDING = "openbox.uninstall-pending";
const LANE_FAILURE = "openbox.uninstall-lane-failure";
const RECEIPT = "openbox.uninstall-receipt";

/** How many items the last removal attempt reported in each outcome. Only counts are kept: the items
 *  themselves name paths and configuration, which never belong in WebView storage. */
export interface RemovalCounts {
  removed: number;
  retained: number;
  failed: number;
  unknown: number;
}

export function lastRemovalCounts(): RemovalCounts | null {
  try {
    const raw = localStorage.getItem(RECEIPT);
    if (!raw) return null;
    const v = JSON.parse(raw) as Partial<RemovalCounts>;
    const n = (x: unknown) => (typeof x === "number" && Number.isInteger(x) && x >= 0 ? x : null);
    const counts = { removed: n(v.removed), retained: n(v.retained), failed: n(v.failed), unknown: n(v.unknown) };
    return Object.values(counts).every((c) => c !== null) ? counts as RemovalCounts : null;
  } catch {
    return null;
  }
}

/** Adds one attempt's counts to what earlier attempts of this uninstall reported, so a step completed
 *  before a restart stays recorded. */
export function recordRemovalCounts(counts: RemovalCounts) {
  const before = lastRemovalCounts();
  const next = before ? {
    removed: before.removed + counts.removed,
    retained: counts.retained,
    failed: counts.failed,
    unknown: counts.unknown,
  } : counts;
  try {
    localStorage.setItem(RECEIPT, JSON.stringify(next));
  } catch {
    // The current window still shows this attempt's items.
  }
}

// Retain the CLI's lane diagnosis across a window restart. The inventory and
// step log can contain configuration and never belong in WebView storage.
export function lastLaneFailure(): string | null {
  try { return localStorage.getItem(LANE_FAILURE); } catch { return null; }
}

export function rememberLaneFailure(message: string | null) {
  try {
    if (message) localStorage.setItem(LANE_FAILURE, message.slice(0, 2048));
    else localStorage.removeItem(LANE_FAILURE);
  } catch {
    // The current window still displays the CLI error.
  }
}

export function hasPendingUninstall(): boolean {
  try {
    return localStorage.getItem(UNINSTALL_PENDING) === "true";
  } catch {
    return false;
  }
}

export function markUninstallPending() {
  localStorage.setItem(UNINSTALL_PENDING, "true");
}

/** Forgets an uninstall that never started (the web page, which cannot run one). */
export function clearUninstallPending() {
  try {
    localStorage.removeItem(LANE_FAILURE);
    localStorage.removeItem(RECEIPT);
    localStorage.removeItem(UNINSTALL_PENDING);
  } catch {
    // Storage that cannot be written holds no pending mark either.
  }
}

/** Clear this WebView's storage, keeping recovery available until the last write succeeds. */
export function clearDesktopStorage() {
  sessionStorage.clear();
  for (const key of Object.keys(localStorage)) {
    if (key !== UNINSTALL_PENDING) localStorage.removeItem(key);
  }
  localStorage.removeItem(UNINSTALL_PENDING);
}
