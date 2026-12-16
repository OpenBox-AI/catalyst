import { type Config, type DestroyReason, type DriveStep, type Driver, type PopoverDOM, driver } from "driver.js";
import { buttonVariants } from "@/components/ui/button";

/** How a tour ended: finished, closed with its button or Esc, or dismissed by clicking outside it. */
export type TourCloseReason = DestroyReason;

/** The tour running now; starting another one stops it. */
let running: { tour: Driver; detach: () => void } | null = null;

/** Adds a button style to one of driver.js's own buttons, keeping its classes: driver.js finds its
 *  buttons by them, and its arrow keys and Esc stay theirs. */
function style(button: HTMLElement, classes: string) {
  button.classList.add(...classes.split(/\s+/).filter(Boolean));
}

/** The one driver.js setup every tour uses: OpenBox's popover, Mac wording and the keyboard. A step is
 *  drawn the moment it is asked for, with no motion: driver.js's animated move draws the popover from
 *  frame callbacks, which a window that is not painting (behind another, or a pane in the background)
 *  holds back for up to a second each. */
export function tourConfig(steps: DriveStep[]): Config {
  return {
    steps,
    animate: false,
    allowKeyboardControl: true,
    showProgress: true,
    progressText: "{{current}} of {{total}}",
    showButtons: ["previous", "next", "close"],
    nextBtnText: "Next",
    prevBtnText: "Back",
    doneBtnText: "Done",
    closeBtnLabel: "Close Tour",
    popoverClass: "openbox-tour",
    // The dimmed window is the app's own scrim, which already carries its opacity in each appearance.
    overlayColor: "var(--scrim)",
    overlayOpacity: 1,
    stagePadding: 4,
    stageRadius: 8,
    // A target that went away while the tour runs (a list reloading) is passed over, not pointed at.
    skipMissingElement: true,
    // The highlighted control is shown, not used: a click on it cannot open a menu under the tour,
    // change the page or, on the ? button, start another tour.
    disableActiveInteraction: true,
    onPopoverRender: (popover, opts) => {
      // A step's own move (settle) is that step's alone.
      popover.wrapper.style.translate = "";
      popover.wrapper.classList.remove("openbox-tour-moved");
      style(popover.nextButton, buttonVariants({ variant: "default", size: "sm" }));
      style(popover.previousButton, buttonVariants({ variant: "secondary", size: "sm" }));
      style(popover.closeButton, buttonVariants({ variant: "ghost", size: "icon-xs" }));
      // Skip ends the tour from any step but the last, where Done does: the same as Close (and Esc), so the
      // page counts as toured and the tour does not come back on its own.
      if (!opts.driver.isLastStep()) {
        const skip = document.createElement("button");
        skip.type = "button";
        skip.className = `openbox-tour-skip ${buttonVariants({ variant: "ghost", size: "sm" })}`;
        skip.textContent = "Skip Tour";
        skip.addEventListener("click", () => popover.closeButton.click());
        popover.footerButtons.prepend(skip);
      }
      // driver.js focuses this step's Next (Done on the last step) once this returns, so Enter and Space, which
      // a focused button answers itself, move the tour on, and on Back or Close do what those do: the tour
      // needs no key listener of its own. A modal it opens must not take focus back (Drawer, while a tour runs).
    },
  };
}

/** A press or focus on a tour's popover, which shows over a window or drawer a step points into: not a
 *  press outside that window, so it never closes what the step is about. */
export const onTourPopover = (target: EventTarget | null) => target instanceof Element && target.closest(".driver-popover") !== null;

/** A tour step, the page (`place`) it is on when the tour spans more than one page, whether its
 *  control may be missing from that page on any machine (`optional`: passed over when it is), and the
 *  tab or segment the page must show while it is up (`view`: a selector for its trigger, the first of
 *  several on screen). */
