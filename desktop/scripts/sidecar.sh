#!/usr/bin/env bash
# Build the platform CLI and the signed macOS approval and vault helpers.
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
repo="$here/../.."
out_dir="$here/../src-tauri/binaries"

triple="${TAURI_ENV_TARGET_TRIPLE:-$(rustc -vV | sed -n 's/^host: //p')}"
[ -n "$triple" ] || { echo "sidecar: cannot determine the target triple" >&2; exit 1; }

case "$triple" in
  aarch64-apple-darwin)       goos=darwin  goarch=arm64 ;;
  x86_64-apple-darwin)        goos=darwin  goarch=amd64 ;;
  x86_64-unknown-linux-gnu)   goos=linux   goarch=amd64 ;;
  aarch64-unknown-linux-gnu)  goos=linux   goarch=arm64 ;;
  x86_64-pc-windows-msvc)     goos=windows goarch=amd64 ;;
  aarch64-pc-windows-msvc)    goos=windows goarch=arm64 ;;
  *) echo "sidecar: unsupported target $triple" >&2; exit 1 ;;
esac
ext=""
[ "$goos" = windows ] && ext=".exe"

mkdir -p "$out_dir"

pkg="github.com/openbox-ai/openbox-shift-left/internal"
pins=""
# A release build links the release block-list key and its signatures over the block list and the check
# catalogue (internal/safety/blocklist), printed by the release workflow's sign-release-assets job
# (tools/blocklist-sign). A missing or malformed value fails here rather than shipping the development
# key; any other build links none of them and keeps the committed development signatures.
if [ "${OPENBOX_RELEASE_BUILD:-}" = 1 ]; then
  for name in OPENBOX_BLOCKLIST_PUBLIC_KEY OPENBOX_BLOCKLIST_LIST_SIG OPENBOX_BLOCKLIST_CATALOGUE_SIG; do
    [ -n "${!name:-}" ] || { echo "sidecar: a release build needs $name from the sign-release-assets job" >&2; exit 1; }
  done
  [[ "$OPENBOX_BLOCKLIST_PUBLIC_KEY" =~ ^[0-9a-f]{64}$ ]] \
    || { echo "sidecar: OPENBOX_BLOCKLIST_PUBLIC_KEY is not a hex Ed25519 public key" >&2; exit 1; }
  for name in OPENBOX_BLOCKLIST_LIST_SIG OPENBOX_BLOCKLIST_CATALOGUE_SIG; do
    [[ "${!name}" =~ ^[A-Za-z0-9+/]{86}==$ ]] || { echo "sidecar: $name is not a base64 Ed25519 signature" >&2; exit 1; }
  done
  pins="-X $pkg/safety/blocklist.releasePublicKey=$OPENBOX_BLOCKLIST_PUBLIC_KEY"
  pins="$pins -X $pkg/safety/blocklist.releaseListSig=$OPENBOX_BLOCKLIST_LIST_SIG"
  pins="$pins -X $pkg/safety/blocklist.releaseCatalogueSig=$OPENBOX_BLOCKLIST_CATALOGUE_SIG"
fi
if [ "$goos" = darwin ]; then
  resources="$here/../src-tauri/resources"
  "$here/native-approvals.sh" "$triple" "$resources"
  cdhash() {
    local hash
    hash="$(codesign -d --verbose=4 "$1" 2>&1 | sed -n 's/^CDHash=//p' | head -1)"
    [[ "$hash" =~ ^[0-9a-f]{40}$ ]] || return 1
    echo "$hash"
  }
  confirm="$(cdhash "$resources/openbox-confirm")"
  approval="$(cdhash "$resources/OpenBox Approval.app/Contents/MacOS/openbox-approval")"
  vault="$(cdhash "$resources/openbox-vault")"
  # Append: a release build's block-list pins are already in $pins.
  pins="$pins -X $pkg/confirm.HelperCDHash=$confirm -X $pkg/confirm.VaultHelperCDHash=$vault -X $pkg/desktopapproval.DialogCDHash=$approval"
  if [ -n "${OPENBOX_TEAM_ID:-}" ]; then
    [[ "$OPENBOX_TEAM_ID" =~ ^[A-Z0-9]{10}$ ]] || { echo "Invalid signing team ID" >&2; exit 1; }
    [ -n "${OPENBOX_SIGNING_IDENTITY:-}" ] || { echo "Choose a signing identity for the release helpers" >&2; exit 1; }
    pins="$pins -X $pkg/adapters/common/devconfig.BuildChannel=release -X $pkg/confirm.TeamID=$OPENBOX_TEAM_ID -X $pkg/desktopapproval.TeamID=$OPENBOX_TEAM_ID"
  fi
