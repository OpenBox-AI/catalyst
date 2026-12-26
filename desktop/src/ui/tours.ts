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
      popover: { title: "Catalyst is checking your agents", description: withDevice("Catalyst now checks what your agents do on this {device}. These steps take about two minutes.", device), side: "left", align: "start" },
    },
    {
      element: tourTarget(sidebarTarget("sessions")),
      draw: true,
      popover: { title: "Your chats show up here", description: "Start your agent in a project as you normally would. Find it under that project in the Workspace.", side: "right", align: "start" },
    },
    {
      element: tourTarget(sidebarTarget("attention")),
      draw: true,
      popover: { title: "Decisions wait here", description: "When Catalyst pauses an action that needs your answer, it waits in Decisions and sends a notification.", side: "right", align: "start" },
    },
    {
      element: tourTarget(HELP_TARGET),
      draw: true,
      popover: { title: "A short tour on each page", description: "Each page shows its own short tour the first time you open it. Take one again from Help › Tour this page.", side: "right", align: "start", doneBtnText: "Got it" },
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
  reason.textContent = "Rule: Don’t run scripts straight from the internet.";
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
    answer("Allow one retry", "That lets it try once more. For a script straight from the internet, Keep blocked is safer. This was practice: nothing ran."),
    answer("Keep blocked", "Right call. Nothing ran, and the agent is told why so it can find another way."),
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
      popover: { title: "The goal", description: "Catalyst read what you asked your agent to do. Every action it takes is checked against this goal and the chat’s rules.", side: "bottom", align: "start" },
    },
    {
      element: tourTarget("session-tabs-timeline"),
      click: "Click Timeline to go on.",
      room: true,
      popover: { title: "What it did", description: "The timeline shows what Catalyst recorded in this chat.", side: "bottom", align: "start" },
    },
    {
      element: tourTarget("session-timeline"),
      view: tourTarget("session-tabs-timeline"),
      draw: true,
      popover: { title: "The timeline", description: "Everything the agent did, in order, with what Catalyst decided each time: allowed, blocked or waiting for you.", side: "left", align: "start" },
    },
    {
      render: practiceDecision,
      popover: { title: "Your turn", description: "When only you can decide, Catalyst holds the action and asks. Try one now. It’s practice: nothing runs.", align: "start" },
    },
    {
      element: tourTarget(HELP_TARGET),
      draw: true,
      popover: { title: "You’ve got it", description: "Decisions waiting on you show up in Decisions and as a notification. Take any page's tour again from Help.", side: "right", align: "start", doneBtnText: "Finish" },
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
  { target: "session-goal", view: tourTarget("session-tabs-goal"), draw: true, side: "bottom", title: "Goal & rules", text: "What the chat set out to do, and the rules it must follow. Catalyst checks every action against both." },
  tab("session-tabs", "timeline", { click: "Click Timeline to go on.", title: "What it did", text: "The timeline shows what Catalyst recorded in this chat." }),
  { target: "session-timeline", view: tourTarget("session-tabs-timeline"), draw: true, side: "left", title: "The timeline", text: "Each action in order, with what Catalyst decided: allowed, blocked or waiting for you." },
]);

/** Each page's tour, over the page as it is: what it is for, what it lists, and, where the person has
 *  something to open, the click that opens it and what it shows. A control that needs data this Mac may
 *  not have yet (a session, a finding, a task) is optional: with none, its step and what it opens are
 *  passed over. */
