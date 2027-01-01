#!/usr/bin/env bash
# Build, sign and verify the approval executables and the vault helper before linking the CLI pins.
# OPENBOX_NATIVE_PRODUCTS names a folder where another job already compiled them.
set -euo pipefail
repo="$(cd "$(dirname "$0")/../.." && pwd)"
target="$1"
out="$2"
identity="${OPENBOX_SIGNING_IDENTITY:--}"
manifest="$repo/desktop/native/Cargo.toml"
cargo_args=(--locked --manifest-path "$manifest" --target "$target" --release)
products="${OPENBOX_NATIVE_PRODUCTS:-}"
if [ -z "$products" ]; then
  cargo build "${cargo_args[@]}"
  products="${CARGO_TARGET_DIR:-$repo/desktop/native/target}/$target/release"
fi
dialog="$out/OpenBox Approval.app"
mkdir -p "$dialog/Contents/MacOS"
cp "$repo/desktop/native/ApprovalInfo.plist" "$dialog/Contents/Info.plist"
cp "$products/openbox-confirm" "$out/openbox-confirm"
cp "$products/openbox-vault" "$out/openbox-vault"
cp "$products/openbox-approval" "$dialog/Contents/MacOS/openbox-approval"
options=(--force --sign "$identity" --options runtime)
if [[ "$identity" != "-" ]]; then options+=(--timestamp); fi
codesign "${options[@]}" --identifier ai.openbox.confirm "$out/openbox-confirm"
codesign "${options[@]}" --identifier ai.openbox.vault "$out/openbox-vault"
codesign "${options[@]}" --identifier ai.openbox.approval "$dialog"
codesign --verify --strict "$out/openbox-confirm"
codesign --verify --strict "$out/openbox-vault"
codesign --verify --strict "$dialog"
