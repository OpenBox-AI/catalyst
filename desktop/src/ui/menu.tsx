import { createContext, useContext, useEffect, useId, useRef } from "react";
import type { MenuColumn, MenuState } from "../platform/menu";
import { SECTIONS } from "./sections";

// How app-menu commands reach screens, and how screens tell the menu what to show. The window (Shell)
// answers the ids it owns (sections, Settings, Find, Refresh, the sidebar, About, Updates, Feedback)
// and hands every other id to the screen that subscribed to it with useMenuCommand.

/** What a screen tells the native menu: whether a session page is open (the Session menu) and
 *  released (Release… disabled), and the FinOps columns (View → Columns). */
export type MenuStatePart = Partial<Pick<MenuState, "sessionOpen" | "sessionReleased" | "finopsColumns">>;
export type { MenuColumn };

type Handler = (arg: string) => void;

export interface MenuHub {
  /** Delivers a menu id to the screens that subscribed to it. One no screen took yet is kept for the
   *  next screen that subscribes to it, so ⌘N from Overview reaches Rules once Rules opens. */
  dispatch(id: string): void;
  /** Subscribes to an exact id, or with an id ending in ":" to every id under that prefix. */
  subscribe(id: string, handler: Handler): () => void;
  /** Drops a kept id: the window went somewhere else. */
  clearPending(): void;
  /** Sets one part of the menu state for `owner`, or removes it with null. */
  publish(owner: string, part: MenuStatePart | null): void;
}

/** The argument a subscription gets for `id`, or null when it does not match. */
function matchOf(subscribed: string, id: string): string | null {
  if (subscribed.endsWith(":")) return id.startsWith(subscribed) && id.length > subscribed.length ? id.slice(subscribed.length) : null;
  return subscribed === id ? "" : null;
}

/** A hub for one window; `onState` hears the merged menu state every screen published. */
export function createMenuHub(onState: (part: MenuStatePart) => void): MenuHub {
  const subscribers = new Set<{ id: string; handler: Handler }>();
  const parts = new Map<string, MenuStatePart>();
  let pending: string | null = null;

  const deliver = (id: string) => {
    let taken = false;
    for (const s of [...subscribers]) {
      const arg = matchOf(s.id, id);
      if (arg === null) continue;
      taken = true;
      s.handler(arg);
    }
    return taken;
  };

  return {
    dispatch(id) {
      pending = deliver(id) ? null : id;
    },
    subscribe(id, handler) {
      const entry = { id, handler };
      subscribers.add(entry);
      if (pending !== null) {
        const arg = matchOf(id, pending);
        if (arg !== null) {
          pending = null;
          handler(arg);
        }
      }
      return () => {
        subscribers.delete(entry);
      };
    },
    clearPending() {
      pending = null;
    },
    publish(owner, part) {
      if (part) parts.set(owner, part);
      else parts.delete(owner);
      onState(Object.assign({}, ...parts.values()) as MenuStatePart);
    },
  };
}

export const MenuHubContext = createContext<MenuHub | null>(null);

/**
 * Runs `handler` when the app menu (or its shortcut) sends `id` while this screen is shown. `id` is
 * exact (`"session:release"`, `"new-rule"`), or a prefix ending in ":" whose handler gets the rest
 * (`useMenuCommand("finops-column:", (name) => toggle(name))`). Outside the app window it does nothing.
 */
export function useMenuCommand(id: string, handler: (arg: string) => void) {
  const hub = useContext(MenuHubContext);
  const latest = useRef(handler);
  useEffect(() => {
    latest.current = handler;
  }, [handler]);
  useEffect(() => hub?.subscribe(id, (arg) => latest.current(arg)), [hub, id]);
}

/**
 * Tells the native menu what this screen shows, for as long as it is shown: a session page publishes
 * `{ sessionOpen: true, sessionReleased }`, FinOps its `finopsColumns`. Publishes again only when a
 * value changes, and takes its part back when the screen goes.
 */
export function useMenuState(part: MenuStatePart) {
  const hub = useContext(MenuHubContext);
  const owner = useId();
  const key = JSON.stringify(part);
  useEffect(() => {
    if (!hub) return;
    hub.publish(owner, JSON.parse(key) as MenuStatePart);
  }, [hub, owner, key]);
  useEffect(() => () => hub?.publish(owner, null), [hub, owner]);
}

type KeyPress = Pick<KeyboardEvent, "key" | "metaKey" | "ctrlKey" | "altKey" | "shiftKey">;

/**
 * The menu id a key press stands for, for a window without the native menu (a browser, the replay
 * page): ⌘1–⌘9 and ⌘0 (the tenth) the sections, ⌘, Settings, ⌘F Find, ⌘R Refresh, ⌘N New Rule, ⌘O Choose Repository and
 * ⌃⌘S the sidebar; null for anything else.
 */
export function shortcutCommand(e: KeyPress): string | null {
  if (!e.metaKey || e.altKey || e.shiftKey) return null;
  const key = e.key.toLowerCase();
  if (e.ctrlKey) return key === "s" ? "toggle-sidebar" : null;
  const n = key === "0" ? 10 : Number(key);
  if (Number.isInteger(n) && n >= 1 && n <= SECTIONS.length) return `section:${SECTIONS[n - 1]!.key}`;
  const ids: Record<string, string> = { ",": "settings", f: "find", r: "refresh", n: "new-rule", o: "choose-repository" };
  return ids[key] ?? null;
}
