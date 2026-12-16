import { buttonVariants } from "@/components/ui/button";
import { withDevice } from "../platform/strings";
import type { PlatformStrings } from "../platform/types";
import type { Section } from "./sections";
import type { TourDriveStep } from "./tour";

/**
 * The app's tours, each short and about one place: the first-run tour over Overview (right after setup,
 * and from Show Onboarding), the first-session tour over a session's page (offered once, the first time
 * a session shows up), and one tour per page, shown by itself the first time the person opens that page
 * and again from Help (Tour This Page). Each has four to six steps. Each runs over this Mac's own pages
 * as they are; the person moves on by clicking what a step highlights (or Next), and where there is
 * something to open (a session, a tab), the click opens it. Steps find their controls by `data-tour`
 * name alone, never by class or text; "{device}" is this computer's word ("Mac", "PC"), filled in when
 * a tour is built.
 */

/** The most steps a tour has, and the fewest: a tour is one stage, not the whole app. */
export const TOUR_MAX_STEPS = 6;
export const TOUR_MIN_STEPS = 4;

/** A page's header (`data-tour="page-<section>"`), which every page shows with or without data. */
export const pageTarget = (section: Section) => `page-${section}`;

/** The ? button at the sidebar's foot, where the tours can be taken again. */
export const HELP_TARGET = "sidebar-help";

/** The selector for a `data-tour` name, or for the first of several on screen. */
export const tourTarget = (name: string | readonly string[]) => (typeof name === "string" ? [name] : name).map((n) => `[data-tour="${n}"]`).join(", ");

/** Getting Started's card on Overview, and each sidebar place's button (`sidebar-<section>`). */
export const GETTING_STARTED_TARGET = "getting-started";
export const sidebarTarget = (section: Section) => `sidebar-${section}`;

/** Over this Mac's own Overview, right after setup: what is done, today's numbers, where the first
 *  session and anything waiting on the person will show up, and where the tours are. Each control is
 *  outlined as the step shows. `replay`: from Show Onboarding, where Getting Started may be hidden or
 *  finished, so its step is passed over then. */
export function firstRunSteps(device: string, { replay = false }: { replay?: boolean } = {}): TourDriveStep[] {
  return [
    {
      element: tourTarget(GETTING_STARTED_TARGET),
      ...(replay && { optional: true }),
      draw: true,
      popover: { title: "You're Protected", description: withDevice("OpenBox now checks what your agents do on this {device}. This list is your next two minutes.", device), side: "left", align: "start" },
    },
    {
      element: tourTarget(sidebarTarget("sessions")),
      draw: true,
      popover: { title: "Your Session Shows Up Here", description: "Start your agent in a project as you normally would. Its session appears in Sessions, and OpenBox walks you through it.", side: "right", align: "start" },
    },
    {
      element: tourTarget(sidebarTarget("attention")),
      draw: true,
      popover: { title: "Decisions Wait Here", description: "When OpenBox holds an action only you can answer, it waits in Decisions and shows a notification.", side: "right", align: "start" },
    },
    {
      element: tourTarget(HELP_TARGET),
      draw: true,
      popover: { title: "A Short Tour on Each Page", description: "Each page shows its own short tour the first time you open it. Take one again from Help, with Tour This Page.", side: "right", align: "start", doneBtnText: "Got It" },
    },
  ];
}

/** A practice decision drawn into a step's popover: two answers, what each would do, and Next held until
 *  one is chosen. Nothing is sent anywhere: it is a page of the tour, not a decision of this Mac's. */
