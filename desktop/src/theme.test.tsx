// @vitest-environment jsdom
import { StrictMode } from "react";
import { act, fireEvent, render, screen } from "@testing-library/react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { memoryStorage } from "./memory-storage";
import { initializeTheme, setAppearance, useTheme } from "./theme";

/** Settings' Light and Dark choices. */
function Control() {
  const { setAppearance } = useTheme();
  return (
    <>
      <button type="button" onClick={() => setAppearance("light")}>Light</button>
      <button type="button" onClick={() => setAppearance("dark")}>Dark</button>
    </>
  );
}

describe("desktop theme", () => {
  let media: MediaQueryList;
  let changes: EventTarget;

  function systemTheme(dark: boolean) {
    Object.defineProperty(media, "matches", { value: dark, configurable: true });
    act(() => changes.dispatchEvent(new Event("change")));
  }

  beforeEach(() => {
    localStorage.clear();
    document.documentElement.dataset.theme = "auto";
    document.documentElement.style.colorScheme = "";
    changes = new EventTarget();
    media = { matches: false, addEventListener: changes.addEventListener.bind(changes), removeEventListener: changes.removeEventListener.bind(changes) } as MediaQueryList;
    vi.stubGlobal("matchMedia", vi.fn(() => media));
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    delete document.documentElement.dataset.theme;
    document.documentElement.style.colorScheme = "";
  });

  it.each([false, true])("applies system appearance before rendering, dark=%s", (dark) => {
    systemTheme(dark);
    initializeTheme();
    expect(document.documentElement.dataset.theme).toBe(dark ? "dark" : "light");
    expect(document.documentElement.style.colorScheme).toBe(dark ? "dark" : "light");
    expect(localStorage.getItem("openbox.theme")).toBeNull();
  });

  it("follows system changes until the user chooses and restores that choice on relaunch", () => {
    const view = render(<StrictMode><Control /></StrictMode>);
    systemTheme(true);
    fireEvent.click(screen.getByRole("button", { name: "Light" }));
    expect(document.documentElement.dataset.theme).toBe("light");
    expect(localStorage.getItem("openbox.theme")).toBe("light");
    systemTheme(false);
    systemTheme(true);
    expect(document.documentElement.dataset.theme).toBe("light");
    view.unmount();
    initializeTheme();
    render(<Control />);
    fireEvent.click(screen.getByRole("button", { name: "Dark" }));
    expect(document.documentElement.dataset.theme).toBe("dark");
    expect(document.documentElement.style.colorScheme).toBe("dark");
    expect(localStorage.getItem("openbox.theme")).toBe("dark");
    systemTheme(false);
    expect(document.documentElement.dataset.theme).toBe("dark");
  });

  it("ignores invalid saved values", () => {
    localStorage.setItem("openbox.theme", "invalid");
    systemTheme(true);
    initializeTheme();
    expect(document.documentElement.dataset.theme).toBe("dark");
  });

  it("still switches and ignores system changes when storage is unavailable", () => {
    vi.spyOn(Storage.prototype, "getItem").mockImplementation(() => { throw new Error("denied"); });
    vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("denied"); });
    initializeTheme();
    render(<Control />);
    fireEvent.click(screen.getByRole("button", { name: "Dark" }));
    systemTheme(true);
    systemTheme(false);
    expect(document.documentElement.dataset.theme).toBe("dark");
    fireEvent.click(screen.getByRole("button", { name: "Light" }));
    expect(document.documentElement.dataset.theme).toBe("light");
  });

  it("draws the window in a choice saved to its own storage by name, as the session saves it, though that storage refuses it", () => {
    render(<Control />);
    const refuse = vi.spyOn(Storage.prototype, "setItem").mockImplementation(() => { throw new Error("full"); });
    act(() => setAppearance("dark", window.localStorage));
    expect(document.documentElement.dataset.theme).toBe("dark");
    // Once storage keeps a choice again, that one is the window's.
    refuse.mockRestore();
    act(() => setAppearance("system", window.localStorage));
    expect(document.documentElement.dataset.theme).toBe("light");
  });

  it("keeps a choice saved to another session's storage to that session", () => {
    render(<Control />);
    const example = memoryStorage();
    act(() => setAppearance("dark", example));
    expect(example.getItem("openbox.theme")).toBe("dark");
    expect(document.documentElement.dataset.theme).toBe("light");
    expect(localStorage.getItem("openbox.theme")).toBeNull();
  });

  it("offers System, Light and Dark, with System the default, and keeps the choice for relaunch", () => {
    let api!: ReturnType<typeof useTheme>;
    function Probe() {
      api = useTheme();
      return null;
    }
    render(<Probe />);
    expect(api.appearance).toBe("system");
    systemTheme(true);
    expect(document.documentElement.dataset.theme).toBe("dark");
    act(() => api.setAppearance("light"));
    expect(api.appearance).toBe("light");
    expect(document.documentElement.dataset.theme).toBe("light");
    expect(localStorage.getItem("openbox.theme")).toBe("light");
    systemTheme(true);
    expect(document.documentElement.dataset.theme).toBe("light");
    act(() => api.setAppearance("system"));
    expect(localStorage.getItem("openbox.theme")).toBeNull();
    expect(document.documentElement.dataset.theme).toBe("dark");
    systemTheme(false);
    expect(document.documentElement.dataset.theme).toBe("light");
  });

  it("reads the old dark-mode toggle's saved choice as that appearance", () => {
    localStorage.setItem("openbox.theme", "dark");
    let appearance = "";
    function Probe() {
      appearance = useTheme().appearance;
      return null;
    }
    render(<Probe />);
    expect(appearance).toBe("dark");
  });

  it("keeps every window that reads the appearance in step with one choice", () => {
    const seen: string[] = [];
    let set!: ReturnType<typeof useTheme>["setAppearance"];
    function A() {
      set = useTheme().setAppearance;
      return null;
    }
    function B() {
      seen.push(useTheme().appearance);
      return null;
    }
    render(<><A /><B /></>);
    act(() => set("dark"));
    expect(seen.at(-1)).toBe("dark");
  });

  it("removes the system listener when unmounted", () => {
    const view = render(<Control />);
    view.unmount();
    systemTheme(true);
    expect(document.documentElement.dataset.theme).toBe("light");
  });
});
