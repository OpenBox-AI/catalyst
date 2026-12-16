/**
 * Dev-only word meter for the web page's real-data replay (`npm run web`, `/?data=snapshot&meter=1`). Counts the visible words
 * in the app window, split into the app's own words and the developer's data (text inside an element
 * marked data-user-content), and reports banned internal terms, page subtitles and card subtitles that
 * restate their card's title. scripts/copy-sweep.mjs reads the JSON it writes into #meter-result.
 */

export const BANNED =
  /_[a-z]+_|\b[0-9a-f]{12,}\b|corpus|Inference providers|Applies to the next agent action|aren't visible to the app|\d{2}:\d{2}:\d{2}\.\d{3,}|openbox [a-z-]+ --/;

export type MeterResult = {
  appWords: number;
  dataWords: number;
  banned: string[];
  pageSubtitles: string[];
  restatingCardSubtitles: string[];
};

const words = (text: string) => text.split(/\s+/).filter((w) => /[\p{L}\p{N}]/u.test(w));

function shown(el: Element): boolean {
  if (el.closest(".sr-only, [aria-hidden='true'], #meter-result")) return false;
  return (el as HTMLElement).checkVisibility?.({ checkOpacity: true, checkVisibilityCSS: true }) ?? true;
}

export function measure(root: Element = document.body): MeterResult {
  let appWords = 0;
  let dataWords = 0;
  const banned = new Set<string>();
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  for (let node = walker.nextNode(); node; node = walker.nextNode()) {
    const parent = node.parentElement;
    const text = node.textContent ?? "";
    if (!parent || !text.trim() || !shown(parent) || parent.closest("script, style")) continue;
    const count = words(text).length;
    if (parent.closest("[data-user-content]")) {
      dataWords += count;
      continue;
    }
    appWords += count;
    const hit = text.match(BANNED);
    if (hit) banned.add(`${hit[0]} … ${text.trim().slice(0, 80)}`);
  }
  const visibleText = (sel: string) => [...root.querySelectorAll(sel)].filter(shown).map((el) => el.textContent?.trim() ?? "").filter(Boolean);
  const pageSubtitles = visibleText("[data-slot='toolbar'] p:not([data-slot='toolbar-subtitle'])");
  const restatingCardSubtitles: string[] = [];
  for (const card of root.querySelectorAll("[data-slot='card']")) {
    const title = card.querySelector("[data-slot='card-title']")?.textContent ?? "";
    const titleWords = new Set(words(title.toLowerCase()));
    for (const sub of card.querySelectorAll("[data-slot='card-description']")) {
      if (!shown(sub) || sub.closest("[data-slot='card']") !== card) continue;
      const subWords = words((sub.textContent ?? "").toLowerCase());
      if (subWords.length && subWords.filter((w) => titleWords.has(w)).length / subWords.length >= 0.5) {
        restatingCardSubtitles.push(sub.textContent?.trim() ?? "");
      }
    }
  }
  return { appWords, dataWords, banned: [...banned], pageSubtitles, restatingCardSubtitles };
}
