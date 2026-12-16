const UNINSTALL_PENDING = "openbox.uninstall-pending";
const LANE_FAILURE = "openbox.uninstall-lane-failure";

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
