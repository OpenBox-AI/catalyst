#!/usr/bin/env bash
# Compile the desktop app only: no sidecar, no package and no signing key.
#
#   compile-app.sh TRIPLE [--debug] [--target TRIPLE] [--runner cargo-xwin]
#
# The app is the Rune program in rune-desktop/, built with Catalyst's identity.
# It is put where `tauri bundle` looks for the app of tauri.conf.json, under the
# name every earlier release has, so packages, signatures and updates go on as
# they were.
#
# The release workflow compiles the Windows app this way in a job that holds no
# secrets, while another job signs the CLI, and then packages it with `tauri
# bundle`. ci-cache.yml runs the same command, so the compiled dependencies it
# saves are the ones a release needs. OPENBOX_VERSION sets the app version.
set -euo pipefail
cd "$(dirname "$0")/.."
usage="usage: compile-app.sh TRIPLE [--debug] [--target TRIPLE] [--runner cargo-xwin]"
triple="${1:?$usage}"
shift
# The version Rune and its libraries are checked with.
rust=1.95.0
profile=release
target=()
build=(build)
while [ $# -gt 0 ]; do
  case "$1" in
    --debug) profile=debug ;;
    --target) target=(--target "${2:?$usage}"); shift ;;
    --runner) [ "${2:-}" = cargo-xwin ] || { echo "$usage" >&2; exit 1; }; build=(xwin build); shift ;;
    *) echo "$usage" >&2; exit 1 ;;
  esac
  shift
done
case "$triple" in
  *-apple-darwin)
    program=openbox-desktop
    MACOSX_DEPLOYMENT_TARGET="$(node -p 'require("./src-tauri/tauri.conf.json").bundle.macOS.minimumSystemVersion')"
    export MACOSX_DEPLOYMENT_TARGET ;;
  *-pc-windows-msvc) program=openbox-desktop.exe ;;
  *) echo "compile-app: unsupported target $triple" >&2; exit 1 ;;
esac

if ! rustup target list --installed --toolchain "$rust" 2>/dev/null | grep -qx "$triple"; then
  rustup toolchain install "$rust" --profile minimal --target "$triple" --no-self-update
fi
# Where cargo puts the output of a package, honouring its configuration.
output() {
  cargo "+$rust" metadata --format-version 1 --no-deps --manifest-path "$1/Cargo.toml" |
    node -e 'process.stdout.write(JSON.parse(require("fs").readFileSync(0, "utf8")).target_directory)'
}
below="$profile"
if [ "${#target[@]}" -gt 0 ]; then below="$triple/$profile"; fi
from="$(output ../rune-desktop)/$below"
to="$(output src-tauri)/$below"
flags=(--locked --features official --bin catalyst-rune ${target[@]+"${target[@]}"})
if [ "$profile" = release ]; then flags+=(--release); fi
# From its own folder, so cargo reads that folder's configuration.
(cd ../rune-desktop && CATALYST_VERSION="${OPENBOX_VERSION:-0.0.0}" cargo "+$rust" "${build[@]}" "${flags[@]}")
mkdir -p "$to"
cp "$from/catalyst-rune${program#openbox-desktop}" "$to/$program"
