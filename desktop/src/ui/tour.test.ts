// @vitest-environment jsdom
import type { Config } from "driver.js";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { TAP_HINT, TOUR_EDGE_PX, TOUR_TARGET_WAIT_MS, type TourDriveStep, clearOutline, drawOutline, startTour, stopRunningTour, tourConfig, tourRunning } from "./tour";

// driver.js runs for real; each config it is given is kept so a test can read what the tour asked for.
const configs = vi.hoisted(() => [] as Config[]);
vi.mock("driver.js", async (importOriginal) => {
  const real = await importOriginal<typeof import("driver.js")>();
  return {
    ...real,
    driver: (config: Config) => {
      configs.push(config);
      return real.driver(config);
    },
  };
});

function reduceMotion(on: boolean) {
  vi.spyOn(window, "matchMedia").mockImplementation((media: string) => ({
    matches: on && media === "(prefers-reduced-motion: reduce)",
    media,
    onchange: null,
    addEventListener: () => undefined,
    removeEventListener: () => undefined,
    addListener: () => undefined,
    removeListener: () => undefined,
    dispatchEvent: () => false,
  }));
}

const STEPS = [
  { element: "#one", popover: { title: "One", description: "The first step." } },
  { element: "#two", popover: { title: "Two", description: "The second step." } },
];

const popover = () => document.querySelector<HTMLElement>(".driver-popover");
const press = (key: string) => document.dispatchEvent(new KeyboardEvent("keyup", { key, bubbles: true }));
/** Enter or Space on the focused control, as a browser handles it on a button: the keys, then the click it
 *  fires (Enter on keydown, Space on keyup) unless a handler cancelled that key, which jsdom leaves out. */
function activate(key: "Enter" | " ") {
  const target = document.activeElement as HTMLElement;
  const down = target.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
  if (key === "Enter" && down) target.click();
  const up = target.dispatchEvent(new KeyboardEvent("keyup", { key, bubbles: true, cancelable: true }));
  if (key === " " && down && up) target.click();
}

describe("startTour", () => {
  beforeEach(() => {
    configs.length = 0;
    document.body.innerHTML = `<button id="one">One</button><button id="two">Two</button>`;
    reduceMotion(false);
  });
  afterEach(() => {
    stopRunningTour();
    vi.restoreAllMocks();
  });

  it("draws each step the moment it is asked for, with no motion, Reduce Motion or not", async () => {
    // driver.js's animated move draws the popover from frame callbacks, which a window that is not painting
    // holds back; with none, a step is up as soon as Next is pressed, and placed once that task has run.
    for (const reduce of [false, true]) {
      reduceMotion(reduce);
      expect(tourConfig(STEPS).animate).toBe(false);
    }
    const frames = vi.spyOn(window, "requestAnimationFrame");
    const onShown = vi.fn();
    startTour(STEPS, { onClose: () => undefined, onShown });
    expect(configs.at(-1)?.animate).toBe(false);
    popover()?.querySelector<HTMLElement>(".driver-popover-next-btn")?.click();
    expect(popover()?.querySelector(".driver-popover-title")?.textContent).toBe("Two");
    expect(onShown).toHaveBeenCalledOnce();
    await Promise.resolve();
    // The tour itself asked for no frame to show or place it.
    expect(frames.mock.calls.filter(([callback]) => String(callback).includes("settle"))).toEqual([]);
  });

  it("keeps driver.js's keyboard, its three buttons and Mac wording", () => {
    const config = tourConfig(STEPS);
    expect(config).toMatchObject({
      allowKeyboardControl: true,
      showProgress: true,
      progressText: "{{current}} of {{total}}",
      showButtons: ["previous", "next", "close"],
      nextBtnText: "Next",
      prevBtnText: "Back",
      doneBtnText: "Done",
      closeBtnLabel: "Close tour",
      popoverClass: "openbox-tour",
      overlayColor: "var(--scrim)",
    });
  });

  it("draws a step as Catalyst's popover with shadcn button styles on driver.js's own buttons", () => {
    startTour(STEPS, { onClose: () => undefined });
    const box = popover();
    expect(box?.classList.contains("openbox-tour")).toBe(true);
    expect(box?.querySelector(".driver-popover-title")?.textContent).toBe("One");
    expect(box?.querySelector(".driver-popover-progress-text")?.textContent).toBe("1 of 2");
    const next = box?.querySelector<HTMLElement>(".driver-popover-next-btn");
    const back = box?.querySelector<HTMLElement>(".driver-popover-prev-btn");
    const close = box?.querySelector<HTMLElement>(".driver-popover-close-btn");
    expect(next?.textContent).toBe("Next");
    expect(back?.textContent).toBe("Back");
    expect(close?.getAttribute("aria-label")).toBe("Close tour");
    // The stock classes stay, so driver.js still finds its buttons; the shadcn ones are added.
    expect([...(next?.classList ?? [])]).toEqual(expect.arrayContaining(["driver-popover-next-btn", "bg-primary", "text-primary-foreground", "h-8"]));
    expect([...(back?.classList ?? [])]).toEqual(expect.arrayContaining(["driver-popover-prev-btn", "bg-secondary", "h-8"]));
    expect([...(close?.classList ?? [])]).toEqual(expect.arrayContaining(["driver-popover-close-btn", "size-6"]));
  });

  it.each([
    ["the Close button", "close", () => popover()?.querySelector<HTMLElement>(".driver-popover-close-btn")?.click()],
    ["Esc", "escape", () => press("Escape")],
    ["Done on the last step", "done", () => {
      popover()?.querySelector<HTMLElement>(".driver-popover-next-btn")?.click();
      popover()?.querySelector<HTMLElement>(".driver-popover-next-btn")?.click();
    }],
  ])("tells the caller when the person ends it with %s", (_how, reason, end) => {
    const onClose = vi.fn();
    startTour(STEPS, { onClose });
    end();
    expect(onClose).toHaveBeenCalledExactlyOnceWith(reason);
    expect(tourRunning()).toBe(false);
    expect(popover()).toBeNull();
  });

  it("steps with the arrow keys", async () => {
    // Without motion each step is drawn at once. driver.js takes one arrow key per frame, so a person's
    // presses always land; the test waits a frame before each one.
    reduceMotion(true);
    const frame = () => new Promise((done) => setTimeout(done, 20));
    startTour(STEPS, { onClose: () => undefined });
    await frame();
    press("ArrowRight");
    expect(popover()?.querySelector(".driver-popover-title")?.textContent).toBe("Two");
    await frame();
    press("ArrowLeft");
    expect(popover()?.querySelector(".driver-popover-title")?.textContent).toBe("One");
  });

  it("has focus on each step's Next, so Enter and Space move on, and on the last step's Done, so they finish", async () => {
    const onClose = vi.fn();
    startTour(STEPS, { onClose });
    const primary = () => popover()?.querySelector<HTMLElement>(".driver-popover-next-btn");
    expect(document.activeElement).toBe(primary());
    // A focused button answers Enter and Space with a click, which jsdom does not fire: the test fires it.
    activate("Enter");
    await vi.waitFor(() => expect(popover()?.querySelector(".driver-popover-title")?.textContent).toBe("Two"));
    expect(primary()?.textContent).toBe("Done");
    expect(document.activeElement).toBe(primary());
    activate(" ");
    expect(onClose).toHaveBeenCalledExactlyOnceWith("done");
    expect(popover()).toBeNull();
  });

  it("leaves Enter and Space alone when focus is on Back or Close: no key listener of its own", async () => {
    startTour(STEPS, { onClose: () => undefined, startAt: 1 });
    popover()?.querySelector<HTMLElement>(".driver-popover-prev-btn")?.focus();
    for (const key of ["Enter", " "]) {
      document.activeElement!.dispatchEvent(new KeyboardEvent("keydown", { key, bubbles: true, cancelable: true }));
      document.activeElement!.dispatchEvent(new KeyboardEvent("keyup", { key, bubbles: true, cancelable: true }));
    }
    await Promise.resolve();
    expect(popover()?.querySelector(".driver-popover-title")?.textContent).toBe("Two");
  });

  it("stops a running tour when another starts, without telling the first one's caller", () => {
    const first = vi.fn();
    const second = vi.fn();
    startTour(STEPS, { onClose: first });
    startTour([STEPS[1]!], { onClose: second });
    expect(first).not.toHaveBeenCalled();
    expect(document.querySelectorAll(".driver-popover")).toHaveLength(1);
    expect(popover()?.querySelector(".driver-popover-title")?.textContent).toBe("Two");
    expect(tourRunning()).toBe(true);
  });

  it("opens on a later step when asked", () => {
    startTour(STEPS, { onClose: () => undefined, startAt: 1 });
    expect(popover()?.querySelector(".driver-popover-progress-text")?.textContent).toBe("2 of 2");
    expect(popover()?.querySelector(".driver-popover-next-btn")?.textContent).toBe("Done");
  });

  it("stops without telling the caller, as when its page goes away", () => {
    const onClose = vi.fn();
    const stop = startTour(STEPS, { onClose });
    stop();
    expect(onClose).not.toHaveBeenCalled();
    expect(tourRunning()).toBe(false);
    expect(popover()).toBeNull();
  });
});

