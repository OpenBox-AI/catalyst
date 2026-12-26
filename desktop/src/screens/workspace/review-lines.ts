export interface ReviewLine {
  side: "before" | "after" | "context";
  line: number;
  text: string;
  gap?: boolean;
}

// Split without dropping a final newline or treating an empty file as one line.
// Shrink the matrix to the changed middle and cap the longest-common-subsequence
// calculation. A larger middle is shown as one replacement, with no hidden edits.
export function reviewLines(before: string, after: string) {
  const split = (value: string) => value.match(/[^\n]*\n|[^\n]+$/g) ?? [];
  const a = split(before);
  const b = split(after);
  let start = 0;
  while (start < a.length && a[start] === b[start]) start++;
  let endA = a.length;
  let endB = b.length;
  while (endA > start && endB > start && a[endA - 1] === b[endB - 1]) { endA--; endB--; }
  const width = endB - start + 1;
  const size = (endA - start + 1) * width;
  const coarse = size > 262144;
  const matrix = new Uint32Array(coarse ? 0 : size);
  const at = (i: number, j: number) => (i - start) * width + j - start;
  if (!coarse) {
    for (let i = endA - 1; i >= start; --i) {
      for (let j = endB - 1; j >= start; --j) {
        matrix[at(i, j)] = a[i] === b[j] ? 1 + matrix[at(i + 1, j + 1)]! :
          Math.max(matrix[at(i + 1, j)]!, matrix[at(i, j + 1)]!);
      }
    }
  }
  const all: ReviewLine[] = [];
  let i = start, j = start;
  for (let k = Math.max(0, start - 2); k < start; k++) all.push({ side: "context", line: k + 1, text: b[k]! });
  while (i < endA || j < endB) {
    if (!coarse && i < endA && j < endB && a[i] === b[j]) {
      all.push({ side: "context", line: j + 1, text: b[j++]! });
      i++;
    } else if (i < endA && (coarse || j === endB || matrix[at(i + 1, j)]! >= matrix[at(i, j + 1)]!)) {
      all.push({ side: "before", line: i + 1, text: a[i++]! });
    } else {
      all.push({ side: "after", line: j + 1, text: b[j++]! });
    }
  }
  for (let k = j; k < Math.min(j + 2, b.length); k++) all.push({ side: "context", line: k + 1, text: b[k]! });
  const rows: ReviewLine[] = [];
  let gap = start > 2;
  for (let k = 0; k < all.length; k++) {
    if (all.slice(Math.max(0, k - 2), k + 3).some(r => r.side !== "context")) {
      rows.push({ ...all[k]!, gap });
      gap = false;
    } else gap = true;
  }
  return { rows, coarse };
}
