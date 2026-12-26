import { describe, expect, it } from "vitest";
import { memoryStorage } from "../memory-storage";
import { NOT_NOW_KEY, offerPutOff, probationAdvice, probationLine, probationOf, putOffOffer, unconfirmed } from "./probation";

const base = { measured: true, evaluated: 20, would_have_stopped: 0, confirmed_real: 0, not_checked: 0, retained_days: 7, offer: true, reminder: false, actions: [], text: "in probation; evaluated 20 times, would have stopped 0" };

describe("probation figures", () => {
  it("reads the CLI's figures and words the counter and the offer", () => {
    const p = probationOf(base)!;
    expect(probationLine(p)).toBe("In probation; evaluated 20 times, would have stopped 0.");
    expect(probationAdvice(p)).toBe("Ready to activate: tested for 7 days on 20 actions, and everything it would have stopped, you agreed with.");
  });

  it("reminds about a rule in probation for the whole window", () => {
    const p = probationOf({ ...base, offer: false, reminder: true, would_have_stopped: 1, actions: [{ id: "a", at: "2026-12-05T10:12:00Z" }, { id: "b", at: "2026-12-05T10:13:00Z", confirmed_real: true }, { at: "x" }] })!;
    expect(probationAdvice(p)).toMatch(/testing for 7 days without being ready/);
    expect(p.actions.map((a) => a.id)).toEqual(["a", "b"]);
    expect(unconfirmed(p).map((a) => a.id)).toEqual(["a"]);
  });

  it("offers nothing from figures that were not measured", () => {
    const p = probationOf({ ...base, measured: false, offer: true, reminder: true, text: "in probation; not measured: the trace cannot be read" })!;
    expect(p.offer).toBe(false);
    expect(p.reminder).toBe(false);
    expect(probationAdvice(p)).toBeNull();
  });

  it("says why there is no offer when the trace keeps too few days", () => {
    expect(probationAdvice(probationOf({ ...base, offer: false, offer_not_measured: "the trace keeps 3 days; arming is offered after 7 days" })!))
      .toBe("Not ready to activate yet: the trace keeps 3 days; arming is offered after 7 days.");
  });

  it("refuses what is not the figures", () => {
    expect(probationOf(undefined)).toBeUndefined();
    expect(probationOf({ text: "x" })).toBeUndefined();
  });
});

describe("arming offers put off with Not now", () => {
  const rev = { rule_uid: "r1", rule_revision_uid: "rev1" };

  it("puts off that revision only, and a new revision is offered again", () => {
    const storage = memoryStorage();
    expect(offerPutOff(storage, rev)).toBe(false);
    putOffOffer(storage, rev);
    putOffOffer(storage, rev);
    expect(offerPutOff(storage, rev)).toBe(true);
    expect(offerPutOff(storage, { ...rev, rule_revision_uid: "rev2" })).toBe(false);
    expect(offerPutOff(storage, { ...rev, rule_uid: "r2" })).toBe(false);
    expect(JSON.parse(storage.getItem(NOT_NOW_KEY)!)).toHaveLength(1);
  });

  it("never puts off a rule with no identity", () => {
    const storage = memoryStorage();
    putOffOffer(storage, { rule_uid: "", rule_revision_uid: "" });
    expect(storage.getItem(NOT_NOW_KEY)).toBeNull();
    expect(offerPutOff(storage, { rule_uid: "", rule_revision_uid: "" })).toBe(false);
  });

  it("reads anything else in storage as nothing put off", () => {
    for (const saved of ["not json", "{\"r1\":true}", "[1, null]"]) {
      const storage = memoryStorage(new Map([[NOT_NOW_KEY, saved]]));
      expect(offerPutOff(storage, rev)).toBe(false);
      putOffOffer(storage, rev);
      expect(offerPutOff(storage, rev)).toBe(true);
    }
  });

  it("keeps the newest offers when the list is full, and survives storage that cannot be written", () => {
    const storage = memoryStorage();
    for (let i = 0; i < 205; i++) putOffOffer(storage, { rule_uid: `r${i}`, rule_revision_uid: "v" });
    expect(offerPutOff(storage, { rule_uid: "r0", rule_revision_uid: "v" })).toBe(false);
    expect(offerPutOff(storage, { rule_uid: "r204", rule_revision_uid: "v" })).toBe(true);
    const closed = { ...memoryStorage(), setItem: () => { throw new Error("quota"); } } as Storage;
    expect(() => putOffOffer(closed, rev)).not.toThrow();
  });
});
