import { useLayoutEffect, useSyncExternalStore } from "react";
import { windowStorage } from "./memory-storage";

/** The look the window is drawn in. */
export type Theme = "light" | "dark";
/** The developer's choice in Settings → General: follow the system (the default), or always one look. */
export type Appearance = "system" | Theme;

/** A saved "light" or "dark" is an explicit choice (the sidebar's old dark-mode switch saved the same
 *  values); no saved value means System. */
const STORAGE_KEY = "openbox.theme";
const SYSTEM_QUERY = "(prefers-color-scheme: dark)";

/** The choice for this window when its own storage could not keep it. */
let unsaved: Appearance | null = null;
const listeners = new Set<() => void>();

/** `storage` is this window's own (this Mac's localStorage, or its stand-in), whose choice the window is drawn in. */
const windows = (storage: Storage) => storage === windowStorage();

/** The appearance saved in `storage` (this window's own unless another is given). */
function readAppearance(storage: Storage = windowStorage()): Appearance {
  if (unsaved !== null && windows(storage)) return unsaved;
  try {
    const value = storage.getItem(STORAGE_KEY);
    return value === "light" || value === "dark" ? value : "system";
  } catch {
    return "system";
  }
}

function systemTheme(): Theme {
  return window.matchMedia?.(SYSTEM_QUERY).matches ? "dark" : "light";
}

function applyTheme(theme: Theme) {
  document.documentElement.dataset.theme = theme;
  document.documentElement.style.colorScheme = theme;
}

/** Saves the appearance and redraws every window part that reads it. Saved in another `storage` (a
 *  tour's example session's), it is that session's choice only: the window keeps its own look. The
 *  window's own storage is the default, and the session passes it too. */
export function setAppearance(appearance: Appearance, storage: Storage = windowStorage()) {
  const own = windows(storage);
  try {
    if (appearance === "system") storage.removeItem(STORAGE_KEY);
    else storage.setItem(STORAGE_KEY, appearance);
    if (own) unsaved = null;
  } catch {
    // The window still changes appearance when its storage cannot keep it; it is not kept for relaunch.
    if (own) unsaved = appearance;
  }
  for (const listener of listeners) listener();
}

function subscribeAppearance(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}

function subscribeSystem(listener: () => void) {
  const media = window.matchMedia?.(SYSTEM_QUERY);
  media?.addEventListener("change", listener);
  return () => media?.removeEventListener("change", listener);
}

/** Applies the saved appearance before the first render, so the window never flashes the other look. */
export function initializeTheme() {
  const appearance = readAppearance();
  applyTheme(appearance === "system" ? systemTheme() : appearance);
}

/** The appearance chosen in `storage` (this Mac's localStorage unless another is given), kept current;
 *  for Settings, which shows the choice without drawing the window in it. */
export function useAppearance(storage?: Storage): Appearance {
  return useSyncExternalStore(subscribeAppearance, () => readAppearance(storage));
}

/**
 * The window's appearance: `appearance` is the choice (System, Light or Dark), `theme` the look it
 * resolves to (System follows the operating system as it changes). `setAppearance` is for Settings.
 */
export function useTheme() {
  const appearance = useAppearance();
  const system = useSyncExternalStore(subscribeSystem, systemTheme);
  const theme: Theme = appearance === "system" ? system : appearance;

  useLayoutEffect(() => applyTheme(theme), [theme]);

  return { theme, appearance, setAppearance };
}