export type TourDriveStep = DriveStep & {
  place?: string;
  optional?: boolean;
  view?: string;
  /** The step's control is in the page's header (its title, tabs or toolbar): the page makes room under
   *  the header for the popover (TourOptions.makeRoom), so the popover covers none of the page. */
  room?: boolean;
  /** What the page must show for the step (`shows`, a selector; the step's control by default) and the
   *  control whose click shows it (`opener`, on the tab or segment `openerView` when that control is on
   *  one): a sub-page of its page (a session, a receipt, a window; the step's `place` then names both,
   *  "page/sub-page"), or a result such as a scan's. Asked for with `showView`, like a view, before the step
   *  is shown. */
  opens?: { opener: string; openerView?: string; shows?: string };
  /** The first-run tours draw an outline around the step's control, traced as a pen would, in place of a
   *  plain highlight (drawOutline). */
  draw?: boolean;
  /** Adds to the step's popover once it is drawn, after its buttons are styled: a practice decision, for
   *  one. `next` is the popover's Next (or Done) button, which it may hold disabled until it is answered. */
  render?: (popover: PopoverDOM, next: HTMLButtonElement) => void;
  /** The person moves on by using the step's control, not Next: the control takes their click (or Enter
   *  or Space), does what it always does (opens a session, a tab, a page), and the tour moves on to the
   *  next step, waiting for its control as a move to another page does. The popover says so with this
   *  line, and a pulsing marker sits on the control. */
  click?: string;
  /** Every other step with a control of the page's moves on when the person clicks that control, as Next
   *  does (`TAP_HINT` says so on a tour's first such step). The click is the tour's: the control itself is
   *  not used, so a tap on a button that would open or change something only moves the tour on. */
  /** On what a click step opened (a session, a receipt, an editor): passed over with the click step when
   *  that step is (its control is missing). The step after any click has no Back onto it: the click cannot be undone. */
  sub?: boolean;
};

/** The line on a tour's first step that moves on with a click on its control: the person learns once
 *  that clicking what is highlighted goes on, as Next does. */
export const TAP_HINT = "Click the highlighted part, or Next, to go on.";

/** How far outside its control a click still counts as on it: driver.js's stage padding. */
const TAP_SLOP_PX = 4;

/** The outline drawn around the shown step's control, if it has one. */
let outline: SVGSVGElement | null = null;
const SVG = "http://www.w3.org/2000/svg";
/** How far the outline stays outside its control, as driver.js's own stage padding and radius. */
const OUTLINE_PAD_PX = 6;
const OUTLINE_RADIUS_PX = 12;

/** Draws a rounded outline around `control`, traced along its border once (tour.css; a person who asked
 *  for reduced motion sees it whole at once), or moves the one drawn to it. Never takes a click. */
export function drawOutline(control: Element) {
  const r = control.getBoundingClientRect();
  const width = Math.max(r.width + OUTLINE_PAD_PX * 2, 1);
  const height = Math.max(r.height + OUTLINE_PAD_PX * 2, 1);
  if (!outline) {
    outline = document.createElementNS(SVG, "svg");
    outline.setAttribute("class", "openbox-tour-outline");
    outline.setAttribute("aria-hidden", "true");
    const rect = document.createElementNS(SVG, "rect");
    rect.setAttribute("pathLength", "1");
    outline.append(rect);
    document.body.append(outline);
  }
  outline.style.left = `${r.left - OUTLINE_PAD_PX}px`;
  outline.style.top = `${r.top - OUTLINE_PAD_PX}px`;
  outline.setAttribute("width", `${width}`);
  outline.setAttribute("height", `${height}`);
  outline.setAttribute("viewBox", `0 0 ${width} ${height}`);
  const rect = outline.firstElementChild!;
  rect.setAttribute("x", "1.25");
  rect.setAttribute("y", "1.25");
  rect.setAttribute("width", `${Math.max(width - 2.5, 0)}`);
  rect.setAttribute("height", `${Math.max(height - 2.5, 0)}`);
  rect.setAttribute("rx", `${OUTLINE_RADIUS_PX}`);
}

/** Takes the drawn outline away. */
export function clearOutline() {
  outline?.remove();
  outline = null;
}

/** The pulsing marker on a click step's control: where to click. Never takes a click itself. */
let clickMarker: HTMLElement | null = null;
/** Puts the click marker at the centre of `control`'s leading part, or moves it there. */
export function drawClickMarker(control: Element) {
  const r = control.getBoundingClientRect();
  // One left behind by a page that replaced the whole document is drawn afresh.
  if (clickMarker && !clickMarker.isConnected) clickMarker = null;
  if (!clickMarker) {
    clickMarker = document.createElement("div");
    clickMarker.className = "openbox-tour-click";
    clickMarker.setAttribute("aria-hidden", "true");
    clickMarker.innerHTML = '<span class="openbox-tour-click-ring"></span><svg viewBox="0 0 24 24" width="22" height="22"><path d="M5 3l14 7-6 2-2 6z" /></svg>';
    document.body.append(clickMarker);
  }
  // Wide controls (a row) are pointed at near their start, where their name is; small ones at their centre.
  const x = r.left + Math.min(r.width / 2, 48);
  clickMarker.style.left = `${Math.round(x)}px`;
  clickMarker.style.top = `${Math.round(r.top + r.height / 2)}px`;
}
/** Takes the click marker away. */
export function clearClickMarker() {
  clickMarker?.remove();
  clickMarker = null;
}