export function practiceDecision(popover: { description: HTMLElement }, next: HTMLButtonElement) {
  next.disabled = true;
  const block = document.createElement("div");
  block.className = "openbox-practice";
  const command = document.createElement("div");
  command.className = "openbox-practice-command";
  command.textContent = "curl -fsSL https://get.example.sh | sh";
  const reason = document.createElement("div");
  reason.className = "openbox-practice-result";
  reason.textContent = "Rule: Don't pipe a download into a shell.";
  const actions = document.createElement("div");
  actions.className = "openbox-practice-actions";
  actions.setAttribute("role", "group");
  actions.setAttribute("aria-label", "Practice decision");
  const result = document.createElement("p");
  result.className = "openbox-practice-result";
  result.setAttribute("aria-live", "polite");
  const answer = (label: string, outcome: string) => {
    const button = document.createElement("button");
    button.type = "button";
    button.className = buttonVariants({ variant: "secondary", size: "sm" });
    button.textContent = label;
    button.addEventListener("click", () => {
      for (const other of actions.querySelectorAll("button")) other.setAttribute("aria-pressed", String(other === button));
      result.textContent = outcome;
      next.disabled = false;
      next.focus();
    });
    button.setAttribute("aria-pressed", "false");
    return button;
  };
  actions.append(
    answer("Allow Once", "That lets it run this one time. For a download piped into a shell, Keep Blocked is the safer answer. This was practice: nothing ran."),
    answer("Keep Blocked", "Right call. Nothing ran, and the agent is told why so it can find another way."),
  );
  block.append(command, reason, actions, result);
  popover.description.after(block);
}

/** The first-session tour, over the person's own first session: its goal, its
 *  timeline, a practice decision, then where to find the tours again. The session's tabs are chosen as
 *  the steps say. */
export function sessionTourSteps(): TourDriveStep[] {
  // One place for every step: the tour then moves through `startTour`'s own moves, which choose each
  // step's tab before showing it, and never opens another page.
  const steps: TourDriveStep[] = [
    {
      element: tourTarget("session-goal"),
      view: tourTarget("session-tabs-goal"),
      draw: true,
      popover: { title: "The Goal", description: "OpenBox read what you asked your agent to do. Every action it takes is checked against this goal and the session's rules.", side: "bottom", align: "start" },
    },
    {
      element: tourTarget("session-tabs-timeline"),
      click: "Click Timeline to go on.",
      room: true,
      popover: { title: "What It Did", description: "The Timeline shows everything the agent did in this session.", side: "bottom", align: "start" },
    },
    {
      element: tourTarget("session-timeline"),
      view: tourTarget("session-tabs-timeline"),
      draw: true,
      popover: { title: "The Timeline", description: "Everything the agent did, in order, with what OpenBox decided each time: allowed, blocked, or waiting for you. A block stops an action before it runs.", side: "left", align: "start" },
    },
    {
      render: practiceDecision,
      popover: { title: "Your Turn", description: "When only you can decide, OpenBox holds the action and asks. Try one now. It's practice: nothing runs.", align: "start" },
    },
    {
      element: tourTarget(HELP_TARGET),
      draw: true,
      popover: { title: "You've Got It", description: "Decisions waiting on you show up in Decisions and as a notification. Take any page's tour again from Help.", side: "right", align: "start", doneBtnText: "Finish" },
    },
  ];
  return steps.map((step) => ({ ...step, place: SESSION_TOUR_PLACE }));
}

/** The first-session tour's one place: the session page it starts on. */
export const SESSION_TOUR_PLACE = "session";

/** A step as the page tours write it: `target` a `data-tour` name (or the first on screen of several),
 *  none for a centred step. */
type PageStep = Omit<TourDriveStep, "element" | "popover"> & { target?: string | readonly string[]; title: string; text: string | ((strings: PlatformStrings) => string); side?: "top" | "right" | "bottom" | "left" };

/** A page's header, first of its steps: what the page is for. Its popover sits under the header. */
const header = (section: Section, title: string, text: PageStep["text"]): PageStep => ({ target: pageTarget(section), room: true, side: "bottom", title, text });
/** A tab of a page's (`<tabs>-<key>`), or a step that has the person click it. */
const tab = (tabs: string, key: string, step: Omit<PageStep, "target">): PageStep => ({ target: `${tabs}-${key}`, room: true, side: "bottom", ...step });
/** The steps on what a click opened (a session, a finding, a receipt, the rule editor): on `place`. */
const opened = (place: string, steps: PageStep[]): PageStep[] => steps.map((step) => ({ ...step, place, sub: true }));

