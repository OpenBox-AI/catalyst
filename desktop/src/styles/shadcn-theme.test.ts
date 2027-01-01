import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

// shadcn reads its own variable names (--primary, --border, ...); theme.css is the one place those
// names are given values, and every value is an OpenBox design-system token.
const read = (name: string) => readFileSync(new URL(`./${name}`, import.meta.url), "utf8");
const stripComments = (css: string) => css.replace(/\/\*[\s\S]*?\*\//g, "");
const theme = stripComments(read("theme.css"));
const defined = new Set(
  ["tokens.css", "app-tokens.css", "theme.css"].flatMap((sheet) => [...stripComments(read(sheet)).matchAll(/(--[a-z0-9-]+)\s*:/g)].map(([, name]) => name!)),
);

/** The length of the balanced {...} block whose opening brace is at `open`. */
function expressionLength(css: string, open: number): number {
  let depth = 0;
  for (let i = open; i < css.length; i++) {
    if (css[i] === "{") depth++;
    else if (css[i] === "}" && --depth === 0) return i - open + 1;
  }
  return css.length - open;
}

const SRC = fileURLToPath(new URL("..", import.meta.url));
const UI = join(SRC, "components", "ui");
const appSources = (dir: string): string[] =>
  readdirSync(dir).flatMap((entry) => {
    const path = join(dir, entry);
    if (statSync(path).isDirectory()) return path === UI ? [] : appSources(path);
    return /\.tsx?$/.test(entry) && !/\.test\.tsx?$/.test(entry) ? [path] : [];
  });

describe("shadcn theme on the Catalyst design system", () => {
  it("loads every stylesheet through index.css, not from a screen", () => {
    const direct = appSources(SRC).filter((file) => /import\s+["'][^"']+\.css["']/.test(readFileSync(file, "utf8")));
    expect(direct.map((file) => relative(SRC, file)).sort()).toEqual(["main.tsx", "web/main.tsx"]);
  });

  it("gives every shadcn variable a design-system token, never a literal", () => {
    const declarations = [...theme.matchAll(/(--[a-z0-9-]+)\s*:\s*([^;{}]+);/g)].map(([, name, value]) => ({ name: name!, value: value!.trim() }));
    expect(declarations.length).toBeGreaterThan(20);
    const literal = declarations.filter((d) => !/^var\(--[a-z0-9-]+\)$/.test(d.value)).map((d) => `${d.name}: ${d.value}`);
    expect(literal).toEqual([]);
    const missing = declarations.map((d) => d.value.slice(4, -1)).filter((token) => !defined.has(token));
    expect(missing).toEqual([]);
  });

  it("reads only tokens that exist, in the element defaults too", () => {
    const referenced = [...new Set([...theme.matchAll(/var\((--[a-z0-9-]+)\)/g)].map(([, name]) => name!))];
    expect(referenced.length).toBeGreaterThan(40);
    expect(referenced.filter((name) => !defined.has(name))).toEqual([]);
  });

  it("registers shadcn colours inline, so the design system's own --color-* names never leak into utilities", () => {
    // tokens.css defines --color-accent, --color-primary, ... with other meanings; without `inline`,
    // bg-accent would read those instead of shadcn's --accent.
    expect(theme).toMatch(/@theme inline \{[^}]*--color-accent: var\(--accent\);/s);
    expect(theme).not.toMatch(/@theme \{/);
  });

  it("registers the Costs effort colours inline from the design system's brand, warning and quaternary tokens", () => {
    // A data visualisation: one colour per activity, never a verdict colour.
    const block = theme.slice(theme.indexOf("@theme inline {"), theme.indexOf("@theme inline {") + expressionLength(theme, theme.indexOf("@theme inline {") + "@theme inline ".length));
    for (const [activity, token] of [
      ["investigate", "--color-brand-300"],
      ["implement", "--color-brand-600"],
      ["test", "--color-brand-400"],
      ["document", "--color-brand-200"],
      ["review", "--color-brand-800"],
      ["rework", "--color-fg-warning-secondary"],
      ["unlabelled", "--color-fg-quaternary"],
    ]) expect(block).toContain(`--color-activity-${activity}: var(${token});`);
    expect(block).not.toMatch(/--color-activity-[a-z-]+: var\(--(?:color-)?verdict/);
  });

  it("gives every border the design system's border colour by default", () => {
    expect(theme).toMatch(/@layer base \{\s*\*,\s*::before,\s*::after,\s*::backdrop,\s*::file-selector-button \{\s*border-color: var\(--border\);/);
  });

  it("sets the window's body copy and headings from the design system's tokens", () => {
    const base = theme.slice(theme.indexOf("@layer base"));
    expect(base).toMatch(/body \{[^}]*background-color: var\(--background\);[^}]*color: var\(--foreground\);[^}]*font-family: var\(--font-body\);[^}]*font-size: var\(--font-size-text-sm\);/s);
    expect(base).toMatch(/h4 \{[^}]*font-family: var\(--font-display\);/s);
    // No paragraph margin: spacing between blocks belongs to the parent's gap.
    expect(base).not.toMatch(/(^|[\s,}])p\s*\{/);
  });

  it("makes hover and selected states visible on secondary surfaces", () => {
    expect(theme).toContain("--accent: var(--color-bg-secondary-hover);");
  });

  it("keeps the design system's radii: no shadcn radius formula", () => {
    expect(theme).not.toMatch(/--radius-[a-z0-9]+\s*:/);
  });

  it("follows the app's theme switch for dark mode", () => {
    expect(theme).toMatch(/@custom-variant dark \(&:where\(\[data-theme="dark"\], \[data-theme="dark"\] \*\)\);/);
  });

  it("maps Tailwind's text sizes onto the design system's type scale", () => {
    for (const [tw, ds] of [["xs", "text-xs"], ["sm", "text-sm"], ["base", "text-md"], ["lg", "text-lg"], ["xl", "text-xl"], ["2xl", "display-xs"], ["3xl", "display-sm"], ["4xl", "display-md"]]) {
      expect(theme).toContain(`--text-${tw}: var(--font-size-${ds});`);
      expect(theme).toContain(`--text-${tw}--line-height: var(--line-height-${ds});`);
    }
  });

  it("sets body copy in Inter and headings in IBM Plex Mono", () => {
    expect(theme).toContain("--font-sans: var(--font-body);");
    expect(theme).toContain("--font-heading: var(--font-display);");
  });

  it("dims the page behind every overlay with the app's scrim token, not stock's raw black", () => {
    // Stock dialog, sheet and alert-dialog overlays carry bg-black/50, a palette colour app code may not use.
    // One unlayered rule (it beats the utilities layer) gives them the scrim; stock stays untouched.
    expect(theme).toMatch(/\[data-slot="dialog-overlay"\],\s*\[data-slot="sheet-overlay"\],\s*\[data-slot="alert-dialog-overlay"\]\s*\{\s*background-color: var\(--scrim\);\s*\}/);
    // Unlayered: outside every @layer block, so the stock utility cannot outrank it.
    const at = theme.indexOf('[data-slot="dialog-overlay"]');
    const layers = [...theme.matchAll(/@layer [a-z]+ \{/g)].map((m) => [m.index, m.index + expressionLength(theme, m.index + m[0].length - 1)] as const);
    expect(layers.some(([start, end]) => at > start && at < end)).toBe(false);
    // The drawer's own backdrop reads the same token through a utility.
    expect(theme).toContain("--color-scrim: var(--scrim);");
  });

  it("keeps the scrim the design system designed: the overlay tint in light, black in dark", () => {
    const tokens = stripComments(read("app-tokens.css"));
    const block = (selector: RegExp) => tokens.slice(tokens.search(selector), tokens.indexOf("}", tokens.search(selector)));
    expect(block(/:root \{/)).toContain("--scrim: color-mix(in srgb, var(--color-bg-overlay) 45%, transparent);");
    expect(block(/:root\[data-theme="dark"\] \{/)).toContain("--scrim: color-mix(in srgb, var(--color-black) 60%, transparent);");
  });

  it("focuses every control with the design system's focus ring", () => {
    expect(theme).toMatch(/:focus-visible\s*\{[^}]*box-shadow:\s*var\(--shadow-focus-ring\)/);
  });
});

describe("design-system focus ring covers every shadcn control", () => {
  // Containers whose ring classes belong to a nested control (the close button), not to themselves.
  const CONTAINERS = new Set(["dialog-content", "sheet-content"]);
  const ring = /focus(?:-visible)?:ring/;
  const focusSlots = new Set([...theme.matchAll(/\[data-slot="([a-z-]+)"\]/g)].map(([, slot]) => slot!));

  it("lists every slot whose element carries a focus ring utility", () => {
    const ringed = readdirSync(UI).flatMap((file) => {
      const source = readFileSync(join(UI, file), "utf8");
      const variants = [...source.matchAll(/const (\w+Variants)\s*=\s*cva\(\s*("[^"]*"|`[^`]*`)/g)].filter(([, , base]) => ring.test(base!)).map(([, name]) => name!);
      return [...source.matchAll(/data-slot="([a-z-]+)"/g)].flatMap((match) => {
        const start = source.lastIndexOf("<", match.index);
        const ends = [source.indexOf("/>", match.index), source.indexOf("\n    >", match.index)].filter((i) => i !== -1);
        const element = source.slice(start, ends.length ? Math.min(...ends) : match.index + 400);
        const styled = ring.test(element) || variants.some((name) => element.includes(`${name}(`)) || /\b(button|toggle)Variants\(/.test(element);
        return styled && !CONTAINERS.has(match[1]!) ? [match[1]!] : [];
      });
    });
    expect([...new Set(ringed)].filter((slot) => !focusSlots.has(slot)).sort()).toEqual([]);
  });
});

describe("Error text", () => {
  const vars = (css: string) => Object.fromEntries([...css.matchAll(/(--[a-z0-9-]+)\s*:\s*([^;]+);/g)].map(([, name, value]) => [name!, value!.trim()]));
  const themes = (sheet: string): [Record<string, string>, Record<string, string>] => {
    const css = stripComments(read(sheet));
    const dark = css.search(/^[^{}]*dark[^{}]*\{/m);
    return [vars(css.slice(0, dark)), vars(css.slice(dark, dark + css.slice(dark).search(/^\}/m)))];
  };
  const [tokens, app] = [themes("tokens.css"), themes("app-tokens.css")];
  const shared = { ...vars(theme), ...tokens[0], ...app[0] };
  const palettes = { light: shared, dark: { ...shared, ...tokens[1], ...app[1] } };
  const luminance = (palette: Record<string, string>, name: string): number => {
    let value = `var(${name})`;
    while (value.startsWith("var(")) value = palette[value.slice(4, -1)] ?? "";
    expect(value, name).toMatch(/^#[0-9a-f]{6}$/i);
    const [r, g, b] = [1, 3, 5].map((i) => {
      const c = parseInt(value.slice(i, i + 2), 16) / 255;
      return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
    });
    return 0.2126 * r! + 0.7152 * g! + 0.0722 * b!;
  };

  it.each([
    ["--color-tint-error-foreground", "--card"],
    ["--color-tint-error-foreground", "--popover"],
    ["--color-tint-error-foreground", "--background"],
    ["--color-badge-error-fg", "--color-tint-error"],
    ["--color-badge-error-fg", "--accent"],
  ])("%s on %s has at least 4.5:1 contrast in light and dark", (text, background) => {
    expect(luminance(palettes.dark, background)).toBeLessThan(0.1);
    for (const [name, palette] of Object.entries(palettes)) {
      const [low, high] = [luminance(palette, text), luminance(palette, background)].sort((a, b) => a - b);
      expect((high! + 0.05) / (low! + 0.05), name).toBeGreaterThanOrEqual(4.5);
    }
  });

  it("never takes the solid button's background colour, nor the plain error colour on the error tint", () => {
    const files = [...appSources(SRC), ...readdirSync(UI).map((file) => join(UI, file))];
    const text = files.map((path) => [relative(SRC, path), readFileSync(path, "utf8")] as const);
    expect(text.filter(([, source]) => /\btext-destructive(?!-foreground)/.test(source)).map(([file]) => file)).toEqual([]);
    expect(text.filter(([, source]) => /\bbg-tint-error [^"]*(?<!:)\btext-tint-error-foreground/.test(source)).map(([file]) => file)).toEqual([]);
  });
});

describe("The sidebar's current place", () => {
  it("labels it in brand-800 in light mode, where brand-700 on the tint falls short of 4.5:1, and keeps the soft foreground in dark mode", () => {
    const appTokens = stripComments(read("app-tokens.css"));
    const values = [...appTokens.matchAll(/--nav-current-fg:\s*([^;]+);/g)].map(([, v]) => v!.trim());
    expect(values).toEqual(["var(--color-brand-800)", "var(--brand-soft-fg)"]);
    expect(theme).toContain("--color-nav-current-fg: var(--nav-current-fg);");
  });
});
