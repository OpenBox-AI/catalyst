#!/usr/bin/env bash
# Sourced by the builder, sidecar and standalone resource staging. The sidecar
# exports its decision so both child scripts enforce the same artifact set.
resolve_jev_target() {
  local paired=0
  case "$1" in
    aarch64-apple-darwin|darwin/arm64|x86_64-pc-windows-msvc|windows/amd64|aarch64-pc-windows-msvc|windows/arm64) paired=1 ;;
    x86_64-apple-darwin|darwin/amd64|x86_64-unknown-linux-gnu|aarch64-unknown-linux-gnu|linux/amd64|linux/arm64) ;;
    *) echo "Unsupported Jev target $1" >&2; return 1 ;;
  esac
  if [ "${OPENBOX_RELEASE_BUILD:-}" = 1 ]; then
    : "${OPENBOX_JEV_GPU:?Release workflow must explicitly select Jev scorers}"
  fi
  case "${OPENBOX_JEV_GPU-$paired}" in
    0) paired=0 ;;
    1) [ "$paired" = 1 ] || { echo "No GPU scorer for $1" >&2; return 1; } ;;
    *) echo "OPENBOX_JEV_GPU must be 0 or 1" >&2; return 1 ;;
  esac
  export OPENBOX_JEV_GPU="$paired"
}
