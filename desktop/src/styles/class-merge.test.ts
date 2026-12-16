import { cn } from "cn";
import { describe, expect, it } from "vitest";

// shadcn components merge caller classes over their own with cn(). These pin the merges the
// OpenBox theme relies on, including the theme's own colour and type-scale names.
describe("cn merges classes the way the theme needs", () => {
  it("lets a later utility of the same kind win", () => {
    expect(cn("p-2", "p-4")).toBe("p-4");
    expect(cn("bg-primary", "bg-secondary")).toBe("bg-secondary");
    expect(cn("rounded-md", "rounded-full")).toBe("rounded-full");
  });

  it("keeps a text size and a text colour together", () => {
    expect(cn("text-sm", "text-primary-foreground")).toBe("text-sm text-primary-foreground");
    expect(cn("text-xs", "text-verdict-allow")).toBe("text-xs text-verdict-allow");
  });

  it("replaces one theme colour with another", () => {
    expect(cn("text-muted-foreground", "text-verdict-block")).toBe("text-verdict-block");
    expect(cn("bg-secondary", "bg-verdict-halt-bg")).toBe("bg-verdict-halt-bg");
  });

  it("drops falsy values", () => {
    expect(cn("font-heading", false, undefined, null, "")).toBe("font-heading");
  });
});