const PAGE_STEPS: Readonly<Record<Section, readonly PageStep[]>> = {
  overview: [
    header("overview", "Overview", "Today across your agents: what they did, what Catalyst stopped and what it cost."),
    { target: "overview-metrics", optional: true, side: "bottom", title: "Today at a glance", text: "Active chats, blocked actions and findings today, and this week’s cost. On a new {device} each starts at zero." },
    { target: GETTING_STARTED_TARGET, optional: true, draw: true, side: "left", title: "Getting started", text: "Your first steps with Catalyst. Each one ticks itself off as you do it." },
    { target: sidebarTarget("sessions"), side: "right", title: "Workspace", text: "Find chats by project and see which need your attention." },
    { target: HELP_TARGET, draw: true, side: "right", title: "Tours live here", text: "Each page shows its own short tour the first time you open it. Take one again from Help." },
  ],
  attention: [
    header("attention", "Decisions", "Paused actions that need your answer here wait in this list, grouped by project and chat. Others are asked about in the agent’s chat."),
    { target: "attention-decision", optional: true, draw: true, title: "Answer a decision", text: "An agent tried this action and Catalyst held it, with the reason. Allow one retry lets it try one more time; Keep blocked refuses it." },
    { target: "attention-open-session", optional: true, click: "Click Open chat to go on.", title: "See it in its chat", text: "The same decision, inside the chat it came from." },
    ...opened("attention/session", [
      { target: "session-decisions", view: tourTarget("session-tabs-goal"), draw: true, side: "bottom", title: "In its chat", text: "Answer it here or in Decisions: it’s the same decision." },
    ]),
  ],
  sessions: [
    header("sessions", "Workspace", "Search chats or filter them by status. Expand a project to see its chats. Live now shows agents working together."),
    { target: "sessions-row", optional: true, click: "Click a chat to open it.", side: "bottom", title: "Open a chat", text: "Review the recorded conversation. Open More for the timeline, goal and rules, or changes made." },
    ...sessionSteps("sessions/session"),
  ],
  activity: [
    header("activity", "Activity", "What Catalyst checked as your agents worked, and what it found."),
    tab("activity-tabs", "findings", { click: "Click Findings to go on.", title: "Findings", text: "The risks Catalyst caught: what an agent tried, and what Catalyst did about it." }),
    { target: "activity-finding", optional: true, click: "Click a finding to open it.", side: "bottom", title: "Open a finding", text: "Each finding is one thing an agent tried that Catalyst flagged." },
    ...opened("activity/finding", [
      { target: "finding-detail", side: "left", title: "A finding", text: "What the agent tried, what Catalyst did and why. Technical details names the rule that matched." },
    ]),
  ],
  finops: [
    header("finops", "Costs", "What your agents’ work cost, by task, project and model. The record stays on this {device}."),
    { target: "finops-metrics", optional: true, side: "bottom", title: "This period", text: "The estimated cost, commits and tasks for the period you chose." },
    { target: "finops-cost-by", optional: true, side: "bottom", title: "Group by", text: "The period's cost by project, agent, work type or model." },
    { target: "finops-tasks", optional: true, click: "Click a task to open its details.", side: "top", title: "Open a task", text: "Catalyst groups your agents’ work into tasks." },
    ...opened("finops/receipt", [
      { target: "receipt-answers", side: "bottom", title: "What a task cost", text: "What it cost, the commits it produced, how much went to re-reading and rework, and how it compares with your usual tasks." },
      { target: "receipt-effort", side: "bottom", title: "Where the effort went", text: "The cost split by kind of work. Prices are estimates from public price lists, not your bill." },
    ]),
  ],
  resources: [
    header("resources", "Resources", (s) => s.resourcesUnavailable ?? "Memory used by each agent chat on this {device}, and what Catalyst paused or stopped to free some."),
    { target: "resources-memory", view: tourTarget("resources-tabs-now"), side: "bottom", title: "Memory", text: "How much memory is free now, and how much is left for the next build." },
    { target: "resources-holders", optional: true, view: tourTarget("resources-tabs-now"), side: "top", title: "Who holds what", text: "Each agent chat, what it holds and what it started, largest first. Open a chat to see its list; keep something to stop Catalyst from pausing it." },
    { target: "resources-decisions", optional: true, view: tourTarget("resources-tabs-history"), side: "top", title: "Mark Catalyst’s choices", text: "History lists each pause or stop Catalyst took, or would have taken. Marking them right or wrong is what lets auto-stop turn on, level by level." },
    { target: "resources-mode", optional: true, view: tourTarget("resources-tabs-settings"), side: "bottom", title: "Practice mode or auto-stop", text: "A new install starts in practice mode: Catalyst only reports what it would pause or stop. Turn on auto-stop here when its choices look right." },
  ],
  rules: [
    header("rules", "Rules", "What your agents must follow, written as plain sentences, for a project or just for you."),
    { target: ["rules-rule-judged", "rules-rule"], optional: true, click: "Click a rule to open it.", side: "bottom", title: "Your rules", text: "Each rule’s badge says how Catalyst checks it: Clear rule, or Needs judgement (checked by an AI model)." },
    ...opened("rules/editor", [
      { target: "rule-editor-text", side: "bottom", title: "Write a rule", text: "The rule as a plain sentence, limited to some files if you like. It applies to this project or only to you." },
      { target: "rule-editor-check", side: "right", title: "How it’s checked", text: "Review the AI check and examples before confirming the proposed change." },
    ]),
  ],
  protection: [
    header("protection", "Agents", "Which agents Catalyst checks, and anything on this {device} that needs fixing."),
    { target: "protection-tabs-agents", side: "bottom", title: "Agents", text: "Each agent on this {device} and whether Catalyst checks its actions." },
    { target: "protection-tabs-scan", side: "top", title: "Security Check", text: "Security Check looks for known threats in your agents’ settings, instructions, skills and connected tools." },
    { target: "scan-start", optional: true, side: "bottom", title: "Run a check", text: "It doesn’t change any files. Run one whenever you add a skill or connected tool." },
    { target: "protection-tabs-diagnostics", side: "top", title: "Diagnostics", text: "When something looks wrong, Diagnostics checks Catalyst’s setup on this {device} and shows what to fix." },
  ],
  storage: [
    header("storage", "Storage", "Review temporary files on this {device} and recover items from the trash."),
    { target: "storage-metrics", side: "bottom", title: "Space at a glance", text: "What’s in the trash, what each chat is using, and how long the trash keeps things." },
    { target: "storage-trash", view: tourTarget("storage-tabs-trash"), side: "top", title: "The trash", text: "Grouped by the chat that left it, newest first. Review one item at a time before restoring or permanently removing it." },
    { target: "storage-restore", optional: true, view: tourTarget("storage-tabs-trash"), side: "left", title: "Put something back", text: "Restore moves an item back where it was. Nothing in the trash is gone until it’s emptied or its time is up." },
    { target: "storage-settings", view: tourTarget("storage-tabs-settings"), side: "top", title: "Cleanup", text: "Under Cleanup, turn cleanup off, or choose how long the trash keeps things before they’re removed for good." },
  ],
  vault: [
    header("vault", "Vault", (s) => s.vault.unavailable ?? "Accounts your agents can use without seeing their secrets. You approve each use with Touch ID or your password, and access expires automatically."),
    { target: "vault-requests", optional: true, draw: true, side: "bottom", title: "Requests waiting", text: "Review which account the agent needs and why before you approve or deny access." },
    { target: "vault-accounts", draw: true, side: "bottom", title: "Your accounts", text: (s) => s.vault.unavailable ? "Vault supports API keys, GitHub Apps, AWS roles and logins." : "API keys, GitHub Apps, AWS roles and logins. Secrets stay in the Keychain on this {device}, never in Catalyst’s files." },
    { target: "vault-add", side: "left", title: "Add an account", text: (s) => s.vault.unavailable ? "You can’t add accounts on this {device}." : "Pick a kind and a service, paste the secret once, and give it a name agents ask for. Confirm with Touch ID or your password." },
    { target: "vault-grants", draw: true, side: "top", title: "Live access", text: "Who can use what right now, why, and how much time is left. Each one says what happens if you cancel it: an API key stops at once, AWS access runs until it expires, and a password should be changed." },
  ],
  settings: [
    header("settings", "Settings", "How Catalyst works on this {device}."),
    tab("settings-tabs", "general", { view: tourTarget("settings-tabs-general"), title: "General", text: "Your default model, notifications and appearance." }),
    tab("settings-tabs", "safety", { click: "Click Safety checks to go on.", title: "Safety checks", text: "How strict Catalyst’s built-in checks are." }),
    tab("settings-tabs", "privacy", { title: "Your data", text: "Privacy controls what Catalyst records and what leaves this {device}." }),
  ],
};

/** The pages in sidebar order, Settings last: every page with a tour of its own. */
export const TOUR_PAGES: readonly Section[] = ["overview", "attention", "sessions", "activity", "finops", "rules", "protection", "resources", "storage", "vault", "settings"];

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