describe("Skip and a click on what is highlighted", () => {
  const title = () => popover()?.querySelector(".driver-popover-title")?.textContent;
  const skip = () => popover()?.querySelector<HTMLButtonElement>(".openbox-tour-skip") ?? null;
  /** A click at (x, y), landing on the page under the highlighted control, which driver.js keeps from
   *  taking pointer events. */
  const clickAt = (x: number, y: number) => {
    for (const type of ["pointerdown", "mousedown", "click"]) document.body.dispatchEvent(new MouseEvent(type, { bubbles: true, cancelable: true, clientX: x, clientY: y }));
  };
  const used = vi.fn();
  beforeEach(() => {
    configs.length = 0;
    used.mockClear();
    document.body.innerHTML = `<button id="one">One</button><button id="two">Two</button>`;
    for (const button of document.querySelectorAll("button")) button.addEventListener("click", used);
    // Each control at its own place on the page.
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (this.id === "one") return new DOMRect(100, 100, 80, 30);
      if (this.id === "two") return new DOMRect(100, 300, 80, 30);
      return new DOMRect(0, 0, 0, 0);
    });
    reduceMotion(true);
  });
  afterEach(() => {
    stopRunningTour();
    vi.restoreAllMocks();
  });

  it("offers Skip Tour on every step but the last, where Done ends it, and Skip ends it as Close does", async () => {
    const onClose = vi.fn();
    startTour(STEPS, { onClose });
    expect(skip()?.textContent).toBe("Skip tour");
    popover()?.querySelector<HTMLElement>(".driver-popover-next-btn")?.click();
    await vi.waitFor(() => expect(title()).toBe("Two"));
    expect(skip()).toBeNull();
    stopRunningTour();
    startTour(STEPS, { onClose });
    skip()!.click();
    expect(onClose).toHaveBeenCalledExactlyOnceWith("close");
    expect(popover()).toBeNull();
  });

  it("moves on when the person clicks the highlighted control, which itself is not used, and finishes on the last step", async () => {
    const onClose = vi.fn();
    startTour(STEPS, { onClose });
    await vi.waitFor(() => expect(document.querySelector(".driver-active-element")?.id).toBe("one"));
    // A click elsewhere on the page does not move it on.
    clickAt(10, 10);
    await Promise.resolve();
    expect(title()).toBe("One");
    clickAt(120, 110);
    await vi.waitFor(() => expect(title()).toBe("Two"));
    expect(used).not.toHaveBeenCalled();
    await vi.waitFor(() => expect(document.querySelector(".driver-active-element")?.id).toBe("two"));
    clickAt(120, 310);
    await vi.waitFor(() => expect(onClose).toHaveBeenCalledExactlyOnceWith("done"));
    expect(used).not.toHaveBeenCalled();
  });

  it("says so once, on the tour's first step that moves on with a click", async () => {
    startTour(STEPS, { onClose: () => undefined });
    expect(popover()?.querySelector(".openbox-tour-tap-hint")?.textContent).toBe(TAP_HINT);
    popover()?.querySelector<HTMLElement>(".driver-popover-next-btn")?.click();
    await vi.waitFor(() => expect(title()).toBe("Two"));
    expect(popover()?.querySelector(".openbox-tour-tap-hint")).toBeNull();
  });

  it("leaves the page's clicks alone once the tour ends", async () => {
    const stop = startTour(STEPS, { onClose: () => undefined });
    await vi.waitFor(() => expect(document.querySelector(".driver-active-element")?.id).toBe("one"));
    stop();
    const button = document.querySelector<HTMLElement>("#one")!;
    button.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true, clientX: 120, clientY: 110 }));
    expect(used).toHaveBeenCalledOnce();
  });
});

