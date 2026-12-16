#!/usr/bin/env bash
# Print the packaged scorer digest for linking into the CLI.
set -euo pipefail

goos="${1:?missing target OS}"
goarch="${2:?missing target architecture}"
jev_resources="${3:?missing resource directory}"
ext=""
[ "$goos" != windows ] || ext=".exe"
mkdir -p "$jev_resources"
large="Jev-Style-2B-Decision-v4.2-Q4_K_M.gguf"
rm -f "$jev_resources/$large" "$jev_resources/Jev-Style-0.8B-v3-Q4_K_M.gguf"
if [ -n "${OPENBOX_JEV_BUNDLE_DIR:-}" ]; then
  scorer="$OPENBOX_JEV_BUNDLE_DIR/openbox-jev$ext"
  [ -f "$scorer" ] || { echo "sidecar: missing Jev scorer" >&2; exit 1; }
  case "$goos/$goarch" in
    darwin/arm64) lipo "$scorer" -verify_arch arm64 ;;
    darwin/amd64) lipo "$scorer" -verify_arch x86_64 ;;
    windows/arm64) grep -Eiq '^PE32\+ executable .* (Aarch64|ARM64)' <<<"$(file -b "$scorer")" ;;
    windows/amd64) grep -Eiq '^PE32\+ executable .* x86-64' <<<"$(file -b "$scorer")" ;;
    linux/arm64) grep -Eiq '^ELF 64-bit .*executable, .*aarch64' <<<"$(file -b "$scorer")" ;;
    linux/amd64) grep -Eiq '^ELF 64-bit .*executable, .*x86-64' <<<"$(file -b "$scorer")" ;;
  esac || { echo "sidecar: Jev scorer does not match $goos/$goarch" >&2; exit 1; }
  # Clear both names before copying: Windows' bash resolves "openbox-jev" to
  # "openbox-jev.exe", so removing the other name afterwards deletes the copy.
  rm -f "$jev_resources/openbox-jev" "$jev_resources/openbox-jev.exe"
  cp -p "$scorer" "$jev_resources/"
  scorer="$jev_resources/openbox-jev$ext"
  if command -v sha256sum >/dev/null; then
    scorer_hash="$(sha256sum "$scorer" | cut -d' ' -f1)"
  else
    scorer_hash="$(shasum -a 256 "$scorer" | cut -d' ' -f1)"
  fi
  echo "$scorer_hash"
else
  rm -f "$jev_resources/openbox-jev" "$jev_resources/openbox-jev.exe"
fi
