#!/usr/bin/env bash
# Proves src/components/ui and src/hooks are stock shadcn: reinstalls every component present into a
# clean copy of the project with the pinned CLI and diffs the result. Any difference is a hand edit,
# or upstream changed: the registry is live, so the date line records when the comparison was made.
#
# One normalisation: a leading "use client" line is ignored on both sides. The CLI's rsc transform
# (packages/registry/src/transformers/transform-rsc.ts upstream) tests a shared /g regex, so it strips
# the directive from only every other file, depending on install order. It is a no-op in a Vite app.
set -uo pipefail
cd "$(dirname "$0")/.."
CLI="shadcn@4.23.0"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
cp package.json package-lock.json tsconfig.json components.json vite.config.ts "$work/"
mkdir -p "$work/src/styles" && cp src/styles/*.css "$work/src/styles/"
components=$(ls src/components/ui | sed 's/\.tsx$//')
if ! (cd "$work" && npx -y "$CLI" add $components --yes --overwrite >"$work/cli.log" 2>&1); then
  cat "$work/cli.log" >&2
  echo "shadcn CLI failed" >&2
  exit 2
fi
echo "checked $(echo "$components" | wc -w | tr -d ' ') components against $CLI on $(date -u +%Y-%m-%dT%H:%MZ)"

normalise() { # copy a tree with any leading "use client" line (and the blank line after it) removed
  mkdir -p "$2"
  for f in "$1"/*; do
    awk 'NR==1 && /^"use client"$/ {skip=1; next} skip==1 && NR==2 && /^$/ {next} {print}' "$f" >"$2/$(basename "$f")"
  done
}
status=0
for dir in src/components/ui src/hooks; do
  normalise "$dir" "$work/ours/$dir"
  normalise "$work/$dir" "$work/stock/$dir"
  diff -r "$work/ours/$dir" "$work/stock/$dir" || status=1
done
[ $status -eq 0 ] && echo "stock: no differences"
exit $status
