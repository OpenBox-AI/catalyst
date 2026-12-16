// The one contract between the native app menu (src-tauri) and the web window. Native emits the
// `menu` event with an item's id (the ids below); the web reports what the menu shows through the
// `set_menu_state` command. Labels, order and shortcuts live on the native side.

/** The place the window shows, as the View menu checks it. */
export type MenuSection = "overview" | "attention" | "sessions" | "activity" | "finops" | "rules" | "protection" | "resources" | "storage" | "vault" | "settings";

/** One optional FinOps column, as the View → Columns submenu shows it. */
export interface MenuColumn {
  name: string;
  checked: boolean;
}

/** What the native menu needs to know to enable, check, relabel or add its items. */
export interface MenuState {
  section: MenuSection;
  /** The Session menu exists. */
  sessionOpen: boolean;
  /** Session → Release… is disabled. */
  sessionReleased: boolean;
  /** View reads "Show Sidebar" instead of "Hide Sidebar". */
  sidebarHidden: boolean;
  /** The View → Columns submenu, one checkbox item per column. */
  finopsColumns: MenuColumn[];
}

/** The ids the native menu sends that the window itself answers; screens answer the rest
 *  (`new-rule`, `choose-repository`, `recheck-rules`, `finops-filters`, `finops-column:<name>`,
 *  `session:edit-goal`, `session:add-rule`, `session:protect-files`, `session:release`). */
export type ShellMenuId = `section:${Exclude<MenuSection, "settings">}` | "settings" | "about" | "updates" | "feedback" | "find" | "refresh" | "toggle-sidebar" | "tour:product" | "tour:page";

/** The native menu, present only inside the app; elsewhere (tests, the replay page, a browser) the
 *  window answers the same shortcuts from the keyboard instead. */
export interface MenuBridge {
  /** Listens for the `menu` event; resolves once the listener is registered, with its unlisten. */
  listen(onCommand: (id: string) => void): Promise<() => void>;
  /** Sends `set_menu_state`. Native delivers a menu id chosen while the window was closed only after
   *  the first call, so the window sends one as soon as it listens. */
  setState(state: MenuState): Promise<void>;
}
