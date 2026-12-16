// Simulated pages keep the app's setup checkpoint and appearance in memory: each start (or tour scene)
// is a known state, nothing leaks between viewers or into a live page's storage, and a page whose
// storage is blocked (an offline file opened from disk) still works. Importing this module installs it.
import { memoryStorage } from "../../memory-storage";
const memory = new Map<string, string>();
Object.defineProperty(window, "localStorage", { value: memoryStorage(memory), configurable: true });

export const THEME_KEY = "openbox.theme";
/** Forget everything but the appearance, so a scene starts as a fresh launch would. */
export function resetStorage() {
  const theme = memory.get(THEME_KEY);
  memory.clear();
  if (theme) memory.set(THEME_KEY, theme);
}
