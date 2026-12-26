import type { RunCli } from "../app-context";
import type { OnboardingStep } from "../onboarding-progress";
import type { Platform } from "../platform/types";

/** Where the page's data comes from, chosen by `?data=`; live is the default. */
export type DataMode = "live" | "sim" | "fixtures" | "snapshot";

export function dataModeOf(query: URLSearchParams): DataMode {
  const asked = query.get("data");
  return asked === "sim" || asked === "fixtures" || asked === "snapshot" ? asked : "live";
}

/** What a data mode hands the page: the app's own services, plus what the page says about its data. */
export interface WebMode {
  runCli: RunCli;
  platform: Platform;
  /** The setup step to open at (`?onboarding=`), or undefined for the finished app. */
  setupStep?: OnboardingStep;
  /** The note shown on simulated data; live pages show the CLI binary instead. */
  label: string;
  /** Opens what the URL asks for (a section, a tab, a session) once the app is on screen. */
  afterRender?: () => void;
  /** Simulated data only: puts the simulated Mac and the page's storage back to a Mac that has never run
   *  OpenBox, for the page to open setup at Welcome again (the note's Start Over). */
  startOver?: () => void;
}

/** Clicks an element once it exists, giving up after `ms`. */
export async function waitFor<T extends Element>(find: () => T | null, ms = 4000): Promise<T | null> {
  const end = Date.now() + ms;
  while (Date.now() < end) {
    const found = find();
    if (found) return found;
    await new Promise((r) => setTimeout(r, 50));
  }
  return null;
}

const wait = (ms: number) => new Promise((resolve) => window.setTimeout(resolve, ms));

/** Opens ?section= (default Overview), then with ?session=1 the first listed session, then ?tab= by its
 *  name (alternatives split by "|"). */
export async function openFromUrl(query: URLSearchParams): Promise<void> {
  await wait(100);
  await openSection(query.get("section") ?? "Overview");
  if (query.get("session")) {
    await openFirstSession();
  }
  const tab = query.get("tab");
  if (tab) {
    await openView(tab);
  }
}

/** Opens `?section=` (alternatives split by "|", for a renamed section) in the sidebar. */
export async function openSection(names: string): Promise<boolean> {
  const nav = await waitFor(() => document.querySelector<HTMLElement>('nav[aria-label="Sections"]'));
  for (const name of names.split("|")) {
    const item = nav?.querySelector<HTMLButtonElement>(`button[aria-label="${CSS.escape(name === "Sessions" ? "Workspace" : name === "Protection" ? "Agents" : name)}"]`);
    if (item) {
      item.click();
      return true;
    }
  }
  return false;
}

/** Use the same rows and More menu as the recorded history view. */
export async function openFirstSession() {
  await wait(100);
  (await waitFor(() => document.querySelector<HTMLElement>("[data-session-row], main tbody tr[tabindex='0']")))?.click();
}

export async function openView(tab: string) {
  const names = tab.split("|");
  const match = (role: string) => [...document.querySelectorAll<HTMLElement>(`[role="${role}"]`)]
    .find((item) => names.includes(item.textContent?.trim() ?? "")) ?? null;
  const control = await waitFor(() => match("tab") ?? document.querySelector<HTMLElement>('button[aria-label="More actions"]'));
  if (control?.getAttribute("aria-label") === "More actions") {
    // Radix opens a menu on keydown or pointerdown, not a synthetic click.
    control.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true, cancelable: true }));
    (await waitFor(() => match("menuitem")))?.click();
  } else control?.click();
}