fi
if [ "$goos" = windows ]; then
  # The Windows CLI raises itself to administrator only when its Authenticode signer has this SHA-1
  # thumbprint (main.windowsSignerThumbprint). The release job sets it from the signing certificate;
  if [ -n "${OPENBOX_WINDOWS_SIGNER_THUMBPRINT:-}" ]; then
    [[ "$OPENBOX_WINDOWS_SIGNER_THUMBPRINT" =~ ^[0-9A-Fa-f]{40}$ ]] \
      || { echo "sidecar: OPENBOX_WINDOWS_SIGNER_THUMBPRINT is not a 40-character SHA-1 thumbprint" >&2; exit 1; }
    pins="$pins -X main.windowsSignerThumbprint=$OPENBOX_WINDOWS_SIGNER_THUMBPRINT"
  fi
  if [ "${OPENBOX_WINDOWS_ALLOW_TEST_ROOT:-}" = 1 ]; then
    if [ "${OPENBOX_RELEASE_BUILD:-}" = 1 ]; then
      echo "sidecar: a release build never accepts a test certificate's root" >&2
      exit 1
    fi
    pins="$pins -X main.windowsAllowTestRoot=1"
  fi
  # A signed release is a release-channel build, which ignores the development overrides of trust
  # inputs, as the GoReleaser builds do.
  if [ "${OPENBOX_RELEASE_BUILD:-}" = 1 ]; then
    [ -n "${OPENBOX_WINDOWS_SIGNER_THUMBPRINT:-}" ] \
      || { echo "sidecar: a Windows release build needs OPENBOX_WINDOWS_SIGNER_THUMBPRINT" >&2; exit 1; }
    # The job derives this pin from the PFX only for a self-signed leaf.
    # Both executables must enforce the same policy, including during repair.
    if [ -n "${OPENBOX_WINDOWS_SELF_SIGNED_SHA256:-}" ]; then
      [[ "$OPENBOX_WINDOWS_SELF_SIGNED_SHA256" =~ ^[0-9A-Fa-f]{64}$ ]] \
        || { echo "sidecar: invalid SHA-256 for the self-signed Windows certificate" >&2; exit 1; }
      pins="$pins -X main.windowsSelfSignedSHA256=$OPENBOX_WINDOWS_SELF_SIGNED_SHA256"
    fi
    pins="$pins -X $pkg/adapters/common/devconfig.BuildChannel=release"
  fi
fi
if [ "$goos" = darwin ] || [ "$goos" = windows ]; then
  manifest="$repo/internal/providerruntime/manifests/$triple.json"
  [ -f "$manifest" ] || { echo "sidecar: no pinned agent manifest for $triple" >&2; exit 1; }
  # Hash standard input: sha256sum escapes a path that holds a backslash.
  if command -v sha256sum >/dev/null; then
    runtime_hash="$(sha256sum < "$manifest" | cut -d' ' -f1)"
  else
    runtime_hash="$(shasum -a 256 < "$manifest" | cut -d' ' -f1)"
  fi
  pins="$pins -X $pkg/adapters/common/devconfig.ProviderRuntimeManifestSHA256=$runtime_hash"
fi

source "$here/jev-target.sh"
resolve_jev_target "$triple"
pilot=0
if [ -n "${OPENBOX_JEV_INPUT_PINS:-}" ]; then
  pilot=1
  scorer_hashes="$(cd "$repo" && go run ./desktop/scripts/jev-pilot "$triple")"
