import { readFileSync } from "node:fs";
import { describe, expect, it } from "vitest";

// Radix (behind shadcn's Dialog, Sheet, Select, ScrollArea) injects <style> elements at runtime for
// scroll locking and scrollbars. The release CSP must let styles through while scripts stay locked.
const conf = JSON.parse(readFileSync(new URL("../../src-tauri/tauri.conf.json", import.meta.url), "utf8"));
const security = conf.app.security;
const directives = (csp: string) => Object.fromEntries(csp.split(";").map((d) => d.trim().split(/\s+/)).filter((d) => d[0]).map(([name, ...values]) => [name, values]));

describe("release content security policy", () => {
  const release = directives(security.csp);

  it("allows the inline styles shadcn's overlays inject", () => {
    expect(release["style-src"]).toEqual(["'self'", "'unsafe-inline'"]);
  });

  it("keeps scripts locked to the bundle", () => {
    expect(release["script-src"]).toEqual(["'self'"]);
    expect(security.csp).not.toMatch(/script-src[^;]*unsafe/);
  });

  it("stops Tauri adding a style nonce, which would make browsers ignore 'unsafe-inline'", () => {
    expect(security.dangerousDisableAssetCspModification).toEqual(["style-src"]);
  });
});