describe("a click step", () => {
  const title = () => popover()?.querySelector(".driver-popover-title")?.textContent;
  const on = (id: string) => document.querySelector(".driver-active-element")?.id === id;
  /** A list whose row, clicked, opens its item a moment later, as a page does once React has drawn it. */
  function page() {
    document.body.innerHTML = `<div id="page"><button id="row" type="button">Fix login</button><div id="other"></div></div>`;
    document.querySelector("#row")!.addEventListener("click", () => {
      window.setTimeout(() => { document.querySelector("#page")!.innerHTML = `<div id="detail"></div>`; }, 20);
    });
  }
  const STEPS: TourDriveStep[] = [
    { element: "#other", place: "list", popover: { title: "List", description: "What it lists." } },
    { element: "#row", place: "list", optional: true, click: "Click a row to open it.", popover: { title: "Open One", description: "Each row is one item." } },
    { element: "#detail", place: "list/item", sub: true, popover: { title: "Detail", description: "What it opened." } },
    { element: "#other", place: "list", popover: { title: "After", description: "Back on the list." } },
  ];

  beforeEach(() => {
    vi.useRealTimers();
    configs.length = 0;
    reduceMotion(true);
    page();
  });
  afterEach(() => {
    stopRunningTour();
    vi.restoreAllMocks();
  });

  it("has no Next, says to click, marks the control, lets it take the click, and moves on once what it opened is drawn", async () => {
    startTour(STEPS, { onClose: () => undefined, navigate: () => undefined, startAt: 1 });
    await vi.waitFor(() => expect(on("row")).toBe(true));
    expect(popover()?.querySelector<HTMLElement>(".driver-popover-next-btn")?.style.display).toBe("none");
    expect(popover()?.querySelector(".openbox-tour-click-hint")?.textContent).toBe("Click a row to open it.");
    await vi.waitFor(() => expect(document.querySelector(".openbox-tour-click")).not.toBeNull());
    // The control is usable.
    expect(document.querySelector(".driver-no-interaction")).toBeNull();
    // The right arrow is not a way past the click.
    press("ArrowRight");
    expect(title()).toBe("Open One");
    (document.querySelector("#row") as HTMLElement).click();
    await vi.waitFor(() => expect(title()).toBe("Detail"));
    await vi.waitFor(() => expect(on("detail")).toBe(true));
    expect(document.querySelector(".openbox-tour-click")).toBeNull();
    // What the click opened cannot be closed from here: no Back onto the click.
    expect(popover()?.querySelector<HTMLElement>(".driver-popover-prev-btn")?.style.display).toBe("none");
  });

  it("moves on with Enter on the control as with a click", async () => {
    startTour(STEPS, { onClose: () => undefined, navigate: () => undefined, startAt: 1 });
    await vi.waitFor(() => expect(on("row")).toBe(true));
    (document.querySelector("#row") as HTMLElement).focus();
    activate("Enter");
    await vi.waitFor(() => expect(title()).toBe("Detail"));
  });

  it("passes over a click whose control this page lacks, and what it would have opened, with it", async () => {
    document.querySelector("#row")!.remove();
    startTour(STEPS, { onClose: () => undefined, navigate: () => undefined });
    expect(title()).toBe("List");
    popover()?.querySelector<HTMLElement>(".driver-popover-next-btn")?.click();
    await vi.waitFor(() => expect(title()).toBe("After"));
  });
});

