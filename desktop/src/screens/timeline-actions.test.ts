import { describe, expect, it } from "vitest";
import { targetOf, toolLabel } from "./timeline-actions";

describe("targetOf", () => {
  it("shows a wrap-up note's recap, not its JSON", () => {
    expect(toolLabel("mcp__ccd_turn__wrap_up")).toBe("Wrap-up note");
    expect(targetOf('{"recap":"Shipped the toolbar.","next":"Port Settings"}')).toBe("Shipped the toolbar.");
  });

  it("shows the recap of a wrap-up note whose input was clipped", () => {
    expect(targetOf('{"recap":"The plan is in \\"plans/x.md\\" and nothing is implemented yet. The work would happe…')).toBe('The plan is in "plans/x.md" and nothing is implemented yet. The work would happe…');
  });

  it("still prefers a command or file path, relative to the project", () => {
    expect(targetOf('{"command":"ls /repo/src"}', "/repo")).toBe("ls src");
    expect(targetOf('{"file_path":"/repo/x.ts"}', "/repo/")).toBe("x.ts");
  });
});
