#!/usr/bin/env bash
# Print one digest per staged executable, CPU first, for linking into the CLI.
set -euo pipefail

goos="${1:?missing target OS}"
goarch="${2:?missing target architecture}"
jev_resources="${3:?missing resource directory}"
source "$(dirname "$0")/jev-target.sh"
resolve_jev_target "$goos/$goarch"
ext=""
[ "$goos" != windows ] || ext=".exe"
mkdir -p "$jev_resources"
large="Jev-Style-2B-Decision-v4.2-Q4_K_M.gguf"
rm -f "$jev_resources/$large" "$jev_resources/Jev-Style-0.8B-v3-Q4_K_M.gguf"
stage_scorer() {
  local scorer="$OPENBOX_JEV_BUNDLE_DIR/$1$ext" scorer_hash
  [ -f "$scorer" ] && [ ! -L "$scorer" ] || { echo "sidecar: missing or invalid $1" >&2; exit 1; }
  case "$goos/$goarch" in
    darwin/arm64) lipo "$scorer" -verify_arch arm64 ;;
    darwin/amd64) lipo "$scorer" -verify_arch x86_64 ;;
    windows/arm64) grep -Eiq '^PE32\+ executable .* (Aarch64|ARM64)' <<<"$(file -b "$scorer")" ;;
    windows/amd64) grep -Eiq '^PE32\+ executable .* x86-64' <<<"$(file -b "$scorer")" ;;
    linux/arm64) grep -Eiq '^ELF 64-bit .*executable, .*aarch64' <<<"$(file -b "$scorer")" ;;
    linux/amd64) grep -Eiq '^ELF 64-bit .*executable, .*x86-64' <<<"$(file -b "$scorer")" ;;
  esac || { echo "sidecar: Jev scorer does not match $goos/$goarch" >&2; exit 1; }
  cp -p "$scorer" "$jev_resources/"
  scorer="$jev_resources/$1$ext"
  # Hash standard input: sha256sum escapes a path that holds a backslash.
  if command -v sha256sum >/dev/null; then
    scorer_hash="$(sha256sum < "$scorer" | cut -d' ' -f1)"
  else
    scorer_hash="$(shasum -a 256 < "$scorer" | cut -d' ' -f1)"
  fi
  echo "$scorer_hash"
}

# Clear stale siblings before copying. Windows Bash also resolves extensionless
# paths to .exe, so removing the other name afterwards deletes the copy.
rm -f "$jev_resources"/openbox-jev{,-gpu}{,.exe}
shopt -s nullglob dotglob
remaining=("$jev_resources"/*)
[ "${#remaining[@]}" -eq 0 ] || { echo "sidecar: unexpected Jev resources" >&2; exit 1; }
if [ "$goos" != linux ] || [ -n "${OPENBOX_JEV_BUNDLE_DIR:-}" ]; then
  : "${OPENBOX_JEV_BUNDLE_DIR:?Set the Jev bundle directory or run sidecar.sh to build it}"
  stage_scorer openbox-jev
  if [ "$OPENBOX_JEV_GPU" = 1 ]; then
    stage_scorer openbox-jev-gpu
  fi
fi