describe("a tour across pages", () => {
  // Each page holds one control; opening a page (after a short load) swaps the window's content.
  const PAGES: Record<string, string> = { a: `<div id="one"></div>`, b: `<div id="two"></div>`, c: `<div id="three"></div>`, d: `<div id="four"></div>` };
  // Four pages, so a tour that kept moving after it ended would have somewhere to go.
  const ACROSS: TourDriveStep[] = [
    { element: "#one", place: "a", popover: { title: "One", description: "On page a." } },
    { element: "#two", place: "b", popover: { title: "Two", description: "On page b." } },
    { element: "#three", place: "c", popover: { title: "Three", description: "On page c." } },
    { element: "#four", place: "d", popover: { title: "Four", description: "On page d." } },
  ];
  /** The popover is up with no control highlighted: driver.js's centred step. */
  const centred = () => document.querySelector(".driver-active-element") === null || document.querySelector(".driver-active-element")?.id === "driver-dummy-element";
  const title = () => popover()?.querySelector(".driver-popover-title")?.textContent;
  const click = (button: "next" | "prev") => popover()?.querySelector<HTMLElement>(`.driver-popover-${button}-btn`)?.click();
  /** The page opens not yet drawn, cleared after each test so none can fire once the file has torn down. */
  const drawing = new Set<number>();
  /** Opens a page after `ms`, as the window does once React has drawn it; a missing page draws nothing. */
  const opener = (ms = 20) =>
    vi.fn((place: string) => {
      const id = window.setTimeout(() => {
        drawing.delete(id);
        document.body.querySelector("#page")!.innerHTML = PAGES[place] ?? "";
      }, ms);
      drawing.add(id);
    });
  /** The step up now is on its control (driver.js draws a step's title while it still waits for one). */
  const on = (id: string) => document.querySelector(".driver-active-element")?.id === id;
  /** Step `name` is up on its control (`#one` for "One"), its page drawn: not only its title. */
  const landed = (name: string) => title() === name && on(name.toLowerCase());

  beforeEach(() => {
    configs.length = 0;
    document.body.innerHTML = `<div id="page">${PAGES.a}</div>`;
    reduceMotion(true);
  });
  afterEach(() => {
    for (const id of drawing) window.clearTimeout(id);
    drawing.clear();
    stopRunningTour();
    vi.useRealTimers();
    vi.restoreAllMocks();
  });

  it("opens the next step's page on Next, waits for its control, then shows it; Back goes back the same way", async () => {
    const navigate = opener();
    startTour(ACROSS, { onClose: () => undefined, navigate });
    expect(title()).toBe("One");
    // A step on a page not shown yet still counts: Next, not Done.
    expect(popover()?.querySelector(".driver-popover-next-btn")?.textContent).toBe("Next");
    click("next");
    expect(navigate).toHaveBeenLastCalledWith("b");
    await vi.waitFor(() => expect(landed("Two")).toBe(true));
    expect(popover()?.querySelector(".driver-popover-progress-text")?.textContent).toBe("2 of 4");
    click("prev");
    expect(navigate).toHaveBeenLastCalledWith("a");
    await vi.waitFor(() => expect(landed("One")).toBe(true));
    expect(navigate).toHaveBeenCalledTimes(2);
  });

  it("moves across pages with Enter and Space, focus on each new page's step's Next", async () => {
    const navigate = opener();
    startTour(ACROSS, { onClose: () => undefined, navigate });
    for (const [key, to] of [["Enter", "Two"], [" ", "Three"], ["Enter", "Four"]] as const) {
      activate(key);
      await vi.waitFor(() => expect(landed(to)).toBe(true));
      expect(document.activeElement).toBe(popover()?.querySelector(".driver-popover-next-btn"));
    }
    expect(navigate.mock.calls.map(([place]) => place)).toEqual(["b", "c", "d"]);
  });

  it("moves across pages with the arrow keys as with the buttons", async () => {
    const navigate = opener();
    startTour(ACROSS, { onClose: () => undefined, navigate });
    await new Promise((done) => setTimeout(done, 20));
    press("ArrowRight");
    expect(navigate).toHaveBeenLastCalledWith("b");
    await vi.waitFor(() => expect(landed("Two")).toBe(true));
    await new Promise((done) => setTimeout(done, 20));
    press("ArrowLeft");
    expect(navigate).toHaveBeenLastCalledWith("a");
    await vi.waitFor(() => expect(landed("One")).toBe(true));
  });

  it("moves within a page without asking for it, and a second press while a page opens is not queued", async () => {
    document.body.innerHTML = `<div id="page"><div id="one"></div><div id="two"></div></div>`;
    const navigate = opener();
    startTour([{ ...ACROSS[0]!, place: "a" }, { ...ACROSS[1]!, place: "a" }, ACROSS[2]!], { onClose: () => undefined, navigate });
    click("next");
    await vi.waitFor(() => expect(landed("Two")).toBe(true));
    expect(navigate).not.toHaveBeenCalled();
    click("next");
    click("next");
    await vi.waitFor(() => expect(landed("Three")).toBe(true));
    expect(navigate).toHaveBeenCalledExactlyOnceWith("c");
  });

  it("shows a step whose control never comes centred once the wait is over, and goes on from it", async () => {
    vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
    // Page b never draws its control; page c draws at once.
    const navigate = vi.fn((place: string) => {
      document.body.querySelector("#page")!.innerHTML = place === "b" ? "" : (PAGES[place] ?? "");
    });
    startTour(ACROSS, { onClose: () => undefined, navigate });
    click("next");
    expect(navigate).toHaveBeenCalledExactlyOnceWith("b");
    await vi.advanceTimersByTimeAsync(TOUR_TARGET_WAIT_MS - 100);
    expect(title()).not.toBe("Two");
    await vi.advanceTimersByTimeAsync(200);
    await vi.waitFor(() => expect(title()).toBe("Two"));
    expect(centred()).toBe(true);
    expect(tourRunning()).toBe(true);
    // Nothing else was opened while it waited, and Next goes on to page c as usual.
    expect(navigate).toHaveBeenCalledTimes(1);
    click("next");
    expect(navigate).toHaveBeenLastCalledWith("c");
    await vi.waitFor(() => expect(title()).toBe("Three"));
  });

  it.each([
    ["Esc", "escape", () => press("Escape")],
    ["the Close button", "close", () => popover()?.querySelector<HTMLElement>(".driver-popover-close-btn")?.click()],
  ])("opens nothing more once closed with %s while a page opens", async (_how, reason, end) => {
    const onClose = vi.fn();
    const navigate = opener(40);
    startTour(ACROSS, { onClose, navigate });
    click("next");
    end();
    expect(onClose).toHaveBeenCalledExactlyOnceWith(reason);
    await new Promise((done) => setTimeout(done, TOUR_TARGET_WAIT_MS + 200));
    expect(navigate).toHaveBeenCalledExactlyOnceWith("b");
    expect(popover()).toBeNull();
    expect(tourRunning()).toBe(false);
  });

  it("opens nothing more once stopped while a page opens, as when the person leaves", async () => {
    const onClose = vi.fn();
    const navigate = opener(40);
    const stop = startTour(ACROSS, { onClose, navigate });
    click("next");
    stop();
    await new Promise((done) => setTimeout(done, TOUR_TARGET_WAIT_MS + 200));
    expect(navigate).toHaveBeenCalledExactlyOnceWith("b");
    expect(onClose).not.toHaveBeenCalled();
    expect(popover()).toBeNull();
    expect(tourRunning()).toBe(false);
  });

  it("opens nothing more for a tour another replaced while its page opened, and leaves the new tour running", async () => {
    const navigate = opener(40);
    startTour(ACROSS, { onClose: () => undefined, navigate });
    click("next");
    const second = vi.fn();
    startTour(STEPS.map((step) => ({ ...step })), { onClose: () => undefined, navigate: second });
    await new Promise((done) => setTimeout(done, TOUR_TARGET_WAIT_MS + 200));
    expect(navigate).toHaveBeenCalledExactlyOnceWith("b");
    expect(second).not.toHaveBeenCalled();
    expect(tourRunning()).toBe(true);
    expect(document.querySelectorAll(".driver-popover")).toHaveLength(1);
  });

  describe("an optional step", () => {
    // Page a has One and, on some machines, Extra; page b has Two.
    const WITH_EXTRA: TourDriveStep[] = [
      ACROSS[0]!,
      { element: "#extra", place: "a", optional: true, popover: { title: "Extra", description: "Only on some machines." } },
      ACROSS[1]!,
      ACROSS[2]!,
    ];

    it("is passed over at once when its control is not on its page, the page shown, with no wait and no centring", async () => {
      vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout"] });
      const navigate = vi.fn((place: string) => {
        document.body.querySelector("#page")!.innerHTML = PAGES[place] ?? "";
      });
      startTour(WITH_EXTRA, { onClose: () => undefined, navigate });
      click("next");
      // Straight on to page b: Extra was never shown, centred or otherwise.
      expect(navigate).toHaveBeenCalledExactlyOnceWith("b");
      await vi.advanceTimersByTimeAsync(50);
      await vi.waitFor(() => expect(title()).toBe("Two"));
      expect(popover()?.querySelector(".driver-popover-progress-text")?.textContent).toBe("3 of 4");
    });

    it("is waited for while its page is still loading, and shown once its control comes", async () => {
      vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
      let reading = true;
      const navigate = vi.fn();
      startTour(WITH_EXTRA, { onClose: () => undefined, navigate, loading: () => reading });
      click("next");
      click("next");
      await vi.advanceTimersByTimeAsync(500);
      // Not passed over, and the second press was not queued behind the first.
      expect(title()).toBe("One");
      expect(navigate).not.toHaveBeenCalled();
      document.body.querySelector("#page")!.insertAdjacentHTML("beforeend", `<div id="extra"></div>`);
      reading = false;
      await vi.advanceTimersByTimeAsync(100);
      await vi.waitFor(() => expect(title()).toBe("Extra"));
      expect(navigate).not.toHaveBeenCalled();
    });

    it("is passed over once its page finished loading without it", async () => {
      vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
      let reading = true;
      const navigate = vi.fn((place: string) => {
        document.body.querySelector("#page")!.innerHTML = PAGES[place] ?? "";
      });
      startTour(WITH_EXTRA, { onClose: () => undefined, navigate, loading: () => reading });
      click("next");
      await vi.advanceTimersByTimeAsync(200);
      expect(navigate).not.toHaveBeenCalled();
      reading = false;
      await vi.advanceTimersByTimeAsync(100);
      expect(navigate).toHaveBeenCalledExactlyOnceWith("b");
      await vi.waitFor(() => expect(title()).toBe("Two"));
    });

    it("is passed over when its page is still loading once the wait is over, so the tour never hangs", async () => {
      vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
      const navigate = vi.fn((place: string) => {
        document.body.querySelector("#page")!.innerHTML = PAGES[place] ?? "";
      });
      startTour(WITH_EXTRA, { onClose: () => undefined, navigate, loading: () => true });
      click("next");
      await vi.advanceTimersByTimeAsync(TOUR_TARGET_WAIT_MS - 100);
      expect(navigate).not.toHaveBeenCalled();
      await vi.advanceTimersByTimeAsync(200);
      expect(navigate).toHaveBeenCalledExactlyOnceWith("b");
      await vi.waitFor(() => expect(title()).toBe("Two"));
    });

    it("moves nothing once the tour ended while it waited for a loading page", async () => {
      vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "Date"] });
      const navigate = vi.fn();
      const onClose = vi.fn();
      startTour(WITH_EXTRA, { onClose, navigate, loading: () => true });
      click("next");
      press("Escape");
      await vi.advanceTimersByTimeAsync(TOUR_TARGET_WAIT_MS + 200);
      expect(navigate).not.toHaveBeenCalled();
      expect(onClose).toHaveBeenCalledExactlyOnceWith("escape");
      expect(tourRunning()).toBe(false);
    });

    it("is shown when its control is on its page, and Next and Back reach it", async () => {
      document.body.innerHTML = `<div id="page">${PAGES.a}<div id="extra"></div></div>`;
      const navigate = opener();
      startTour(WITH_EXTRA, { onClose: () => undefined, navigate });
      click("next");
      await vi.waitFor(() => expect(landed("Extra")).toBe(true));
      expect(navigate).not.toHaveBeenCalled();
      click("prev");
      await vi.waitFor(() => expect(landed("One")).toBe(true));
    });

    it("is passed over going Back from another page, which lands on that page's last step every machine has", async () => {
      document.body.innerHTML = `<div id="page">${PAGES.b}</div>`;
      const navigate = opener();
      startTour(WITH_EXTRA, { onClose: () => undefined, navigate, startAt: 2 });
      expect(title()).toBe("Two");
      click("prev");
      expect(navigate).toHaveBeenCalledExactlyOnceWith("a");
      await vi.waitFor(() => expect(landed("One")).toBe(true));
    });
  });

  it("has the page make room under its header for a header step's popover, and gives the room back after", async () => {
    document.body.innerHTML = `<div id="page"><div id="one"></div><div id="two"></div></div>`;
    const rect = (left: number, top: number, right: number, bottom: number) => ({ top, bottom, left, right, width: right - left, height: bottom - top, x: left, y: top, toJSON: () => ({}) }) as DOMRect;
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      return this.classList.contains("driver-popover") ? rect(100, 60, 400, 210) : rect(0, 0, 500, 50);
    });
    const makeRoom = vi.fn();
    const onClose = vi.fn();
    const steps: TourDriveStep[] = [
      { element: "#one", place: "a", room: true, popover: { title: "One", description: "In the header." } },
      { element: "#two", place: "a", popover: { title: "Two", description: "In the page." } },
    ];
    startTour(steps, { onClose, navigate: vi.fn(), makeRoom });
    await vi.waitFor(() => expect(makeRoom).toHaveBeenLastCalledWith(210));
    click("next");
    await vi.waitFor(() => expect(title()).toBe("Two"));
    // Back before the page step was measured, and not made again for it.
    expect(makeRoom).toHaveBeenLastCalledWith(null);
    expect(makeRoom.mock.calls.filter(([bottom]) => bottom !== null)).toHaveLength(1);
    press("Escape");
    expect(makeRoom).toHaveBeenLastCalledWith(null);
  });

  it("has a newly opened page make room for its header step though the popover ends where the last page's did", async () => {
    const rect = (left: number, top: number, right: number, bottom: number) => ({ top, bottom, left, right, width: right - left, height: bottom - top, x: left, y: top, toJSON: () => ({}) }) as DOMRect;
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      return this.classList.contains("driver-popover") ? rect(100, 60, 400, 210) : rect(0, 0, 500, 50);
    });
    const makeRoom = vi.fn();
    const steps: TourDriveStep[] = [
      { element: "#one", place: "a", room: true, popover: { title: "One", description: "In page a's header." } },
      { element: "#two", place: "b", room: true, popover: { title: "Two", description: "In page b's header." } },
    ];
    startTour(steps, { onClose: () => undefined, navigate: opener(), makeRoom });
    await vi.waitFor(() => expect(makeRoom).toHaveBeenLastCalledWith(210));
    // Page b is new content with no room of its own: asked for again, at the same bottom.
    click("next");
    await vi.waitFor(() => expect(landed("Two")).toBe(true));
    await vi.waitFor(() => expect(makeRoom.mock.calls.filter(([bottom]) => bottom === 210)).toHaveLength(2));
    // Back to page a, also drawn afresh, the same.
    click("prev");
    await vi.waitFor(() => expect(landed("One")).toBe(true));
    await vi.waitFor(() => expect(makeRoom.mock.calls.filter(([bottom]) => bottom === 210)).toHaveLength(3));
  });

  it("keeps a popover off the window's edges", async () => {
    document.body.innerHTML = `<div id="page"><div id="one"></div></div>`;
    const rect = (left: number, right: number) => ({ top: 60, bottom: 210, left, right, width: right - left, height: 150, x: left, y: 60, toJSON: () => ({}) }) as DOMRect;
    // The popover measures where it is shown, its translation included, as a browser measures it.
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (!this.classList.contains("driver-popover")) return rect(0, 50);
      const [x = 0] = this.style.translate.split(/\s+/).map((v) => Number.parseFloat(v) || 0);
      return rect(window.innerWidth - 300 + x, window.innerWidth - 2 + x);
    });
    startTour([{ element: "#one", place: "a", popover: { title: "One", description: "At the right edge." } }], { onClose: () => undefined, navigate: vi.fn() });
    await vi.waitFor(() => expect(popover()?.style.translate).toBe(`${-(TOUR_EDGE_PX - 2)}px`));
  });

  it("settles a step's popover with a few style writes and then none, with fractional rects that wobble by a subpixel", async () => {
    // A Retina display, a popover past the right edge at a half pixel, and every read a hair different, as
    // layout rounding gives: a placement that reacted to its own writes would never stop.
    vi.spyOn(window, "devicePixelRatio", "get").mockReturnValue(2);
    document.body.innerHTML = `<div id="page"><div id="one"></div></div>`;
    let wobble = 0;
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (!this.classList.contains("driver-popover")) return new DOMRect(0, 0, 50, 50.5);
      const [x = 0, y = 0] = this.style.translate.split(/\s+/).map((v) => Number.parseFloat(v) || 0);
      wobble = wobble === 0 ? 0.01 : 0;
      return new DOMRect(window.innerWidth - 290.5 + x + wobble, 60.5 + y, 300, 150.5);
    });
    let writes = 0;
    const count = new MutationObserver((records) => (writes += records.length));
    const makeRoom = vi.fn();
    startTour([{ element: "#one", place: "a", room: true, popover: { title: "One", description: "Header." } }], { onClose: () => undefined, navigate: vi.fn(), makeRoom, pageTop: () => 40.5 });
    count.observe(document.body, { attributes: true, attributeFilter: ["style"], subtree: true });
    await vi.waitFor(() => expect(popover()?.style.translate).not.toBe(""));
    // Past the second placement, then a quiet second.
    await new Promise((done) => setTimeout(done, 1500));
    const settled = writes;
    expect(settled).toBeLessThanOrEqual(4);
    await new Promise((done) => setTimeout(done, 1000));
    count.disconnect();
    expect(writes).toBe(settled);
    // Whole pixels, and the room made once or twice, not on every frame.
    expect(popover()?.style.translate).toMatch(/^-?\d+px( -?\d+px)?$/);
    expect(makeRoom.mock.calls.length).toBeLessThanOrEqual(2);
  });

  it("places nothing while driver.js moves its one popover to another page, hidden, and never compounds a move", async () => {
    // driver.js keeps one popover for the whole tour and hides it while the next page opens; hidden, it
    // measures as nothing. Shown, it sits past the right edge at a half pixel, so each step moves it in.
    vi.spyOn(window, "devicePixelRatio", "get").mockReturnValue(2);
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (!this.classList.contains("driver-popover")) return new DOMRect(0, 0, 50, 50.5);
      if (this.style.display === "none") return new DOMRect(0, 0, 0, 0);
      const [x = 0, y = 0] = this.style.translate.split(/\s+/).map((v) => Number.parseFloat(v) || 0);
      return new DOMRect(window.innerWidth - 290.5 + x, 60.5 + y, 300, 150.5);
    });
    const navigate = opener(300);
    startTour(ACROSS, { onClose: () => undefined, navigate });
    await vi.waitFor(() => expect(popover()?.style.translate).not.toBe(""));
    const shift = () => Math.abs(Number.parseFloat(popover()?.style.translate ?? "") || 0);
    const settled = shift();
    let writes = 0;
    const count = new MutationObserver((records) => (writes += records.filter((r) => (r.target as HTMLElement).classList?.contains("driver-popover")).length));
    count.observe(document.body, { attributes: true, attributeFilter: ["style"], subtree: true });
    click("next");
    await vi.waitFor(() => expect(landed("Two")).toBe(true));
    await new Promise((done) => setTimeout(done, 800));
    count.disconnect();
    // driver.js's own hides, shows and placements, and one move in from the edge: a handful, not thousands.
    expect(writes).toBeLessThan(20);
    // The same move as on the first step: it did not grow while the popover was hidden.
    expect(shift()).toBe(settled);
    // 9.5px past the edge, moved in to TOUR_EDGE_PX inside it, in whole pixels.
    expect(Math.abs(settled - (9.5 + TOUR_EDGE_PX))).toBeLessThanOrEqual(0.5);
  });

  it("places a popover driver.js placed anew once its control or popover resizes, with no timer", async () => {
    // driver.js places the popover again as the page settles (its own end-of-move placement, its refresh on
    // a resize): the step's placement follows it from the size change, not from a wait or a style watch.
    const callbacks: ResizeObserverCallback[] = [];
    const observed = new Set<Element>();
    vi.stubGlobal(
      "ResizeObserver",
      class {
        constructor(callback: ResizeObserverCallback) {
          callbacks.push(callback);
        }
        observe(element: Element) {
          observed.add(element);
        }
        unobserve() {}
        disconnect() {}
      },
    );
    let left = window.innerWidth - 290;
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (!this.classList.contains("driver-popover")) return new DOMRect(0, 0, 50, 50);
      const [x = 0, y = 0] = this.style.translate.split(/\s+/).map((v) => Number.parseFloat(v) || 0);
      return new DOMRect(left + x, 60 + y, 300, 150);
    });
    try {
      startTour([ACROSS[0]!], { onClose: () => undefined, navigate: vi.fn() });
      // 10px past the right edge, moved in to TOUR_EDGE_PX inside it.
      await vi.waitFor(() => expect(popover()?.style.translate).toBe(`${-(10 + TOUR_EDGE_PX)}px`));
      expect(observed).toContain(popover());
      expect(observed).toContain(document.querySelector("#one"));
      // driver.js places it 10px further in: nothing moves it until a size changed.
      left -= 10;
      await new Promise((done) => setTimeout(done, 500));
      expect(popover()?.style.translate).toBe(`${-(10 + TOUR_EDGE_PX)}px`);
      for (const callback of callbacks) callback([], {} as ResizeObserver);
      await vi.waitFor(() => expect(popover()?.style.translate).toBe(`${-TOUR_EDGE_PX}px`));
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("scrolls the page up for a popover that fits neither below nor above its control, if the control stays in view", async () => {
    // A tall control (four answers filling a narrow window) with no room above it: the popover below it
    // runs 30px past the frame's inner edge, more than its gap, so the page it scrolls in moves up 30px.
    document.body.innerHTML = `<div id="page" style="overflow-y: auto"><div id="one"></div></div>`;
    const page = document.querySelector<HTMLElement>("#page")!;
    Object.defineProperty(page, "scrollHeight", { value: 2000 });
    Object.defineProperty(page, "clientHeight", { value: 700 });
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (this.classList.contains("driver-popover")) return new DOMRect(100, 612 - page.scrollTop, 300, 170);
      if (this.id === "page") return new DOMRect(0, 50, 1000, 700);
      return new DOMRect(100, 100 - page.scrollTop, 400, 500);
    });
    startTour([{ element: "#one", place: "a", popover: { title: "One", description: "Four answers.", side: "bottom" } }], { onClose: () => undefined, navigate: vi.fn(), frame: () => new DOMRect(0, 0, 1280, 768) });
    await vi.waitFor(() => expect(page.scrollTop).toBe(612 + 170 - (768 - TOUR_EDGE_PX)));
    // Scrolled, it fits: no further scroll and no move onto its control.
    await new Promise((done) => setTimeout(done, 300));
    expect(page.scrollTop).toBe(30);
    expect(popover()?.style.translate ?? "").toBe("");
  });

  it("keeps a popover inside the app's frame, as for one at the sidebar's foot that runs past it", async () => {
    document.body.innerHTML = `<div id="page"><div id="one"></div></div>`;
    // The popover measures where it is shown, its translation included, as a browser measures it.
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      if (!this.classList.contains("driver-popover")) return new DOMRect(0, 0, 50, 50);
      const [x = 0, y = 0] = this.style.translate.split(/\s+/).map((v) => Number.parseFloat(v) || 0);
      return new DOMRect(300 + x, 650 + y, 300, 150);
    });
    // The frame ends at 760: the popover's bottom (800) moves up to 760 - TOUR_EDGE_PX.
    startTour([{ element: "#one", place: "a", popover: { title: "One", description: "At the foot." } }], { onClose: () => undefined, navigate: vi.fn(), frame: () => new DOMRect(0, 0, 1280, 760) });
    await vi.waitFor(() => expect(popover()?.style.translate).toBe(`0px ${760 - TOUR_EDGE_PX - 800}px`));
  });

  describe("a step's view", () => {
    // One page with two tabs; each step is about one of them.
    const TABS = `<button role="tab" data-tour="tab-a" aria-selected="true">A</button><button role="tab" data-tour="tab-b" aria-selected="false">B</button><div id="one"></div><div id="two"></div>`;
    const ON_TABS: TourDriveStep[] = [
      { element: "#one", place: "a", view: '[data-tour="tab-a"]', popover: { title: "One", description: "About tab A." } },
      { element: "#two", place: "a", view: '[data-tour="tab-b"]', popover: { title: "Two", description: "About tab B." } },
    ];
    const selected = () => document.querySelector('[aria-selected="true"]')?.getAttribute("data-tour");
    /** Shows a tab after `ms`, as a page does once React has drawn it. */
    const shower = (ms = 30) =>
      vi.fn((name: string) => {
        window.setTimeout(() => {
          for (const tab of document.querySelectorAll("[role=tab]")) tab.setAttribute("aria-selected", String(tab.getAttribute("data-tour") === name));
        }, ms);
      });
    beforeEach(() => {
      document.body.innerHTML = `<div id="page">${TABS}</div>`;
    });

    it("is shown the moment the page shows it, with no timer: a browser may hold a page's timers back by a second", async () => {
      // No timer ever fires here; the page shows the tab as React would, in a task of its own.
      vi.useFakeTimers({ toFake: ["setTimeout", "clearTimeout", "setInterval", "clearInterval"] });
      const showView = vi.fn((name: string) => {
        queueMicrotask(() => {
          for (const tab of document.querySelectorAll("[role=tab]")) tab.setAttribute("aria-selected", String(tab.getAttribute("data-tour") === name));
        });
      });
      startTour(ON_TABS, { onClose: () => undefined, navigate: vi.fn(), showView });
      expect(title()).toBe("One");
      click("next");
      await vi.waitFor(() => expect(title()).toBe("Two"));
      expect(selected()).toBe("tab-b");
      // The clock never moved: no timer had to fire for the step to show.
    });

    it("is shown before the step: Next asks for it once, the popover is busy meanwhile, and Back puts the earlier one back", async () => {
      const showView = shower();
      startTour(ON_TABS, { onClose: () => undefined, navigate: vi.fn(), showView });
      expect(title()).toBe("One");
      // Already shown: nothing asked.
      expect(showView).not.toHaveBeenCalled();
      click("next");
      expect(showView).toHaveBeenCalledExactlyOnceWith("tab-b");
      // Still on One, busy, its buttons disabled; a second press is not queued.
      expect(title()).toBe("One");
      expect(popover()?.getAttribute("aria-busy")).toBe("true");
      expect(popover()?.querySelector<HTMLButtonElement>(".driver-popover-next-btn")?.disabled).toBe(true);
      click("next");
      await vi.waitFor(() => expect(title()).toBe("Two"));
      expect(selected()).toBe("tab-b");
      expect(popover()?.hasAttribute("aria-busy")).toBe(false);
      expect(showView).toHaveBeenCalledTimes(1);
      click("prev");
      await vi.waitFor(() => expect(title()).toBe("One"));
      expect(showView).toHaveBeenLastCalledWith("tab-a");
      expect(selected()).toBe("tab-a");
    });

    it("is shown before a tour that starts on its step", async () => {
      const showView = shower();
      startTour(ON_TABS, { onClose: () => undefined, navigate: vi.fn(), showView, startAt: 1 });
      expect(popover()).toBeNull();
      expect(showView).toHaveBeenCalledExactlyOnceWith("tab-b");
      await vi.waitFor(() => expect(title()).toBe("Two"));
      expect(selected()).toBe("tab-b");
    });

    it("waits for its page to finish loading once it is shown", async () => {
      // The page reads once its tab changes.
      let reading = false;
      const showView = vi.fn((name: string) => {
        reading = true;
        shower(0)(name);
      });
      startTour(ON_TABS, { onClose: () => undefined, navigate: vi.fn(), showView, loading: () => reading });
      expect(title()).toBe("One");
      click("next");
      await new Promise((done) => setTimeout(done, 150));
      expect(selected()).toBe("tab-b");
      expect(title()).toBe("One");
      reading = false;
      await vi.waitFor(() => expect(title()).toBe("Two"));
    });

    it("is left as it is without showView, as over a page the tour does not own", async () => {
      startTour(ON_TABS, { onClose: () => undefined, navigate: vi.fn() });
      click("next");
      await vi.waitFor(() => expect(title()).toBe("Two"));
      expect(selected()).toBe("tab-a");
    });
  });

  it("opens a step's sub-page with its opener, on the opener's tab, and leaves it on Back though the list is still under it", async () => {
    // Page a: a list of rows, on its Rows tab (shown second), each opening a detail drawn over the page.
    const LIST = `<button data-tour="tab-info" data-state="active"></button><button data-tour="tab-rows" data-state="inactive"></button><div id="list"></div>`;
    const page = () => document.body.querySelector("#page")!;
    page().innerHTML = LIST;
    const navigate = vi.fn(() => {
      page().innerHTML = LIST;
    });
    const showView = vi.fn((name: string) => {
      if (name === "tab-rows") {
        page().querySelector('[data-tour="tab-info"]')!.setAttribute("data-state", "inactive");
        page().querySelector('[data-tour="tab-rows"]')!.setAttribute("data-state", "active");
        page().insertAdjacentHTML("beforeend", `<div data-tour="row"></div>`);
      }
      if (name === "row") page().insertAdjacentHTML("beforeend", `<div id="detail"></div>`);
    });
    const steps: TourDriveStep[] = [
      { element: "#list", place: "a", popover: { title: "One", description: "The list." } },
      { element: "#detail", place: "a/detail", opens: { opener: '[data-tour="row"]', openerView: '[data-tour="tab-rows"]' }, popover: { title: "Two", description: "A row's detail." } },
    ];
    startTour(steps, { onClose: () => undefined, navigate, showView });
    await vi.waitFor(() => expect(title()).toBe("One"));
    click("next");
    await vi.waitFor(() => expect(title()).toBe("Two"));
    // The page afresh, its Rows tab, then the row: each asked for once.
    expect(navigate).toHaveBeenCalledExactlyOnceWith("a/detail");
    expect(showView.mock.calls.map(([name]) => name)).toEqual(["tab-rows", "row"]);
    expect(document.querySelector(".driver-active-element")?.id).toBe("detail");
    // Back: the list's control is still on the page under the detail, and the page is asked for anyway.
    click("prev");
    await vi.waitFor(() => expect(title()).toBe("One"));
    expect(navigate).toHaveBeenLastCalledWith("a");
    expect(document.querySelector("#detail")).toBeNull();
    expect(document.querySelector(".driver-active-element")?.id).toBe("list");
  });

  it("finishes with Done on the last step as any tour does", async () => {
    document.body.innerHTML = `<div id="page">${PAGES.d}</div>`;
    const onClose = vi.fn();
    startTour(ACROSS, { onClose, navigate: opener(), startAt: 3 });
    expect(popover()?.querySelector(".driver-popover-next-btn")?.textContent).toBe("Done");
    click("next");
    expect(onClose).toHaveBeenCalledExactlyOnceWith("done");
  });

  it("starting on a step on another page opens that page first", async () => {
    const navigate = opener();
    startTour(ACROSS, { onClose: () => undefined, navigate, startAt: 1 });
    expect(navigate).toHaveBeenCalledExactlyOnceWith("b");
    expect(tourRunning()).toBe(true);
    // On its control as soon as page b is drawn, well within driver.js's own wait.
    await vi.waitFor(() => expect(landed("Two")).toBe(true), { timeout: 1000 });
  });

  it("without navigate, keeps driver.js's own moves and passes over a missing control", () => {
    startTour(ACROSS, { onClose: () => undefined });
    click("next");
    // Neither #two nor #three is on page a, so driver.js passes both over and the tour ends.
    expect(tourRunning()).toBe(false);
  });

  it("leaves a page tour, whose steps have no page, to driver.js though navigate is given", () => {
    const navigate = vi.fn();
    startTour(STEPS.map((step) => ({ ...step })), { onClose: () => undefined, navigate });
    document.querySelector("#two")?.remove();
    // The second control went away (a list reloading): driver.js passes it over, as before.
    expect(popover()?.querySelector(".driver-popover-next-btn")?.textContent).toBe("Done");
    expect(navigate).not.toHaveBeenCalled();
  });
});

describe("an outline drawn around a control", () => {
  afterEach(() => clearOutline());

  it("traces one rounded outline just outside the control, never taking a click, and moves it to the next one", () => {
    document.body.innerHTML = '<div id="a"></div><div id="b"></div>';
    const a = document.getElementById("a")!;
    const b = document.getElementById("b")!;
    a.getBoundingClientRect = () => new DOMRect(100, 50, 200, 40);
    b.getBoundingClientRect = () => new DOMRect(10, 300, 80, 20);
    drawOutline(a);
    const outline = document.querySelector<SVGSVGElement>("svg.openbox-tour-outline")!;
    expect(outline.getAttribute("aria-hidden")).toBe("true");
    expect([outline.style.left, outline.style.top, outline.getAttribute("width"), outline.getAttribute("height")]).toEqual(["94px", "44px", "212", "52"]);
    expect(outline.querySelector("rect")?.getAttribute("pathLength")).toBe("1");
    drawOutline(b);
    expect(document.querySelectorAll("svg.openbox-tour-outline")).toHaveLength(1);
    expect(outline.style.top).toBe("294px");
    clearOutline();
    expect(document.querySelector("svg.openbox-tour-outline")).toBeNull();
  });
});
