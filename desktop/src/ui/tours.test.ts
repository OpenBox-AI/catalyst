// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { macosStrings } from "../platform/macos/strings";
import { windowsStrings } from "../platform/windows/strings";
import { BANNED } from "../testing/word-meter";
import { AUTO_TOUR_PAGES, GETTING_STARTED_TARGET, HELP_TARGET, SESSION_TOUR_PLACE, TOUR_MAX_STEPS, TOUR_MIN_STEPS, TOUR_PAGES, firstRunSteps, pageTarget, pageTourSteps, practiceDecision, sessionTourSteps, sidebarTarget, tourTarget } from "./tours";

describe("tourTarget", () => {
  it("finds a control by its data-tour name alone, or the first on screen of several", () => {
    document.body.innerHTML = '<div data-tour="b"></div><div data-tour="a"></div>';
    expect(tourTarget("a")).toBe('[data-tour="a"]');
    expect(document.querySelector(tourTarget(["a", "b"]))?.getAttribute("data-tour")).toBe("b");
  });
});

describe("the first-run tours", () => {
  it("after setup, outline Getting Started, where the first session and decisions show up, and where the tours are, on this Mac's page", () => {
    const steps = firstRunSteps("Mac");
    expect(steps[0]!.optional).toBeUndefined();
    expect(steps.map((step) => step.element)).toEqual([tourTarget(GETTING_STARTED_TARGET), tourTarget(sidebarTarget("sessions")), tourTarget(sidebarTarget("attention")), tourTarget(HELP_TARGET)]);
    expect(steps.every((step) => step.draw)).toBe(true);
    expect(steps[0]!.popover?.description).toContain("on this Mac");
    expect(steps.at(-1)!.popover?.doneBtnText).toBe("Got It");
  });

  it("taken again from Show Onboarding, pass over a hidden Getting Started", () => {
    const replay = firstRunSteps("Mac", { replay: true });
    expect(replay[0]!.optional).toBe(true);
    for (const step of replay) expect(`${step.popover?.title} ${step.popover?.description}`).not.toMatch(BANNED);
  });

  it("walk the first session's goal, the Timeline tab the person clicks, its timeline, a practice decision and Help", () => {
    const steps = sessionTourSteps();
    expect(steps.map((step) => step.popover?.title)).toEqual(["The Goal", "What It Did", "The Timeline", "Your Turn", "You've Got It"]);
    expect(steps.map((step) => step.view)).toEqual([tourTarget("session-tabs-goal"), undefined, tourTarget("session-tabs-timeline"), undefined, undefined]);
    // The person opens the Timeline themselves: its tab is the step's control, with no Next.
    expect(steps[1]!.element).toBe(tourTarget("session-tabs-timeline"));
    expect(steps[1]!.click).toBe("Click Timeline to go on.");
    // One place for all of them: the tour never opens another page.
    expect(new Set(steps.map((step) => step.place))).toEqual(new Set([SESSION_TOUR_PLACE]));
    expect(steps[3]!.element).toBeUndefined();
    expect(steps[3]!.render).toBe(practiceDecision);
    for (const step of steps) expect(`${step.popover?.title} ${step.popover?.description}`).not.toMatch(BANNED);
  });

  it("hold Next on the practice decision until it is answered, and say what the answer would do", () => {
    document.body.innerHTML = '<div class="driver-popover"><p id="d">Try one.</p><button id="n">Next</button></div>';
    const description = document.getElementById("d")!;
    const next = document.getElementById("n") as HTMLButtonElement;
    practiceDecision({ description }, next);
    expect(next.disabled).toBe(true);
    const keep = [...document.querySelectorAll("button")].find((b) => b.textContent === "Keep Blocked")!;
    keep.click();
    expect(next.disabled).toBe(false);
    expect(keep.getAttribute("aria-pressed")).toBe("true");
    expect(document.querySelector("[aria-live]")?.textContent).toContain("Nothing ran");
    const allow = [...document.querySelectorAll("button")].find((b) => b.textContent === "Allow Once")!;
    allow.click();
    expect(keep.getAttribute("aria-pressed")).toBe("false");
    expect(document.querySelector("[aria-live]")?.textContent).toContain("practice");
  });
});

