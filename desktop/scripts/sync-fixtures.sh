#!/usr/bin/env bash
# Copies the CLI's JSON goldens into the app's test fixtures, so the bridge
# tests parse exactly the bytes the Go tests pin. Run from anywhere.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
src="$here/../../cmd/openbox/testdata"
dest="$here/../src/cli/__fixtures__"

[ -d "$src" ] || { echo "sync-fixtures: $src not found" >&2; exit 1; }
mkdir -p "$dest"
find "$dest" -name '*.json.golden' -delete

count=0
while IFS= read -r -d '' f; do
  rel="${f#"$src"/}"
  # testdata/today/busy.json.golden -> today__busy.json.golden
  cp "$f" "$dest/${rel//\//__}"
  count=$((count + 1))
done < <(find "$src" -name '*.json.golden' -print0)

[ "$count" -gt 0 ] || { echo "sync-fixtures: no *.json.golden under $src" >&2; exit 1; }
echo "sync-fixtures: copied $count golden(s)"