/** The control a step highlights, when it is one of the page's and not driver.js's stand-in for a centred step. */
function activeControl(): Element | null {
  const control = document.querySelector(".driver-active-element");
  return control && control.id !== "driver-dummy-element" ? control : null;
}

/** A place that is a sub-page of a page ("page/sub-page"): moving into or out of one always asks for the
 *  place, which starts the page afresh, so a sub-page left behind never stays open under the next step. */
const subPage = (place: string | undefined) => place?.includes("/") === true;

/** How far a popover stays in from the window's edges, as the page's own gutter. */
export const TOUR_EDGE_PX = 16;
/** How many frames a step looks for its popover's final place: driver.js places it over the frames after
 *  a step is highlighted, while the page settles. */
const PLACE_FRAMES = 12;

/** The popover, when it is drawn and driver.js has placed it (it marks the side it chose). driver.js keeps one
 *  popover for the whole tour and hides it while it moves to the next step: hidden, it measures as nothing,
 *  so nothing is placed from it. */
function placedPopover(): HTMLElement | null {
  const popover = document.querySelector<HTMLElement>(".driver-popover");
  if (!popover || popover.style.display === "none" || getComputedStyle(popover).display === "none") return null;
  const { width, height } = popover.getBoundingClientRect();
  if (width === 0 || height === 0) return null;
  return [...popover.classList].some((name) => name.startsWith("driver-popover-side-")) ? popover : null;
}

/** The gap a moved popover keeps from what it clears, as driver.js keeps from its control. */
const TOUR_GAP_PX = 12;

/** How far a popover must move along one axis to sit `TOUR_EDGE_PX` inside [low, high]. */
const inside = (start: number, end: number, low: number, high: number) =>
  start < low + TOUR_EDGE_PX ? low + TOUR_EDGE_PX - start : end > high - TOUR_EDGE_PX ? high - TOUR_EDGE_PX - end : 0;

const overlaps = (a: { left: number; right: number; top: number; bottom: number }, b: DOMRect) =>
  a.left < b.right && b.left < a.right && a.top < b.bottom && b.top < a.bottom;

/** Scrolls the area `control` scrolls in up by `by` pixels, if the control's top stays in that area. */
function scrollToFit(control: Element, by: number) {
  let area = control.parentElement;
  while (area && !(/(auto|scroll)/.test(getComputedStyle(area).overflowY) && area.scrollHeight > area.clientHeight)) area = area.parentElement;
  if (!area || by <= 0) return;
  if (control.getBoundingClientRect().top - by < area.getBoundingClientRect().top) return;
  area.scrollTop += by;
}

/** Where a step's popover goes once driver.js has placed it, as a translation from that place in whole
 *  pixels: TOUR_EDGE_PX inside the frame; for a step in the page's header (`room`), below the whole
 *  header, its tabs included; and never onto its own control, going to the control's other side instead
 *  when it would. Its arrow goes when it no longer sits where driver.js put it. Written once, and only on
 *  a change of a pixel or more: nothing here reacts to its own writes. Returns the popover's bottom. */
function settle(popover: HTMLElement, room: boolean, frame: DOMRect, pageTop: number | null): number {
  const [x = 0, y = 0] = popover.style.translate.split(/\s+/).map((v) => Number.parseFloat(v) || 0);
  const r = popover.getBoundingClientRect();
  const base = { left: r.left - x, right: r.right - x, top: r.top - y, bottom: r.bottom - y };
  const dx = Math.round(inside(base.left, base.right, frame.left, frame.right));
  let dy = 0;
  if (room) {
    if (pageTop !== null && base.top < pageTop + TOUR_GAP_PX) dy = pageTop + TOUR_GAP_PX - base.top;
  } else {
    dy = inside(base.top, base.bottom, frame.top, frame.bottom);
    const control = document.querySelector(".driver-active-element");
    const c = control && control.id !== "driver-dummy-element" ? control.getBoundingClientRect() : null;
    const moved = { left: base.left + dx, right: base.right + dx, top: base.top + dy, bottom: base.bottom + dy };
    if (control && c && dy !== 0 && overlaps(moved, c)) {
      const height = base.bottom - base.top;
      // Below its control, it goes above it; above, below it.
      const top = base.top >= c.bottom - 1 ? c.top - TOUR_GAP_PX - height : c.bottom + TOUR_GAP_PX;
      const fits = top >= frame.top + TOUR_EDGE_PX && top + height <= frame.bottom - TOUR_EDGE_PX;
      dy = fits ? top - base.top : 0;
      // Fitting neither, a popover below its control has the page scroll up just enough for it, when the
      // control stays in view; the scroll places it again. Otherwise it stays where driver.js put it.
      if (!fits && base.top >= c.bottom - 1) scrollToFit(control, Math.ceil(base.bottom - (frame.bottom - TOUR_EDGE_PX)));
    }
  }
  dy = Math.round(dy);
  if (Math.abs(dx - x) >= 1 || Math.abs(dy - y) >= 1) {
    popover.style.translate = dx === 0 && dy === 0 ? "" : `${dx}px ${dy}px`;
    popover.classList.toggle("openbox-tour-moved", dy !== 0);
  }
  return base.bottom + dy;
}

