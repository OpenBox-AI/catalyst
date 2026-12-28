#!/usr/bin/env bash
# Build the Jev scorer (openbox-jev) for one desktop target from the pinned
# llama.cpp, for OPENBOX_JEV_BUNDLE_DIR. The output has no release identity: a macOS
# release signs it before sidecar.sh hashes it into the engine.
#
#   build-jev-scorer.sh TARGET OUTPUT_DIR
#   build-jev-scorer.sh --keys TARGET
#
# TARGET is a desktop Rust target triple. LLAMA_CPP_SOURCE names an existing
# clean checkout at the pinned revision; without it the revision is fetched
# into a scratch directory. OPENBOX_JEV_GPU=0 selects CPU only.
#
# OPENBOX_JEV_CACHE_DIR names a directory with one folder per scorer (cpu and
# gpu). A scorer stored there under the current key is reused, and a scorer
# built here is stored there. --keys prints those keys as cpu=KEY and gpu=KEY.
# A key covers the sources, the build options and the compiler, so a cached
# scorer is the one this machine would have built. Cached scorers carry no
# release signature.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
keys_only=0
if [ "${1:-}" = --keys ]; then
  keys_only=1
  shift
  set -- "${1:-}" -
fi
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

source "$here/jev-target.sh"
resolve_jev_target "$target"
case "${OPENBOX_JEV_CPU_REPACK:-0}" in
  0) ;;
  1)
    if [ "$target" != aarch64-apple-darwin ] || [ "$OPENBOX_JEV_GPU" != 0 ] || [ "${OPENBOX_RELEASE_BUILD:-}" = 1 ]; then
      echo "CPU repacking requires a standalone Apple Silicon development build with OPENBOX_JEV_GPU=0" >&2
      exit 1
    fi
    options+=(-DOPENBOX_JEV_CPU_REPACK=ON) ;;
  *) echo "OPENBOX_JEV_CPU_REPACK must be 0 or 1" >&2; exit 1 ;;
esac
command -v cmake >/dev/null || { echo "Install CMake 3.20+ to build Jev" >&2; exit 1; }

# Everything outside this repository that decides the bytes of a scorer.
toolchain() {
  cmake --version | head -1 &&
    { env | grep -E '^(CMAKE_|CFLAGS=|CXXFLAGS=|LDFLAGS=|MACOSX_DEPLOYMENT_TARGET=)' | sort || true; } &&
    if [ "$ext" = .exe ]; then
      # The Visual Studio version fixes its MSVC and clang toolsets.
      "/c/Program Files (x86)/Microsoft Visual Studio/Installer/vswhere.exe" \
        -latest -products '*' -property installationVersion | grep -E '^[0-9]' &&
        ls "/c/Program Files (x86)/Windows Kits/10/Include"
    else
      xcrun clang --version && xcrun --show-sdk-version
    fi
}
sum=(shasum -a 256)
if command -v sha256sum >/dev/null; then sum=(sha256sum); fi
scorer_key() {
  local kind="$1" tools
  tools="$(toolchain)" || { echo "build-jev-scorer: cannot identify the compiler for $target" >&2; return 1; }
  {
    printf '%s\n' "$target" "$kind" "$tools"
    if [ "$kind" = gpu ]; then cat "$here/setup-jev-vulkan.ps1"; fi
    cat "$here/build-jev-scorer.sh" "$here/jev-target.sh" "$here"/../native/jev-style/{stage.sh,CMakeLists.txt,scorer.cpp}
  } | "${sum[@]}" | cut -d' ' -f1
}
if [ "$keys_only" = 1 ] || [ -n "${OPENBOX_JEV_CACHE_DIR:-}" ]; then
  cpu_key="$(scorer_key cpu)"
  gpu_key=""
  if [ "$OPENBOX_JEV_GPU" = 1 ]; then gpu_key="$(scorer_key gpu)"; fi
fi
if [ "$keys_only" = 1 ]; then
  printf 'cpu=%s\ngpu=%s\n' "$cpu_key" "$gpu_key"
  exit 0
fi

# Copy a cached scorer into place, or fail when there is none under this key.
reuse() {
  local kind="$1" key="$2" name="$3" cached="${OPENBOX_JEV_CACHE_DIR:-}/$1"
  [ -n "${OPENBOX_JEV_CACHE_DIR:-}" ] && [ -f "$cached/$name" ] &&
    [ "$(cat "$cached/key" 2>/dev/null)" = "$key" ] || return 1
  mkdir -p "$out"
  cp -p "$cached/$name" "$out/$name"
  echo "build-jev-scorer: reusing the cached $kind scorer"
}
store() {
  local kind="$1" key="$2" name="$3" cached="${OPENBOX_JEV_CACHE_DIR:-}/$1"
  [ -n "${OPENBOX_JEV_CACHE_DIR:-}" ] || return 0
  rm -rf -- "$cached"
  mkdir -p "$cached"
  cp -p "$out/$name" "$cached/$name"
  printf '%s\n' "$key" > "$cached/key"
}
cpu_cached=0
gpu_cached=0
gpu="$out/openbox-jev-gpu$ext"
rm -f "$gpu"
if reuse cpu "${cpu_key:-}" "openbox-jev$ext"; then cpu_cached=1; fi
if [ "$OPENBOX_JEV_GPU" = 0 ] || reuse gpu "${gpu_key:-}" "openbox-jev-gpu$ext"; then gpu_cached=1; fi

if [ "$ext" = .exe ] && [ "$gpu_cached" = 0 ]; then
  : "${VULKAN_SDK:?Set VULKAN_SDK to the matching native Windows Vulkan SDK root}"
  for component in Bin/glslc.exe Lib/vulkan-1.lib Include/vulkan/vulkan.h; do
    [ -f "$VULKAN_SDK/$component" ] || { echo "Missing $component in Vulkan SDK for $target" >&2; exit 1; }
  done
fi

scratch="$(mktemp -d)"
trap 'rm -rf -- "$scratch"' EXIT
llama="${LLAMA_CPP_SOURCE:-}"
if [ -z "$llama" ] && [ "$cpu_cached$gpu_cached" != 11 ]; then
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
  if [ "$ext" = "" ]; then
    # Intel receives no linker signature. Sign before the sidecar pins bytes.
    codesign --force --sign - "$scorer"
    codesign --verify --strict "$scorer"
  fi
  echo "build-jev-scorer: $scorer"
}

if [ "$cpu_cached" = 0 ]; then
  bash "$stage" "$llama" "$out" "${options[@]}" -DGGML_METAL=OFF -DGGML_VULKAN=OFF
fi
verify_scorer "$out/openbox-jev$ext"
if [ "$cpu_cached" = 0 ]; then store cpu "${cpu_key:-}" "openbox-jev$ext"; fi

[ "$OPENBOX_JEV_GPU" = 1 ] || exit 0
if [ "$gpu_cached" = 1 ]; then
  verify_scorer "$gpu"
  exit 0
fi
case "$target" in
  aarch64-apple-darwin) options+=(-DGGML_METAL=ON) ;;
  *-pc-windows-msvc)
    options+=(-DGGML_VULKAN=ON)
    ;;
  *) echo "No GPU scorer for $target" >&2; exit 1 ;;
esac
bash "$stage" "$llama" "$out" "${options[@]}"
verify_scorer "$gpu"
store gpu "${gpu_key:-}" "openbox-jev-gpu$ext"
