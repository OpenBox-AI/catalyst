#!/usr/bin/env bash
# Stage a native, local Jev-Style bundle without installing machine services.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
llama="${1:?usage: stage.sh PINNED_LLAMA_SOURCE OUTPUT_DIR [CMAKE_OPTIONS...]}"
out="${2:?missing output directory}"
shift 2
llama="$(cd "$llama" && pwd)"
expected_revision=441df11f65ea0b6d0c72965aaf70c8241070ddcb

[ "$(git -C "$llama" rev-parse HEAD)" = "$expected_revision" ] &&
  [ -z "$(git -C "$llama" status --porcelain)" ] ||
  { echo "Jev requires clean llama.cpp $expected_revision" >&2; exit 1; }
scratch="$(mktemp -d)"
trap 'rm -rf -- "$scratch"' EXIT
# CMake on Windows takes Windows paths, not Git Bash's /c/... form.
native() { if command -v cygpath >/dev/null; then cygpath -m "$1"; else printf '%s\n' "$1"; fi; }
cmake -S "$(native "$here")" -B "$(native "$scratch")" -DCMAKE_BUILD_TYPE=Release \
  -DOPENBOX_LLAMA_SOURCE="$(native "$llama")" "$@"
cmake --build "$(native "$scratch")" --config Release --parallel
mkdir -p "$out"
out="$(cd "$out" && pwd)"
cmake --install "$(native "$scratch")" --config Release --prefix "$(native "$out")"
