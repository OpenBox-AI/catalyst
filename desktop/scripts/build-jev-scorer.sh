#!/usr/bin/env bash
# Build the Jev scorer (openbox-jev) for one desktop target from the pinned
# llama.cpp, for OPENBOX_JEV_BUNDLE_DIR. The output is unsigned: a macOS
# release signs it before sidecar.sh hashes it into the engine.
#
#   build-jev-scorer.sh TARGET OUTPUT_DIR
#
# TARGET is a desktop Rust target triple. LLAMA_CPP_SOURCE names an existing
# clean checkout at the pinned revision; without it the revision is fetched
# into a scratch directory. OPENBOX_JEV_GPU=1 also builds a GPU sibling.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
target="${1:?usage: build-jev-scorer.sh TARGET OUTPUT_DIR}"
out="${2:?missing output directory}"
stage="$here/../native/jev-style/stage.sh"
revision="$(sed -n 's/^expected_revision=//p' "$stage")"
[ -n "$revision" ] || { echo "build-jev-scorer: no pinned llama.cpp revision in $stage" >&2; exit 1; }

# OpenMP is off everywhere: on Windows it would make the scorer need
# vcomp140.dll, and the static C runtime keeps it free of the Visual C++
# redistributable, so it runs on any supported PC.
options=(-DGGML_OPENMP=OFF)
ext=""
case "$target" in
  aarch64-apple-darwin) options+=(-DCMAKE_OSX_ARCHITECTURES=arm64) ;;
  x86_64-apple-darwin) options+=(-DCMAKE_OSX_ARCHITECTURES=x86_64) ;;
  x86_64-pc-windows-msvc)
    ext=".exe"
    options+=(-A x64 -DCMAKE_MSVC_RUNTIME_LIBRARY=MultiThreaded) ;;
  aarch64-pc-windows-msvc)
    # llama.cpp refuses MSVC on ARM64; ClangCL is clang in the MSVC toolchain.
    ext=".exe"
    options+=(-A ARM64 -T ClangCL -DCMAKE_MSVC_RUNTIME_LIBRARY=MultiThreaded) ;;
  *) echo "build-jev-scorer: unsupported target $target" >&2; exit 1 ;;
esac

scratch="$(mktemp -d)"
trap 'rm -rf -- "$scratch"' EXIT
llama="${LLAMA_CPP_SOURCE:-}"
if [ -z "$llama" ]; then
  llama="$scratch/llama.cpp"
  git init -q "$llama"
  git -C "$llama" fetch -q --depth 1 https://github.com/ggml-org/llama.cpp "$revision"
  git -C "$llama" -c advice.detachedHead=false checkout -q FETCH_HEAD
fi

verify_scorer() {
  local scorer="$1"
  [ -f "$scorer" ] || { echo "build-jev-scorer: $scorer was not built" >&2; exit 1; }
  case "$target" in
    aarch64-apple-darwin) lipo "$scorer" -verify_arch arm64 ;;
    x86_64-apple-darwin) lipo "$scorer" -verify_arch x86_64 ;;
    x86_64-pc-windows-msvc) grep -Eiq '^PE32\+ executable .* x86-64' <<<"$(file -b "$scorer")" ;;
    aarch64-pc-windows-msvc) grep -Eiq '^PE32\+ executable .* (Aarch64|ARM64)' <<<"$(file -b "$scorer")" ;;
  esac || { echo "build-jev-scorer: $scorer is not a $target executable" >&2; exit 1; }
  echo "build-jev-scorer: $scorer"
}

gpu="$out/openbox-jev-gpu$ext"
rm -f "$gpu"
bash "$stage" "$llama" "$out" "${options[@]}" -DGGML_METAL=OFF -DGGML_VULKAN=OFF
verify_scorer "$out/openbox-jev$ext"

case "${OPENBOX_JEV_GPU:-0}" in
  0) exit 0 ;;
  1) ;;
  *) echo "OPENBOX_JEV_GPU must be 0 or 1" >&2; exit 1 ;;
esac
case "$target" in
  aarch64-apple-darwin) options+=(-DGGML_METAL=ON) ;;
  *-pc-windows-msvc)
    : "${VULKAN_SDK:?Set VULKAN_SDK to the native Windows SDK directory}"
    options+=(-DGGML_VULKAN=ON)
    ;;
  *) echo "No GPU scorer for $target" >&2; exit 1 ;;
esac
bash "$stage" "$llama" "$out" "${options[@]}"
verify_scorer "$gpu"