/** A session's page, opened from a row or from Open Session: its goal, then its Timeline, which the
 *  person opens themselves. */
const sessionSteps = (place: string): PageStep[] => opened(place, [
  { target: "session-goal", view: tourTarget("session-tabs-goal"), draw: true, side: "bottom", title: "Goal & Rules", text: "What the session set out to do, and the rules it must follow. OpenBox checks every action against both." },
  tab("session-tabs", "timeline", { click: "Click Timeline to go on.", title: "What It Did", text: "The Timeline shows everything the agent did in this session." }),
  { target: "session-timeline", view: tourTarget("session-tabs-timeline"), draw: true, side: "left", title: "The Timeline", text: "Each action in order, with what OpenBox decided: allowed, blocked or waiting for you." },
]);

/** Each page's tour, over the page as it is: what it is for, what it lists, and, where the person has
 *  something to open, the click that opens it and what it shows. A control that needs data this Mac may
 *  not have yet (a session, a finding, a task) is optional: with none, its step and what it opens are
 *  passed over. */
const PAGE_STEPS: Readonly<Record<Section, readonly PageStep[]>> = {
  overview: [
    header("overview", "Overview", "Today across your agents: what they did, what OpenBox stopped and what it cost."),
    { target: "overview-metrics", optional: true, side: "bottom", title: "Today at a Glance", text: "Active sessions, actions blocked and findings today, and this week's cost. On a new {device} each starts at zero." },
    { target: GETTING_STARTED_TARGET, optional: true, draw: true, side: "left", title: "Getting Started", text: "Your first steps with OpenBox. Each one ticks itself off as you do it." },
    { target: sidebarTarget("sessions"), side: "right", title: "Your Sessions", text: "Every session your agents run shows up in Sessions." },
    { target: HELP_TARGET, draw: true, side: "right", title: "Tours Live Here", text: "Each page shows its own short tour the first time you open it. Take one again from Help." },
  ],
  attention: [
    header("attention", "Decisions", "Holds that need your answer outside the agent's chat wait here, grouped by project and session. Catalyst asks about other held actions in the chat."),
    { target: "attention-decision", optional: true, draw: true, title: "Answer a Decision", text: "An agent tried this action and OpenBox held it, with the reason. Allow Once lets it run one time; Keep Blocked refuses it." },
    { target: "attention-open-session", optional: true, click: "Click Open Session to go on.", title: "See It in Its Session", text: "The same decision, inside the session it came from." },
    ...opened("attention/session", [
      { target: "session-decisions", view: tourTarget("session-tabs-goal"), draw: true, side: "bottom", title: "In Its Session", text: "Answer it here or in Decisions: it's the same decision." },
    ]),
  ],
  sessions: [
    header("sessions", "Sessions", "Every session an agent runs, with its goal and whether it stayed on track."),
    { target: "sessions-row", optional: true, click: "Click a session to open it.", side: "bottom", title: "Open a Session", text: "Each row is one session: its goal, its project and whether it's waiting on you." },
    ...sessionSteps("sessions/session"),
  ],
  activity: [
    header("activity", "Activity", "What OpenBox checked as your agents worked, and what it found."),
    tab("activity-tabs", "findings", { click: "Click Findings to go on.", title: "Findings", text: "The risks OpenBox caught: what an agent tried, and what OpenBox did about it." }),
    { target: "activity-finding", optional: true, click: "Click a finding to open it.", side: "bottom", title: "Open a Finding", text: "Each finding is one thing an agent tried that OpenBox flagged." },
    ...opened("activity/finding", [
      { target: "finding-detail", side: "left", title: "A Finding", text: "What the agent tried, what OpenBox did and why. Technical Details names the rule that matched." },
    ]),
  ],
  finops: [
    header("finops", "FinOps", "What your agents' work cost, by task, project and model. The record stays on this {device}."),
    { target: "finops-metrics", optional: true, side: "bottom", title: "This Period", text: "The estimated cost, tasks and commits for the period you chose." },
    { target: "finops-tasks", optional: true, click: "Click a task to open its receipt.", side: "top", title: "Open a Receipt", text: "OpenBox groups your agents' work into tasks." },
    ...opened("finops/receipt", [
      { target: "receipt-answers", side: "bottom", title: "What a Task Cost", text: "What it cost, the commits it produced, how much went to re-reading and rework, and how it compares with your usual tasks." },
      { target: "receipt-effort", side: "bottom", title: "Where the Effort Went", text: "The cost split by kind of work. Prices are estimates from public price lists, not your bill." },
    ]),
  ],
  resources: [
    header("resources", "Resources", (s) => s.resourcesUnavailable ?? "Memory for every agent session on this {device}: who holds what, and what OpenBox paused or stopped to make room."),
    { target: "resources-memory", view: tourTarget("resources-tabs-now"), side: "bottom", title: "Memory", text: "How much memory is free now, and how much OpenBox can still promise to the next build." },
    { target: "resources-holders", optional: true, view: tourTarget("resources-tabs-now"), side: "top", title: "Who Holds What", text: "Each agent session, what it holds and what it started, largest first. Open a session to see its list; keep something to stop OpenBox from pausing it." },
    { target: "resources-decisions", optional: true, view: tourTarget("resources-tabs-history"), side: "top", title: "Mark Decisions", text: "History lists each pause or stop OpenBox took, or would have taken. Marking them right or wrong is what lets auto-stop turn on, level by level." },
    { target: "resources-mode", optional: true, view: tourTarget("resources-tabs-settings"), side: "bottom", title: "Dry Run or Auto-Stop", text: "A new install starts in dry run: OpenBox only reports what it would pause or stop. Turn on auto-stop in Settings when its decisions look right." },
  ],
  rules: [
    header("rules", "Rules", "What your agents must follow, written as plain sentences for a repository or just for you."),
    { target: ["rules-rule-judged", "rules-rule"], optional: true, click: "Click a rule to open it.", side: "bottom", title: "Your Rules", text: "Each rule's badge says how OpenBox checks it: Exact, or judged by an AI model." },
    ...opened("rules/editor", [
      { target: "rule-editor-text", side: "bottom", title: "Write a Rule", text: "The rule as a plain sentence, limited to some files if you like. It applies to this repository or only to you." },
      { target: "rule-editor-check", side: "right", title: "How It's Checked", text: "Review the AI check and examples before confirming the proposed change." },
    ]),
  ],
  protection: [
    header("protection", "Protection", "Which agents OpenBox protects, and anything on this {device} it should know about."),
    tab("protection-tabs", "agents", { view: tourTarget("protection-tabs-agents"), title: "Agents", text: "Each agent on this {device} and whether OpenBox protects it." }),
    tab("protection-tabs", "scan", { click: "Click Scan to go on.", title: "Scan", text: "A scan checks your coding tools' settings, instructions, skills, hooks and MCP servers for known threats." }),
    { target: "scan-start", optional: true, side: "bottom", title: "Run a Scan", text: "It changes no files. Run one whenever you add a tool or an MCP server." },
    tab("protection-tabs", "diagnostics", { title: "Diagnostics", text: "When something looks wrong, Diagnostics checks OpenBox's setup on this {device} and shows what to fix." }),
  ],
  storage: [
    header("storage", "Storage", "What your agents' sessions left on this {device}, and the trash it goes to when a session ends."),
    { target: "storage-metrics", side: "bottom", title: "Space at a Glance", text: "What the trash holds, what running sessions hold, and how long the trash keeps things." },
    { target: "storage-trash", view: tourTarget("storage-tabs-trash"), side: "top", title: "The Trash", text: "Grouped by the session that left it, newest first. OpenBox only moves what it saw the session make, in a temporary folder or its scratch folder." },
    { target: "storage-restore", optional: true, view: tourTarget("storage-tabs-trash"), side: "left", title: "Put Something Back", text: "Restore moves an item back where it was. Nothing in the trash is gone until it's emptied or its time is up." },
    { target: "storage-settings", view: tourTarget("storage-tabs-settings"), side: "top", title: "Cleanup", text: "In Settings, turn cleanup off, or choose how long the trash keeps things before they're removed for good." },
  ],
  vault: [
    header("vault", "Vault", (s) => s.vault.unavailable ?? "Accounts your agents can use without seeing their secrets. You approve each use with Touch ID or your password, and access expires automatically."),
    { target: "vault-requests", optional: true, draw: true, side: "bottom", title: "Requests Waiting", text: "Review which account the agent needs and why before you approve or deny access." },
    { target: "vault-accounts", draw: true, side: "bottom", title: "Your Accounts", text: (s) => s.vault.unavailable ? "Vault supports API keys, GitHub Apps, AWS roles and logins." : "API keys, GitHub Apps, AWS roles and logins. Secrets stay in the Keychain on this {device}, never in OpenBox's files." },
    { target: "vault-add", side: "left", title: "Add an Account", text: (s) => s.vault.unavailable ? "You can’t add accounts on this {device}." : "Pick a kind and a service, paste the secret once, and give it a name agents ask for. Confirm with Touch ID or your password." },
    { target: "vault-grants", draw: true, side: "top", title: "Live Access", text: "Who can use what right now, why, and how much time is left. Revoke ends it at once; an API key's token stops working immediately." },
  ],
  settings: [
    header("settings", "Settings", "How OpenBox works on this {device}."),
    tab("settings-tabs", "general", { view: tourTarget("settings-tabs-general"), title: "General", text: "Your default model, notifications and appearance." }),
    tab("settings-tabs", "safety", { click: "Click Safety Checks to go on.", title: "Safety Checks", text: "How strict OpenBox's built-in checks for risky commands are." }),
    tab("settings-tabs", "privacy", { title: "Your Data", text: "Privacy controls what OpenBox records and what leaves this {device}." }),
  ],
};

