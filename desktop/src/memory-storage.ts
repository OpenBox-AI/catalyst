/** A Storage kept in `memory` and nowhere else: a tour's example session's own storage, the simulated
 *  web page's `localStorage`, and this window's stand-in when its own cannot be reached. */
export function memoryStorage(memory = new Map<string, string>()): Storage {
  return {
    getItem: (key) => memory.get(key) ?? null,
    setItem: (key, value) => void memory.set(key, String(value)),
    removeItem: (key) => void memory.delete(key),
    clear: () => memory.clear(),
    key: (index) => [...memory.keys()][index] ?? null,
    get length() { return memory.size; },
  };
}

/** This window's stand-in for localStorage, made once, so it is the same store on every read. */
let standIn: Storage | null = null;

/** This Mac's localStorage, or, where it cannot be reached, one in-memory stand-in for this window, so
 *  nothing breaks and a choice saved in it still holds until the window closes. */
export function windowStorage(): Storage {
  try {
    return window.localStorage;
  } catch {
    standIn ??= memoryStorage();
    return standIn;
  }
}