describe("the page tours", () => {
  it("uses the selected platform for device names and Vault instructions", () => {
    const text = (strings: typeof windowsStrings) => TOUR_PAGES.flatMap((section) =>
      pageTourSteps(section, strings).map((step) => `${step.popover?.title} ${step.popover?.description}`)).join(" ");
    expect(text(macosStrings)).toContain("Keychain on this Mac");
    const windows = text(windowsStrings);
    expect(windows).toContain("this PC");
    expect(windows).toContain("Vault isn’t available on Windows.");
    expect(windows).not.toMatch(/\bMac\b|macOS|Keychain|Touch ID|\{device\}/);
  });

  it("give every page its own tour, opening on its header, on that page", () => {
    for (const section of TOUR_PAGES) {
      const steps = pageTourSteps(section, macosStrings);
      expect(steps.length).toBeGreaterThan(1);
      expect(steps[0]!.element).toBe(tourTarget(pageTarget(section)));
      expect(steps[0]!.optional).toBeUndefined();
      // On the page, or on what a click on it opened.
      for (const step of steps) expect(step.place === section || (step.sub && step.place?.startsWith(`${section}/`))).toBe(true);
      expect(steps.at(-1)!.popover?.doneBtnText).toBe("Finish");
      for (const step of steps) expect(`${step.popover?.title} ${step.popover?.description}`).not.toMatch(BANNED);
      for (const step of steps) expect(step.popover?.description).not.toContain("{device}");
    }
  });

  it("have the person click to open what a page lists, and put what it opens after that click", () => {
    const steps = pageTourSteps("sessions", macosStrings);
    const row = steps.findIndex((step) => step.element === tourTarget("sessions-row"));
    expect(steps[row]!.click).toBe("Click a session to open it.");
    // A Mac with no session yet has nothing to click: the step and what it opens are passed over.
    expect(steps[row]!.optional).toBe(true);
    expect(steps.slice(row + 1).every((step) => step.sub && step.place === "sessions/session")).toBe(true);
    // In the session, the person opens its Timeline too.
    expect(steps.slice(row + 1).map((step) => step.click).filter(Boolean)).toEqual(["Click Timeline to go on."]);
  });

  it("never ask for a click on a control every Mac may not have without marking it optional, except tabs and the sidebar", () => {
    const always = (element: unknown) => typeof element === "string" && /(-tabs-|sidebar-)/.test(element);
    for (const section of TOUR_PAGES) {
      for (const step of pageTourSteps(section, macosStrings)) if (step.click && !step.sub) expect(step.optional === true || always(step.element)).toBe(true);
    }
  });
});

describe("the staged tours", () => {
  it("keep every tour to a short stage: four to six steps, the first-run and first-session tours included", () => {
    for (const steps of [firstRunSteps("Mac"), sessionTourSteps(), ...TOUR_PAGES.map((section) => pageTourSteps(section, macosStrings))]) {
      expect(steps.length).toBeGreaterThanOrEqual(TOUR_MIN_STEPS);
      expect(steps.length).toBeLessThanOrEqual(TOUR_MAX_STEPS);
    }
  });

  it("show by themselves on every page but Overview, whose first visit has the first-run tour", () => {
    expect(AUTO_TOUR_PAGES).toEqual(TOUR_PAGES.filter((section) => section !== "overview"));
  });

  it("stay on their own page: no step sends the person to another page in the sidebar", () => {
    for (const section of TOUR_PAGES) {
      for (const step of pageTourSteps(section, macosStrings)) expect(step.click !== undefined && String(step.element).includes("sidebar-")).toBe(false);
    }
  });
});