/** A tab or segment trigger is the one shown: Radix marks a tab `aria-selected`/`data-state="active"`,
 *  a segment `aria-checked`/`data-state="on"`. */
export function selectedView(trigger: Element): boolean {
  const state = trigger.getAttribute("data-state");
  return state === "active" || state === "on" || trigger.getAttribute("aria-selected") === "true" || trigger.getAttribute("aria-checked") === "true";
}

/** How long a step on another page waits for its control once that page is asked for (driver.js's own
 *  `waitForElement`). One that never shows (a page that failed to open) is shown centred instead, so the
 *  person always gets the step and the tour never hangs. */
export const TOUR_TARGET_WAIT_MS = 3000;

const present = (step: DriveStep) => typeof step.element !== "string" || document.querySelector(step.element) !== null;

export interface TourOptions {
  /** Runs once when the person ends the tour, for every reason (finished, Close, Esc, a click outside). */
  onClose: (reason: TourCloseReason) => void;
  /** Runs once, when the first popover is displayed. */
  onShown?: () => void;
  /** Opens the tour on a later step (the screenshot page captures each step that way). */
  startAt?: number;
  /** Opens a step's page, afresh: a sub-page open on it closes. Given it, a move to a step whose control is
   *  not shown and that has a `place` asks for that page first, on Next, Back, the arrow keys and at the
   *  start alike; so does any move into or out of a sub-page. */
  navigate?: (place: string) => void;
  /** The page shown is still reading what it shows. While it is, an optional step whose control is not
   *  there yet is waited for (up to TOUR_TARGET_WAIT_MS) rather than passed over: it may yet appear. */
  loading?: () => boolean;
  /** Shows the tab or segment whose trigger has this `data-tour` name. Given it, a step with a `view` is
   *  shown only once the page shows that view (and is no longer `loading`), however the step is
   *  reached: Next, Back, the arrow keys or the start. Without it, views are left as they are. */
  showView?: (name: string) => void;
  /** Makes room under the page's header down to `popoverBottom` (a viewport y) for a step's popover, or,
   *  given null, gives the page its room back. Called with the popover's bottom once a `room` step's
   *  popover is placed, and with null before any other step is shown and when the tour ends. */
  makeRoom?: (popoverBottom: number | null) => void;
  /** The app's frame in the window (the window itself by default): every popover keeps TOUR_EDGE_PX
   *  inside it. */
  frame?: () => DOMRect | null;
  /** Where the page's content starts (a viewport y), below its header and tabs: a `room` step's popover
   *  sits below it. */
  pageTop?: () => number | null;
}

/** How often a waiting move looks again besides on each change to the page: for a condition that changes without it. */
const LOADING_POLL_MS = 50;

/**
 * Starts a tour over `steps`, stopping any tour already running. `onClose` runs once when the person
 * ends it. The returned stop ends it without `onClose`, as when its page went away. With `navigate`, a tour moves across pages: a move
 * to a step on another page opens that page once, then driver.js waits up to TOUR_TARGET_WAIT_MS for
 * the step's control and shows the step, centred if the control never came. driver.js owns that wait,
 * so a tour ended or replaced during it opens nothing more. An optional step whose control is missing
 * from its page, the one shown, is passed over at once, in either direction, unless that page is still
 * `loading`: then the move waits, up to TOUR_TARGET_WAIT_MS, for the control or for the page to finish.
 * A step with a `view` waits the same way for the page to show that view, asked for once with
 * `showView`; a step that `opens` something (a sub-page, a result) first has its opener asked for, on
 * the opener's own tab. A move into or out of a sub-page always asks for its place, so the page starts
 * afresh and Back closes what the later step opened. While a move waits, the popover is busy: its Back and Next are disabled, and a press is not
 * queued.
 */
