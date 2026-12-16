import { existsSync, readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

// Guards for the design system's shape after the move to shadcn: controls come only from
// src/components/ui (stock shadcn), colour comes only from tokens, verdict colour only from the kit's
// Verdict, and nothing references the deleted pre-shadcn stylesheets. Each guard reads source text;
// shadcn-theme.test.ts covers how theme.css maps shadcn's variables onto the tokens.

const SRC = fileURLToPath(new URL("..", import.meta.url));
const UI = join(SRC, "components", "ui");
const read = (name: string) => readFileSync(new URL(`./${name}`, import.meta.url), "utf8");
const stripComments = (css: string) => css.replace(/\/\*[\s\S]*?\*\//g, "");

type Source = { file: string; text: string };

/** App source files: everything under src except stock shadcn (src/components/ui) and tests. */
function appFiles(dir: string, pattern: RegExp): string[] {
  return readdirSync(dir).flatMap((entry) => {
    const path = join(dir, entry);
    if (statSync(path).isDirectory()) return path === UI ? [] : appFiles(path, pattern);
    return pattern.test(entry) && !/\.test\.tsx?$/.test(entry) ? [path] : [];
  });
}
const sources = (pattern: RegExp): Source[] => appFiles(SRC, pattern).map((file) => ({ file: relative(SRC, file), text: readFileSync(file, "utf8") }));
const TSX = sources(/\.tsx$/);
const CODE = sources(/\.tsx?$/);
const hits = (files: Source[], pattern: RegExp) => files.flatMap(({ file, text }) => [...text.matchAll(pattern)].map(([hit]) => `${file}: ${hit}`));

/** Native elements the design system gets from shadcn instead. */
const NATIVE_CONTROL = /<(?:button|input|select|textarea|table|details|dialog)\b/g;
/** A colour literal: hex, or a CSS colour function. */
const RAW_COLOUR = /#[0-9a-f]{3,8}\b|\b(?:rgba?|hsla?|hwb|oklch|oklab|lab|lch|color-mix)\(/gi;
/** A Tailwind arbitrary value carrying a colour or a length (bg-[#fff], text-[13px], p-[7px], rounded-[6px]). */
const ARBITRARY_VALUE = /\b[a-z-]+-\[(?:#|rgb|hsl|oklch|color-mix|-?\d*\.?\d+(?:px|rem|em))[^\]]*\]/g;
/** Tailwind's own palette instead of a semantic token (bg-red-500, text-white, border-brand-600). */
const RAW_PALETTE =
  /\b(?:bg|text|border|ring|fill|stroke|outline|decoration|from|via|to|divide|placeholder|caret|accent|shadow)-(?:slate|gray|zinc|neutral|stone|red|orange|amber|yellow|lime|green|emerald|teal|cyan|sky|blue|indigo|violet|purple|fuchsia|pink|rose|brand|white|black)(?:-\d{2,3})?\b/g;
/** A utility carrying a verdict colour. */
const VERDICT_UTILITY = /\b[a-z]+-verdict-[a-z-]+/g;

/**
 * Class names the deleted pre-shadcn sheets (base, components, layout, screens, finops) styled. A
 * class from this list in app code would be unstyled now, so it is a leftover. `grow` is left out:
 * it is also Tailwind's flex-grow utility.
 */
const LEGACY_CLASSES = new Set([
  "actions", "activity-action", "activity-actions", "activity-content", "activity-counts", "activity-decision",
  "activity-detail", "activity-detail-intro", "activity-disclosure-note", "activity-event", "activity-event-copy",
  "activity-field", "activity-filters", "activity-group", "activity-heading", "activity-kind", "activity-list",
  "activity-main", "activity-meta", "activity-metrics", "activity-panel", "activity-panel-head", "activity-preview",
  "activity-result", "activity-row", "activity-states", "activity-summary", "activity-tab-panel", "activity-toolbar",
  "activity-total", "add-row", "admin", "after-icon", "app", "app-icon", "b-brand", "b-err", "b-ok", "b-warn",
  "badge", "banner", "banners", "banners-install", "brand", "btn", "bye", "callout", "callout-icon", "card",
  "card-body", "card-h", "card-toggle", "check-row", "checks", "choice", "choices", "click", "code",
  "commit-stamping", "commit-stamping-actions", "commit-stamping-path", "compact", "content", "d", "danger",
  "danger-secondary", "db", "detail", "df", "dh", "diff", "dim", "done", "drawer", "drawer-title", "dropping",
  "embedded-actions", "empty", "empty-body", "empty-title", "end", "err", "error", "error-note", "extab", "fail",
  "feedback-bar", "feedback-compose", "feedback-images", "fi", "fi-danger", "fi-ok", "field", "filter-block",
  "filter-label", "filter-scope", "filters", "finding-command", "finding-feedback", "finding-technical-details",
  "finops-collection", "finops-content", "finops-filters", "finops-form", "finops-grid", "finops-scroll",
  "finops-table", "finops-token-detail", "finops-total", "flat", "foot", "foot-version", "gap-b", "goal-text",
  "has-detail", "hd", "hico", "hint", "how", "hrow", "indeterminate", "info", "input", "instruction", "key", "kv",
  "lead", "lg", "link", "logo", "logo-svg", "main", "mark", "meta", "metric", "metrics", "modal", "mono", "muted",
  "nav", "nav-label", "nav-settings", "nm", "noisy", "note", "nowrap", "num", "off", "ok", "on", "onb", "onb-logo",
  "onb-main", "onb-top", "overview-grid", "overview-outcomes", "overview-preview-row", "overview-session-totals",
  "pager", "pager-gap", "pager-info", "pager-num", "pager-pages", "panel-error", "panel-scope", "panel-status",
  "passing-details", "passing-group", "passing-summary", "ph", "pills", "preset", "primary", "problems",
  "raw-evidence-list", "reflow", "review-panel", "review-rule-title", "review-scope-bar", "reviewed", "right", "row",
  "rrow", "rule-technical-details", "run", "savebar", "scan-actions", "scan-content", "scan-copy", "scan-evidence",
  "scan-evidence-details", "scan-finding-actions", "scan-finding-group", "scan-finding-heading", "scan-finding-why",
  "scan-location-head", "scan-locations", "scan-next-steps", "scan-progress-icon", "scan-progress-step",
  "scan-progress-steps", "scan-review-note", "scan-selector", "scan-source-path", "scrim", "secondary", "seg",
  "seg-count", "selected", "self-hosted", "session-header", "session-heading", "session-identity", "session-meta",
  "session-timeline", "session-title", "session-work-heading", "session-work-list", "set", "settings-content",
  "settings-disclosure", "si", "side", "side-actions", "skip", "sm", "small", "snip", "spin", "sr", "stepl", "steps",
  "sub", "t", "tab", "tabs", "tall", "technical-details", "technical-kv", "technical-list", "technical-wrap",
  "tertiary", "theme-toggle", "timeline-count", "timeline-coverage", "timeline-detail", "timeline-detail-heading",
  "timeline-filters", "timeline-group", "timeline-pages", "timeline-panels", "timeline-search", "timeline-toolbar",
  "tlogo", "tlogo-claude-code", "tlogo-codex", "tlogo-muse", "tog", "tool", "tool-group-title", "tool-h",
  "tool-line", "tool-repair", "toolbar", "top", "upd", "upd-actions", "upd-bar", "upd-size", "user", "v", "v-ALLOW",
  "v-BLOCK", "v-CONSTRAIN", "v-HALT", "v-REQUIRE_APPROVAL", "v-WATCH", "w-act", "w-method", "w-src", "w-time",
  "w-verdict", "wait", "waiting", "warn", "wide", "wrap", "x",
]);

/** The balanced expression starting at `start` ({...} or (...)), or a quoted string. */
function expressionAt(source: string, start: number): string {
  const open = source[start];
  if (open === '"' || open === "'" || open === "`") return source.slice(start, source.indexOf(open, start + 1) + 1);
  if (open !== "{" && open !== "(") return "";
  const close = open === "{" ? "}" : ")";
  let depth = 0;
  for (let i = start; i < source.length; i++) {
    if (source[i] === open) depth++;
    else if (source[i] === close && --depth === 0) return source.slice(start, i + 1);
  }
  return source.slice(start);
}

/** Every string literal in an expression, leaving out the operands of a comparison (`variant === "link"`).
 *  A template literal gives its text and, separately, the literals inside its ${...} parts. */
function literals(expression: string): string[] {
  const kept = expression.replace(/[!=]==?\s*(["'`])(?:(?!\1)[\s\S])*\1/g, " ");
  return [...kept.matchAll(/(["'`])((?:(?!\1)[\s\S])*)\1/g)].flatMap(([, quote, body]) => {
    if (quote !== "`") return [body!];
    const parts = [...body!.matchAll(/\$\{([^}]*)\}/g)].flatMap(([, inner]) => literals(inner!));
    return [body!.replace(/\$\{[^}]*\}/g, " "), ...parts];
  });
}

/** A string that reads as a class list: no sentence punctuation and no capitals. */
const CLASS_LIST = /^[\s\w@:!\-[\]()/.&>*=%#,'"~+]*$/;

/**
 * Every class token app code gives an element: className values, cn()/cx()/cva() arguments,
 * classList calls, and SCREAMING_CASE string constants that hold a class list.
 */
function classTokens(source: string): string[] {
  const expressions: string[] = [];
  for (const m of source.matchAll(/className=/g)) expressions.push(expressionAt(source, m.index + m[0].length));
  for (const m of source.matchAll(/\b(?:cn|cx|cva)\(|classList\.\w+\(/g)) expressions.push(expressionAt(source, m.index + m[0].length - 1));
  for (const m of source.matchAll(/\bconst [A-Z][A-Z0-9_]*\s*=\s*/g)) {
    const value = expressionAt(source, m.index + m[0].length);
    if (/^["'`]/.test(value)) expressions.push(value);
  }
  return expressions
    .flatMap(literals)
    .filter((text) => CLASS_LIST.test(text) && text === text.toLowerCase())
    .flatMap((text) => text.split(/\s+/).filter(Boolean));
}

describe("design system conformance: controls come from shadcn", () => {
  it("D1: no native button, input, select, textarea, table, details or dialog outside src/components/ui", () => {
    expect(TSX.length).toBeGreaterThan(50);
    expect(hits(TSX, NATIVE_CONTROL)).toEqual([]);
  });

  it("draws icons only through ui/icons.tsx, the one app file that imports lucide", () => {
    const importers = CODE.filter(({ text }) => /from\s+["']lucide-react["']/.test(text)).map(({ file }) => file);
    expect(importers).toEqual([join("ui", "icons.tsx")]);
  });
});

describe("design system conformance: colour and measure come from tokens", () => {
  it("uses no raw colour literal in app markup", () => {
    expect(hits(TSX, RAW_COLOUR)).toEqual([]);
  });

  it("uses no arbitrary colour, size, radius or spacing values", () => {
    expect(hits(CODE, ARBITRARY_VALUE)).toEqual([]);
  });

  it("uses no raw palette colours: colour comes from semantic tokens", () => {
    expect(hits(CODE, RAW_PALETTE)).toEqual([]);
  });

  it("keeps theme.css free of colour literals: every colour there is a token", () => {
    const theme = stripComments(read("theme.css"));
    expect([...theme.matchAll(RAW_COLOUR)].map(([hit]) => hit)).toEqual([]);
  });

  it("keeps verdict colour on the kit's Verdict chip, the one place the five verdict colours are used", () => {
    const outside = CODE.flatMap(({ file, text }) => {
      const found = [...text.matchAll(VERDICT_UTILITY)];
      if (file !== join("ui", "parts.tsx")) return found.map(([hit]) => `${file}: ${hit}`);
      // Inside the kit, only Verdict's colour map may name them.
      const start = text.indexOf("const VERDICT_COLOUR");
      const end = start === -1 ? -1 : text.indexOf("};", start);
      return found.filter((m) => m.index < start || m.index > end).map(([hit]) => `${file}: ${hit}`);
    });
    expect(outside).toEqual([]);
  });
});

describe("design system conformance: nothing is left of the pre-shadcn stylesheets", () => {
  it("reads class tokens the way the guard needs", () => {
    const sample = [
      `<p className="note x" /><b className={cn("row", ok && "mono", v === "link" && "y")} />`,
      "<i className={`tlogo ${x ? \"a\" : \"b\"} sm`} />",
      `const ITEM_ROW = "flex card-body";`,
      `const MESSAGE = "The app could not load this.";`,
      `el.classList.add("scrim");`,
    ].join("\n");
    expect([...new Set(classTokens(sample))].sort()).toEqual(["a", "b", "card-body", "flex", "mono", "note", "row", "scrim", "sm", "tlogo", "x", "y"]);
  });

  it("uses no class name the deleted sheets styled, anywhere in app code", () => {
    const leftovers = CODE.flatMap(({ file, text }) => classTokens(text).filter((c) => LEGACY_CLASSES.has(c)).map((c) => `${file}: ${c}`));
    expect(leftovers).toEqual([]);
  });

  it("has deleted the sheets themselves", () => {
    const left = ["styles/base.css", "styles/components.css", "styles/layout.css", "styles/screens.css", "screens/finops.css"].filter((sheet) => existsSync(join(SRC, sheet)));
    expect(left).toEqual([]);
  });

  it("loads exactly Tailwind, its animations, the design system's tokens, the app's tokens, the theme and the tour, in that order", () => {
    const index = stripComments(read("index.css"));
    expect(index).toMatch(/@layer theme, base, components, utilities;/);
    expect(index).not.toMatch(/legacy/);
    expect([...index.matchAll(/@import\s+"([^"]+)"[^;]*;/g)].map(([, file]) => file)).toEqual(["tailwindcss", "tw-animate-css", "./tokens.css", "./app-tokens.css", "./theme.css", "./tour.css"]);
  });

  it("keeps tour.css to tokens, with driver.js's sheet under the utilities so buttonVariants wins", () => {
    const tour = stripComments(read("tour.css"));
    expect([...tour.matchAll(RAW_COLOUR)].map(([hit]) => hit)).toEqual([]);
    expect(tour).toMatch(/@import\s+"driver\.js\/dist\/driver\.css"\s+layer\(components\);/);
  });

  it("keeps app-tokens.css to token values: custom properties on :root and the dark theme, nothing else", () => {
    const tokens = stripComments(read("app-tokens.css"));
    const selectors = [...tokens.matchAll(/([^{}]+)\{/g)].map(([, selector]) => selector!.trim());
    expect(selectors.filter((s) => !/^(?::root(?:\[data-theme="dark"\])?|@media \([a-z-]+: \d+px\))$/.test(s))).toEqual([]);
    const properties = [...tokens.matchAll(/([\w-]+)\s*:\s*[^;{}]+;/g)].map(([, prop]) => prop!);
    expect(properties.length).toBeGreaterThan(20);
    expect(properties.filter((prop) => !prop.startsWith("--"))).toEqual([]);
    // The page gutter: the page inset, widened so content never passes the design system's container width.
    expect(tokens).toMatch(/--page-max:\s*var\(--container-max-width\)/);
    expect(tokens).toMatch(/--page-gutter:\s*max\(var\(--page-inset\),\s*calc\(\(100% - var\(--page-max\)\) \/ 2\)\)/);
  });
});
