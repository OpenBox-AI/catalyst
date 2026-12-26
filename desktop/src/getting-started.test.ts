// @vitest-environment jsdom
import { beforeEach, describe, expect, it } from "vitest";
import { clearGettingStarted, readGettingStarted, updateGettingStarted } from "./getting-started";

describe("Getting started", () => {
  beforeEach(() => window.localStorage.clear());

  it("starts empty, keeps each change over the last, and forgets them all on clear", () => {
    expect(readGettingStarted()).toEqual({ started: false, dismissed: false, sessionTour: "not_offered", scanned: false });
    updateGettingStarted({ started: true });
    updateGettingStarted({ sessionTour: "offered" });
    expect(readGettingStarted()).toEqual({ started: true, dismissed: false, sessionTour: "offered", scanned: false });
    expect(JSON.parse(window.localStorage.getItem("openbox.getting-started.v1")!)).toMatchObject({ started: true, sessionTour: "offered" });
    clearGettingStarted();
    expect(readGettingStarted().started).toBe(false);
  });

  it("reads storage again once something else resets it, and returns the same state until it changes", () => {
    updateGettingStarted({ started: true });
    const first = readGettingStarted();
    expect(readGettingStarted()).toBe(first);
    window.localStorage.clear();
    expect(readGettingStarted().started).toBe(false);
  });

  it("treats anything malformed as not started", () => {
    window.localStorage.setItem("openbox.getting-started.v1", "{not json");
    expect(readGettingStarted().started).toBe(false);
    window.localStorage.setItem("openbox.getting-started.v1", JSON.stringify({ started: "yes", sessionTour: "maybe" }));
    expect(readGettingStarted()).toEqual({ started: false, dismissed: false, sessionTour: "not_offered", scanned: false });
  });

});
