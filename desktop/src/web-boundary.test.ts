// The desktop app's code reaches `src/web/` (the browser build: fixtures, the simulated CLI, its storage
// shim) in exactly one place: Shell's lazy import of the tours' example data, which the app's bundle
// carries as its own chunk. A static import would put the simulation in every launch's main bundle; and
// the example chunk must never pull in the web build's page modules, one of which replaces
// `window.localStorage` the moment it is imported.
import { existsSync, readFileSync, readdirSync, statSync } from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { describe, expect, it } from "vitest";

const SRC = __dirname;
const WEB = join(SRC, "web");

/** Every app source file: not the web build's, not a test. */
function appFiles(dir = SRC): string[] {
  return readdirSync(dir).flatMap((name) => {
    const path = join(dir, name);
    if (statSync(path).isDirectory()) return path === WEB || name === "__fixtures__" || name === "testdata" ? [] : appFiles(path);
    return /\.tsx?$/.test(name) && !/\.test\.tsx?$/.test(name) && !name.endsWith(".d.ts") ? [path] : [];
  });
}

interface Reference {
  specifier: string;
  kind: "static" | "type" | "dynamic";
}

/** The modules a file names: `import`/`export … from` (type-only ones apart) and `import(…)`. */
function references(source: string): Reference[] {
  const found: Reference[] = [];
  for (const match of source.matchAll(/^\s*(import|export)\s+(type\s+)?[^;'"]*?from\s*["']([^"']+)["']/gm)) {
    found.push({ specifier: match[3]!, kind: match[2] ? "type" : "static" });
  }
  for (const match of source.matchAll(/^\s*import\s*["']([^"']+)["']/gm)) found.push({ specifier: match[1]!, kind: "static" });
  for (const match of source.matchAll(/\bimport\(\s*["']([^"']+)["']\s*\)/g)) found.push({ specifier: match[1]!, kind: "dynamic" });
  return found;
}

/** The source file a specifier names, or null for a package, an asset or a JSON file. */
function resolveFrom(file: string, specifier: string): string | null {
  const bare = specifier.replace(/\?.*$/, "");
  const base = bare.startsWith("@/") ? join(SRC, bare.slice(2)) : bare.startsWith(".") ? resolve(dirname(file), bare) : null;
  if (base === null) return null;
  for (const candidate of [base, `${base}.ts`, `${base}.tsx`, join(base, "index.ts"), join(base, "index.tsx")]) {
    if (/\.tsx?$/.test(candidate) && existsSync(candidate) && statSync(candidate).isFile()) return candidate;
  }
  return null;
}

const inWeb = (path: string) => path.startsWith(`${WEB}/`);

describe("the desktop app's boundary with the web build", () => {
  it("never reaches src/web: the simulated Mac and the web page are the web build's alone", () => {
    const crossings = appFiles().flatMap((file) =>
      references(readFileSync(file, "utf8"))
        .map((ref) => ({ ...ref, target: resolveFrom(file, ref.specifier) }))
        .filter((ref) => ref.target !== null && inWeb(ref.target))
        .map((ref) => `${relative(SRC, file)} ${ref.kind} ${relative(SRC, ref.target!)}`),
    );
    expect(crossings).toEqual([]);
  });
});