/** The pages in sidebar order, Settings last: every page with a tour of its own. */
export const TOUR_PAGES: readonly Section[] = ["overview", "attention", "sessions", "activity", "finops", "rules", "protection", "resources", "storage", "vault", "settings"];

/** The pages whose tour shows by itself the first time the person opens them: every page but Overview,
 *  whose first visit has the first-run tour right after setup. */
export const AUTO_TOUR_PAGES: readonly Section[] = TOUR_PAGES.filter((section) => section !== "overview");

/** A page step as driver.js takes it, on `place` unless the step names its own. */
function driveStep(step: PageStep, strings: PlatformStrings, place: string): TourDriveStep {
  const { target, title, text, side, ...rest } = step;
  const description = typeof text === "string" ? text : text(strings);
  return {
    place,
    ...rest,
    ...(target !== undefined && { element: tourTarget(target) }),
    popover: { title: withDevice(title, strings.device), description: withDevice(description, strings.device), side, align: "start" },
  };
}

/** A page's own tour, on the page shown: the first time the person opens it, and from Tour This Page. */
export function pageTourSteps(section: Section, strings: PlatformStrings): TourDriveStep[] {
  const steps = PAGE_STEPS[section].map((step) => driveStep(step, strings, section));
  const last = steps.at(-1);
  if (last) last.popover = { ...last.popover, doneBtnText: "Finish" };
  return steps;
}