elif [ "$goos" != linux ] && [ -z "${OPENBOX_JEV_BUNDLE_DIR:-}" ]; then
  if [ "${OPENBOX_RELEASE_BUILD:-}" = 1 ]; then
    echo "sidecar: release requires a signed OPENBOX_JEV_BUNDLE_DIR" >&2
    exit 1
  fi
  if [ "$goos" = windows ] && ! command -v cygpath >/dev/null; then
    echo "sidecar: provide OPENBOX_JEV_BUNDLE_DIR built on native Windows for $triple" >&2
    exit 1
  fi
  if [ -n "${OPENBOX_JEV_PILOT_ROOT:-}" ]; then
    pilot=1
    scorer_hashes="$(cd "$repo" && go run ./desktop/scripts/jev-pilot "$triple")"
  else
    OPENBOX_JEV_BUNDLE_DIR="$(mktemp -d)"
    export OPENBOX_JEV_BUNDLE_DIR
    trap 'rm -rf -- "$OPENBOX_JEV_BUNDLE_DIR"' EXIT
    bash "$here/build-jev-scorer.sh" "$triple" "$OPENBOX_JEV_BUNDLE_DIR"
  fi
fi
if [ "$pilot" = 0 ]; then
  scorer_hashes="$(bash "$here/stage-jev-resources.sh" "$goos" "$goarch" "$here/../src-tauri/resources/jev-bundle")"
fi
if [ -n "$scorer_hashes" ]; then
  scorer_hash="${scorer_hashes%%$'\n'*}"
  pins="$pins -X $pkg/lms.JevScorerSHA256=$scorer_hash"
  if [ "$scorer_hashes" != "$scorer_hash" ]; then
    pins="$pins -X $pkg/lms.JevGPUScorerSHA256=${scorer_hashes#*$'\n'}"
  fi
fi

cd "$repo"
# The app ships the licences of everything it includes, listed from the parts of this build.
rm -rf -- desktop/src-tauri/resources/licenses
go run ./tools/release-notices -desktop "$triple" desktop/src-tauri/resources/licenses

# The app asks its CLI for a few things nobody else does. rune_official keeps
# Catalyst's own name and folders for it.
tags=rune_desktop,rune_official
CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build \
  -tags "$tags" -trimpath \
  -ldflags "-s -w -X main.version=${OPENBOX_VERSION:-0.0.0-dev} $pins" \
  -o "$out_dir/openbox-$triple$ext" \
  ./cmd/openbox
echo "sidecar: $out_dir/openbox-$triple$ext"

# The macOS CLI is also the engine setup's administrator step installs, which refuses one without the
# hardened runtime (confirm.CheckHardenedRuntime). go build leaves only the linker's signature, so every
# build signs it here, under the engine's identifier: a release identity re-signs it later, and a
# development build made with a plain `tauri build` no longer ships an engine the admin step rejects.
if [ "$goos" = darwin ]; then
  engine="$out_dir/openbox-$triple"
  codesign --force --sign - --options runtime --identifier ai.openbox.cli "$engine"
  case "$(codesign -d --verbose=2 "$engine" 2>&1)" in
    *"flags="*"runtime"*) ;;
    *) echo "sidecar: $engine is not signed with the hardened runtime; setup's administrator step would refuse it" >&2; exit 1 ;;
  esac
fi

# Task Scheduler launches a GUI-subsystem copy so background lanes never open a
# console. It has the same dispatch and version as the normal, console CLI.
if [ "$goos" = windows ]; then
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" go build \
    -tags "$tags" -trimpath \
    -ldflags "-s -w -H=windowsgui -X main.version=${OPENBOX_VERSION:-0.0.0-dev} $pins" \
    -o "$out_dir/openbox-lane-$triple.exe" \
    ./cmd/openbox
  echo "sidecar: $out_dir/openbox-lane-$triple.exe"
fi
