#!/usr/bin/env node
// `npm run web:build`: builds the web page in simulated mode and inlines it into one self-contained
// file, dist-web/openbox-web.html, that opens from disk (file://) with no network. Same approach as
// the product tour's and the timeline preview's assemble.mjs: the script and stylesheet are inlined,
// and the build has already turned fonts and images into data URLs.
import { execFileSync } from "node:child_process";
import { mkdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";

const desktop = join(dirname(fileURLToPath(import.meta.url)), "..");
const pages = join(desktop, "dist-web", "pages");
const out = join(desktop, "dist-web", "openbox-web.html");

execFileSync("npx", ["vite", "build", "--config", "vite.web.config.ts", "--mode", "offline"], { cwd: desktop, stdio: "inherit" });

const read = (ref) => readFileSync(join(pages, ref), "utf8");
let html = read("web.html");
// Replacer functions, not strings: minified code contains `$'` and friends, which a replacement
// string would expand.
html = html.replace(/<script type="module" crossorigin src="([^"]+)"><\/script>/g, (_, src) => `<script type="module">${read(src).replaceAll("</script", "<\\/script")}</script>`);
html = html.replace(/<link rel="stylesheet" crossorigin href="([^"]+)">/g, (_, href) => `<style>${read(href).replaceAll("</style", "<\\/style")}</style>`);
if (/(src|href)="\.\/assets\//.test(html)) throw new Error("an asset was left un-inlined");
if (/(src|href)="https?:/.test(html)) throw new Error("the page references the network");
mkdirSync(dirname(out), { recursive: true });
writeFileSync(out, html);
rmSync(pages, { recursive: true, force: true });
console.log(`${out}: ${(Buffer.byteLength(html) / 1024 / 1024).toFixed(2)} MB`);
