// A rule in probation, as `rules show --local` reports it under `probation`: OpenBox checks it on
// every call and records what it would have stopped, and it stops nothing until the developer arms
// it. The counts come from the trace on this Mac; a trace that is missing or cannot be read is "not
// measured", never quiet. The CLI leaves `probation` out in an agent session.

/** A call the rule would have stopped. */
export interface ProbationAction {
  id: string;
  at: string;
  tool?: string;
  /** The check could not decide; enforced, it would have asked. */
  undecided?: boolean;
  /** The developer confirmed it should have been stopped (`rules confirm-real`). */
  confirmed_real?: boolean;
}

export interface Probation {
  measured: boolean;
  not_measured?: string;
  evaluated: number;
  would_have_stopped: number;
  confirmed_real: number;
  not_checked: number;
  since?: string;
  restarted?: boolean;
  retained_days: number;
  offer: boolean;
  offer_not_measured?: string;
  reminder: boolean;
  actions: ProbationAction[];
  /** "in probation; evaluated N times, would have stopped M", as the CLI words it. */
  text: string;
}

const isAction = (v: unknown): v is ProbationAction => {
  if (typeof v !== "object" || v === null) return false;
  const a = v as Record<string, unknown>;
  return typeof a.id === "string" && a.id !== "" && typeof a.at === "string";
};

/** The rule's probation figures, or undefined for anything this app cannot read as them. */
export function probationOf(v: unknown): Probation | undefined {
  if (typeof v !== "object" || v === null) return undefined;
  const p = v as Record<string, unknown>;
  if (typeof p.measured !== "boolean" || typeof p.text !== "string" || typeof p.offer !== "boolean" || typeof p.reminder !== "boolean") return undefined;
  const n = (k: string) => (typeof p[k] === "number" ? (p[k] as number) : 0);
  return {
    measured: p.measured,
    not_measured: typeof p.not_measured === "string" ? p.not_measured : undefined,
    evaluated: n("evaluated"),
    would_have_stopped: n("would_have_stopped"),
    confirmed_real: n("confirmed_real"),
    not_checked: n("not_checked"),
    since: typeof p.since === "string" ? p.since : undefined,
    restarted: p.restarted === true,
    retained_days: n("retained_days"),
    // An offer or a reminder is only as good as the measurement behind it.
    offer: p.measured && p.offer,
    offer_not_measured: typeof p.offer_not_measured === "string" ? p.offer_not_measured : undefined,
    reminder: p.measured && p.reminder,
    actions: Array.isArray(p.actions) ? p.actions.filter(isAction) : [],
    text: p.text,
  };
}

const sentence = (s: string) => s.charAt(0).toUpperCase() + s.slice(1) + (s.endsWith(".") ? "" : ".");

/** The counter, as one sentence: "In probation; evaluated 21 times, would have stopped 1." */
export const probationLine = (p: Probation): string => sentence(p.text);

/** What to do next, or null: the arming offer, the reminder, or why there can be no offer yet. */
export function probationAdvice(p: Probation): string | null {
  if (!p.measured) return null;
  if (p.offer) return `Ready to arm: 7 days and ${p.evaluated} evaluations, and nothing it would have stopped that you did not confirm.`;
  if (p.reminder) return `In probation for the whole retained window (${p.retained_days} days) without qualifying to arm, so it still stops nothing. Arm it, edit it, or delete it.`;
  if (p.offer_not_measured) return `Arming is not offered: ${p.offer_not_measured}.`;
  return null;
}

/** The would-have-stopped calls the developer has not confirmed yet. */
export const unconfirmed = (p: Probation): ProbationAction[] => p.actions.filter((a) => !a.confirmed_real);

/**
 * Arming offers put off with "Not Now", kept in the session's storage (this Mac's, or a tour's example
 * session's) by rule and revision: an offer put off stays hidden for that revision, and a new revision of
 * the rule is offered again. Putting an offer off changes no rule and hides nothing else: the reminder, the
 * counter and the Probation dialog stay as they are.
 */
export const NOT_NOW_KEY = "openbox.probation.not-now.v1";
/** Bounds the list: the oldest offers put off are forgotten first, and may be offered again. */
const NOT_NOW_LIMIT = 200;

/** The rule revision an offer is for. */
export interface OfferedRevision {
  rule_uid: string;
  rule_revision_uid: string;
}

const offerKey = (r: OfferedRevision) => `${r.rule_uid}\u0000${r.rule_revision_uid}`;

/** The offers put off, as stored; anything else in storage reads as none. */
function putOff(storage: Storage): string[] {
  try {
    const saved: unknown = JSON.parse(storage.getItem(NOT_NOW_KEY) ?? "[]");
    return Array.isArray(saved) ? saved.filter((k): k is string => typeof k === "string") : [];
  } catch {
    return [];
  }
}

/** Whether the arming offer for this revision of the rule was put off. A rule with no identity is never. */
export function offerPutOff(storage: Storage, r: OfferedRevision): boolean {
  return r.rule_uid !== "" && r.rule_revision_uid !== "" && putOff(storage).includes(offerKey(r));
}

/** Puts off the arming offer for this revision of the rule. Unsaved (storage closed), it still holds for the caller's view. */
export function putOffOffer(storage: Storage, r: OfferedRevision) {
  if (r.rule_uid === "" || r.rule_revision_uid === "") return;
  const key = offerKey(r);
  const next = [...putOff(storage).filter((k) => k !== key), key].slice(-NOT_NOW_LIMIT);
  try {
    storage.setItem(NOT_NOW_KEY, JSON.stringify(next));
  } catch {
    // Still hidden for this view, only not remembered.
  }
}