export function startTour(steps: TourDriveStep[], { onClose, onShown, startAt = 0, navigate, loading, showView, makeRoom, frame = () => null, pageTop = () => null }: TourOptions): () => void {
  stopRunningTour();
  let attached = true;
  /** The step shown now (none while driver.js moves to the next one), the one placement routine places
   *  for: once driver.js draws the step's popover, again once it has highlighted the step, and whenever
   *  driver.js may have placed the popover anew: its control or the popover changing size (a layout
   *  change, never a style one, so placing it is never a cause) and the window resizing. */
  let shown: { index: number; room: boolean } | null = null;
  let queued = false;
  /** The room the page last made (a popover bottom), so it is asked for only when it changes. */
  let roomMade: number | null = null;
  const roomTo = (bottom: number | null) => {
    if (bottom === roomMade) return;
    roomMade = bottom;
    makeRoom?.(bottom);
  };
  /** Opens a step's page. The page drawn there is new and has made no room, whatever the last one had. */
  const open = (place: string) => {
    roomMade = null;
    navigate?.(place);
  };
  /** Places the shown step's popover once what asked for it has run, at most once at a time. While the popover is not
   *  drawn and placed yet (driver.js places it over a few frames), it looks again, up to PLACE_FRAMES. */
  const schedule = (frames = PLACE_FRAMES) => {
    if (queued) return;
    queued = true;
    const place = () => {
      queued = false;
      if (!shown) return;
      const popover = placedPopover();
      if (!popover) {
        // Not drawn yet: look again next frame.
        if (frames > 0) {
          queued = true;
          window.requestAnimationFrame(() => {
            queued = false;
            schedule(frames - 1);
          });
        }
        return;
      }
      const bottom = settle(popover, shown.room, frame() ?? new DOMRect(0, 0, window.innerWidth, window.innerHeight), pageTop());
      if (shown.room) roomTo(bottom);
      // The outline follows its control as the page settles, scrolls or resizes.
      const control = steps[shown.index]?.draw || steps[shown.index]?.click ? activeControl() : null;
      if (control) drawOutline(control);
      else clearOutline();
      if (control && steps[shown.index]?.click) drawClickMarker(control);
      else clearClickMarker();
    };
    // Once what asked for it has run (driver.js draws and places the popover in the same task), not a frame
    // later: frames can be held back for a second in a window that is not painting.
    queueMicrotask(place);
  };
  const onResize = () => schedule();
  window.addEventListener("resize", onResize);
  // A scroll anywhere moves the step's control, and driver.js places the popover again: so does the tour.
  window.addEventListener("scroll", onResize, true);
  // A window or drawer that opens with an animation (scaling in) is measured part way; once its animation
  // ends, driver.js measures the step again (a transform resizes nothing, so nothing else says so).
  const onAnimationEnd = (event: AnimationEvent) => {
    if (!shown || (event.target instanceof Element && event.target.closest(".driver-popover"))) return;
    tour.refresh();
    schedule();
  };
  window.addEventListener("animationend", onAnimationEnd, true);
  const resized = typeof ResizeObserver === "undefined" ? null : new ResizeObserver(onResize);
  /** Step `index` is shown: placed at once, and again whenever its control or popover resizes. */
  const show = (index: number) => {
    onShown?.();
    onShown = undefined;
    shown = { index, room: steps[index]?.room === true };
    resized?.disconnect();
    for (const element of [document.querySelector(".driver-popover"), document.querySelector(".driver-active-element")]) if (element) resized?.observe(element);
    schedule();
  };
  /** The listener a click step put on its control, taken off when the step goes. */
  let unlisten: (() => void) | null = null;
  /** The listener a step that moves on with a click on its control put on the window, taken off when the step goes. */
  let untap: (() => void) | null = null;
  const hide = () => {
    shown = null;
    resized?.disconnect();
    clearOutline();
    clearClickMarker();
    unlisten?.();
    unlisten = null;
    untap?.();
    untap = null;
  };
  /** Step `index` moves on, as with Next, when the person clicks its control. driver.js keeps the control
   *  from taking pointer events, so a click lands on what is under it: the click is matched by where it
   *  is, caught on the window before anything else sees it, and goes no further. A press there is caught
   *  too, so a tab that chooses itself on the press stays as it is. */
  let tapping: { index: number; control: Element } | null = null;
  const listenForTap = (index: number) => {
    const control = activeControl();
    if (control && untap && tapping?.index === index && tapping.control === control) return;
    untap?.();
    untap = null;
    if (!control) return;
    tapping = { index, control };
    const on = (event: MouseEvent) => {
      if (onTourPopover(event.target)) return false;
      const r = control.getBoundingClientRect();
      if (r.width === 0 && r.height === 0) return false;
      return event.clientX >= r.left - TAP_SLOP_PX && event.clientX <= r.right + TAP_SLOP_PX && event.clientY >= r.top - TAP_SLOP_PX && event.clientY <= r.bottom + TAP_SLOP_PX;
    };
    const press = (event: MouseEvent) => {
      if (!on(event)) return;
      event.preventDefault();
      event.stopPropagation();
    };
    const tap = (event: MouseEvent) => {
      if (!on(event)) return;
      event.preventDefault();
      event.stopPropagation();
      if (waiting || running?.tour !== tour || tour.getActiveIndex() !== index) return;
      // Next itself, so a tap does just what Next does: across pages, into a view, or Done on the last step.
      const next = document.querySelector<HTMLButtonElement>(".driver-popover-next-btn");
      if (next && !next.disabled) next.click();
    };
    window.addEventListener("pointerdown", press, true);
    window.addEventListener("mousedown", press, true);
    window.addEventListener("click", tap, true);
    untap = () => {
      window.removeEventListener("pointerdown", press, true);
      window.removeEventListener("mousedown", press, true);
      window.removeEventListener("click", tap, true);
    };
  };
  /** The first step that moves on with a click on its control, which says so once. */
  const firstTap = steps.findIndex((step) => typeof step.element === "string" && step.click === undefined);
  /** Step `index` moves on when the person uses its control: a click, or Enter or Space on it. The control
   *  does what it does first; the move follows once that has run, and waits for the next step's control. */
  let listening: { index: number; control: Element } | null = null;
  const listenForClick = (index: number) => {
    const control = activeControl();
    if (!control || (listening?.index === index && listening.control === control && unlisten)) return;
    unlisten?.();
    listening = { index, control };
    let done = false;
    const go = () => {
      if (done) return;
      done = true;
      unlisten?.();
      unlisten = null;
      window.setTimeout(() => { if (running?.tour === tour && tour.getActiveIndex() === index) move(index, 1); }, 0);
    };
    const onKey = (event: Event) => { if (event instanceof KeyboardEvent && (event.key === "Enter" || event.key === " ")) go(); };
    control.addEventListener("click", go);
    control.addEventListener("keydown", onKey);
    unlisten = () => { control.removeEventListener("click", go); control.removeEventListener("keydown", onKey); };
    // The keyboard goes where the click would: the control itself, so Enter or Space uses it. After
    // driver.js has put focus in its popover, which it does once the step is shown.
    if (control instanceof HTMLElement) window.setTimeout(() => { if (!done && running?.tour === tour) control.focus({ preventScroll: true }); }, 0);
    drawClickMarker(control);
  };
  const crossing = navigate !== undefined && steps.some((step) => step.place !== undefined);
  /** The step a move from `from` going `dir` shows: the next one, past any optional step that cannot be
   *  shown now. An optional step shows only when its page is the one shown (the one `from` is on) and
   *  its control is there; Back onto another page lands on its last step that every machine has.
   *  `unsure`: an optional step was passed over only because its control is not on that page yet. */
  const destination = (from: number, dir: 1 | -1) => {
    let to = from + dir;
    let unsure = false;
    // A click step passed over takes the steps on what it opens with it.
    let skipSub = false;
    for (let step = steps[to]; step; step = steps[to]) {
      if (skipSub && step.sub) { to += dir; continue; }
      skipSub = false;
      if (!(step.optional && (step.place !== steps[from]?.place || !present(step)))) break;
      if (step.place === steps[from]?.place) unsure = true;
      if (step.click && dir === 1) skipSub = true;
      to += dir;
    }
    return { to, unsure };
  };
  /** A move waiting for the page; another press meanwhile is not queued. */
  let waiting = false;
  /** The popover shows the wait: busy, with Back and Next disabled. */
  const busy = (on: boolean) => {
    const popover = document.querySelector<HTMLElement>(".driver-popover");
    if (on) popover?.setAttribute("aria-busy", "true");
    else popover?.removeAttribute("aria-busy");
    for (const button of popover?.querySelectorAll<HTMLButtonElement>(".driver-popover-prev-btn, .driver-popover-next-btn") ?? []) button.disabled = on;
  };
  /** Runs `go` once `ready` holds, or once TOUR_TARGET_WAIT_MS has passed. It looks again on every change
   *  to the page (what it waits for is the page drawing a control, a tab or its data), at once rather
   *  than on a timer, which a browser may slow to a second; and every LOADING_POLL_MS for what changes
   *  without the page. A tour ended or replaced meanwhile goes nowhere. */
  const when = (ready: () => boolean, go: () => void) => {
    if (ready()) return go();
    busy(true);
    waiting = true;
    const since = Date.now();
    let finished = false;
    let poll = 0;
    const finish = () => {
      finished = true;
      changes.disconnect();
      window.clearTimeout(poll);
      waiting = false;
    };
    const look = () => {
      if (finished) return;
      if (running?.tour !== tour) return finish();
      if (!ready() && Date.now() - since < TOUR_TARGET_WAIT_MS) return;
      finish();
      busy(false);
      go();
    };
    const changes = new MutationObserver(look);
    changes.observe(document.body, { subtree: true, childList: true, attributes: true, characterData: true });
    const tick = () => {
      look();
      if (!finished) poll = window.setTimeout(tick, LOADING_POLL_MS);
    };
    poll = window.setTimeout(tick, LOADING_POLL_MS);
  };
  /** Runs `go` once the page shows step `index`'s sub-page, then its view: each control is asked for once. */
  const inView = (index: number, go: () => void) => {
    const step = steps[index];
    const view = step?.view;
    const opens = step?.opens;
    if (step === undefined || showView === undefined || (view === undefined && opens === undefined)) return go();
    // Asked once per control: a page that starts afresh (a move to it) draws new ones, asked for again.
    const asked = new WeakSet<Element>();
    /** Asks for the control `selector` finds, once. */
    const ask = (selector: string) => {
      const control = document.querySelector(selector);
      const name = control?.getAttribute("data-tour");
      if (!control || !name || asked.has(control)) return;
      asked.add(control);
      showView(name);
    };
    when(() => {
      if (opens && (opens.shows === undefined ? !present(step) : document.querySelector(opens.shows) === null)) {
        // The sub-page is opened from its page, on the tab its opener is on.
        const tab = opens.openerView === undefined ? null : document.querySelector(opens.openerView);
        if (document.querySelector(opens.opener) === null && tab && !selectedView(tab)) ask(opens.openerView!);
        else ask(opens.opener);
        return false;
      }
      if (view === undefined) return !loading?.();
      const trigger = document.querySelector(view);
      if (trigger === null) return false;
      if (selectedView(trigger)) return !loading?.();
      ask(view);
      return false;
    }, go);
  };
  /** Moves from `from` going `dir`, asking for the destination's page first when it is another one, and
   *  for its view. */
  const move = (from: number, dir: 1 | -1) =>
    when(
      () => !(destination(from, dir).unsure && loading?.()),
      () => {
        const { to } = destination(from, dir);
        const step = steps[to];
        if (step === undefined) return dir === 1 ? tour.destroy() : undefined;
        const into = steps[from]?.place;
        if (step.place !== undefined && step.place !== into && (!present(step) || subPage(step.place) || subPage(into))) open(step.place);
        inView(to, () => tour.moveTo(to));
      },
    );
  const toward = (from: number, dir: 1 | -1) => () => {
    if (!waiting) move(from, dir);
  };

  // A page tour (no step with a place) is driver.js's alone, navigate or not. Across pages only a step
  // with a place moves through `toward`; the last step's Done and the first step's Back stay driver.js's.
  // An optional step is shown only once `toward` found its control, so it never waits for it.
  const config = tourConfig(
    // Before a step is highlighted, a page that made room for the last one gets it back, so the step's
    // control is measured where it is; once its popover is placed, it keeps off the window's edges and, for
    // a step in the page's header, the page makes room under the header down to it.
    steps.map((step, index): TourDriveStep => ({
      ...step,
      onHighlightStarted: () => {
        // Moving: nothing is placed until the step's popover is drawn.
        hide();
        if (!step.room) roomTo(null);
      },
      // driver.js has finished its move and placed the popover for the step's control where it ends up.
      onHighlighted: () => {
        show(index);
        if (step.click !== undefined) listenForClick(index);
        else listenForTap(index);
      },
    })).map((step, index): TourDriveStep => {
      // A click step's control takes the click, and its popover has no Next; the step after a click has no
      // Back onto it, since what the click opened cannot be closed from here.
      const noBack = index > 0 && steps[index - 1]?.click !== undefined;
      if (step.click === undefined && !noBack) return step;
      const buttons = (["previous", "next", "close"] as const).filter((b) => !(b === "next" && step.click !== undefined) && !(b === "previous" && noBack));
      return {
        ...step,
        ...(step.click !== undefined && { disableActiveInteraction: false }),
        popover: { ...step.popover, showButtons: [...buttons], ...(noBack && { onPrevClick: () => undefined }), ...(step.click !== undefined && { onNextClick: () => undefined }) },
      };
    }).map((step, index) =>
      crossing && step.place !== undefined
        ? {
            ...step,
            ...(!step.optional && { waitForElement: TOUR_TARGET_WAIT_MS, onElementMissing: "stay" as const }),
            popover: {
              ...step.popover,
              ...(index < steps.length - 1 && steps[index]?.click === undefined && { onNextClick: toward(index, 1) }),
              ...(index > 0 && steps[index - 1]?.click === undefined && { onPrevClick: toward(index, -1) }),
            },
          }
        : step,
    ),
  );
  const tour = driver({
    ...config,
    // driver.js counts a step whose control is not on screen as gone, so across pages Back and Next would
    // see no step on another page (Done in place of Next), and a control that never came would be skipped.
    skipMissingElement: !crossing,
    // driver.js draws the popover halfway through its move: placed in the frame after, so it shows where it
    // stays rather than jumping there once the move ends.
    onPopoverRender: (popover, opts) => {
      config.onPopoverRender?.(popover, opts);
      const index = opts.state.activeIndex;
      if (index !== undefined) steps[index]?.render?.(popover, popover.nextButton);
      const hint = index === undefined ? undefined : steps[index]?.click;
      if (hint !== undefined) {
        const line = document.createElement("p");
        line.className = "openbox-tour-click-hint";
        line.textContent = hint;
        popover.description.after(line);
      }
      else if (index !== undefined && index === firstTap && popover.wrapper.querySelector(".openbox-tour-tap-hint") === null) {
        const line = document.createElement("p");
        line.className = "openbox-tour-tap-hint";
        line.textContent = TAP_HINT;
        popover.description.after(line);
      }
      if (index !== undefined) show(index);
      // Listened for once the step's control is marked, whichever of driver.js's hooks comes first.
      if (index !== undefined && hint !== undefined) queueMicrotask(() => { if (tour.getActiveIndex() === index) listenForClick(index); });
      else if (index !== undefined) queueMicrotask(() => { if (tour.getActiveIndex() === index) listenForTap(index); });
    },
    onDestroyed: (_element, _step, { reason }) => {
      hide();
      window.removeEventListener("resize", onResize);
      window.removeEventListener("scroll", onResize, true);
      window.removeEventListener("animationend", onAnimationEnd, true);
      roomTo(null);
      const current = running;
      if (current?.tour === tour) running = null;
      if (!attached) return;
      attached = false;
      onClose(reason ?? "api");
    },
  });
  const entry = {
    tour,
    detach: () => {
      attached = false;
      hide();
      window.removeEventListener("resize", onResize);
      window.removeEventListener("scroll", onResize, true);
      window.removeEventListener("animationend", onAnimationEnd, true);
    },
  };
  running = entry;
  const first = steps[startAt];
  const opening = crossing && first?.place !== undefined && (!present(first) || subPage(first.place)) ? first : undefined;
  if (opening?.place !== undefined) open(opening.place);
  // A first step on a page just opened starts once its control is drawn, as a move to one does: driver.js's
  // own wait at the start of a tour does not see the control arrive and would hold the step for its whole wait.
  inView(startAt, () => (opening ? when(() => present(opening), () => tour.drive(startAt)) : tour.drive(startAt)));
  return () => {
    if (running !== entry) return;
    entry.detach();
    stopRunningTour();
  };
}

/** Ends the running tour, if any, without telling its caller. */
export function stopRunningTour() {
  const current = running;
  if (!current) return;
  running = null;
  current.detach();
  // Also cancels a step still waiting for its page: driver.js aborts its own wait on destroy.
  if (current.tour.isActive()) current.tour.destroy();
}

/** A tour is running now. */
export function tourRunning(): boolean {
  return running !== null;
}
