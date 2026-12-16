#!/usr/bin/env bash
#
# OpenBox shift-left installer — the `curl … | bash` front door.
#
#   curl -fsSL https://github.com/OpenBox-AI/catalyst/releases/latest/download/install.sh | bash
#
# What it does (and ONLY this — it never touches your OpenBox account):
#   1. Detects your OS + CPU (linux/darwin, amd64/arm64).
#   2. Downloads the matching PREBUILT `openbox` engine from the public
#      OpenBox-AI/catalyst releases and verifies its sha256 against the release
#      checksums.txt. No Go toolchain, no compile, no GitHub login — this is the
#      fast path and needs nothing but curl + tar.
#   3. Installs it to a bin dir on your PATH (default: ~/.local/bin).
#   4. On macOS, install the matching signed confirmation executable beside the CLI.
#
# If no prebuilt asset matches your platform (or you set OPENBOX_FROM_SOURCE=1), it
# FALLS BACK to building the one unified static engine from source. This
# requires a Go 1.27+ toolchain + git (also Rust and Xcode Command Line Tools
# on macOS, for the approval helpers). Same binary either way: one no-cgo
# `openbox` that is CLI + hook + sidecar + git-hook.
#
# It deliberately does NOT register you with OpenBox or wire Claude Code. That is
# the second step you run yourself once the binary is on PATH:
#
#   openbox auth                          # prompts for two URLs and the org token
#   openbox init --provider claude-code   # registers this tool's agent, then
#   openbox init --provider codex         # hooks, lanes and posture. Once per tool.
#
# `auth` connects this machine to an organization and registers nothing. `init`
# registers that tool's own agent, then registers the hooks that govern EVERY
# session on this machine, brings up the model-call lanes the provider supports,
# and writes posture. Each governed tool carries its own identity, in its own
# ~/.openbox/<tool>/ store, so run `init` once for each tool you use.
# Enforcement evaluates in-process, so there is no daemon to run for it and no
# runtime env to keep set.
#
# `openbox auth` logs you in once through your browser and saves that login in
# plaintext to ~/.openbox/.env (it can only enrol developer agents as you);
# `init` then needs no browser. A machine nobody can log in on exports an
# existing agent's identity instead (OPENBOX_API_KEY, OPENBOX_WORKLOAD_PRIVATE_KEY,
# OPENBOX_AGENT_ID). No secret is ever a flag (INV-1).
#
# Tunables (all optional env vars):
#   OPENBOX_INSTALL_DIR    where to place the binary        (default: ~/.local/bin)
#   OPENBOX_VERSION        release tag to install           (default: latest)
#   OPENBOX_FROM_SOURCE=1  skip the prebuilt download; build from source
#   OPENBOX_REF            git branch/tag/sha to build      (default: selected release, else main)
#   OPENBOX_REPO_URL       clone URL                        (source fallback)
#   OPENBOX_SRC            build from THIS existing checkout instead of downloading
#   OPENBOX_SKIP_TESTS=1   skip the post-install smoke check
#
set -euo pipefail

# ----------------------------------------------------------------------------- #
# Config
# ----------------------------------------------------------------------------- #
GH_OWNER="OpenBox-AI"
RELEASE_REPO="catalyst"            # public: prebuilt releases, no login needed
REPO_URL="${OPENBOX_REPO_URL:-https://github.com/${GH_OWNER}/${RELEASE_REPO}.git}"
REF="${OPENBOX_REF:-${OPENBOX_VERSION:-main}}"
INSTALL_DIR="${OPENBOX_INSTALL_DIR:-$HOME/.local/bin}"
BIN_NAME="openbox"
MIN_GO_MINOR=27   # require go 1.27+ for the SOURCE fallback only

# ----------------------------------------------------------------------------- #
# Pretty output (no color when not a tty)
# ----------------------------------------------------------------------------- #
if [ -t 1 ]; then
  BOLD=$'\033[1m'; DIM=$'\033[2m'; RED=$'\033[31m'; GRN=$'\033[32m'; YEL=$'\033[33m'; RST=$'\033[0m'
else
  BOLD=""; DIM=""; RED=""; GRN=""; YEL=""; RST=""
fi
info()  { printf '%s==>%s %s\n' "$BOLD" "$RST" "$*"; }
ok()    { printf '%s ✓%s %s\n' "$GRN" "$RST" "$*"; }
warn()  { printf '%s ⚠%s %s\n' "$YEL" "$RST" "$*" >&2; }
die()   { printf '%s ✗ %s%s\n' "$RED" "$*" "$RST" >&2; exit 1; }

# A scratch dir cleaned up on exit, shared by both install paths.
WORK="$(mktemp -d "${TMPDIR:-/tmp}/openbox-install.XXXXXX")"
CLEANUP_SRC=""
cleanup() {
  rm -rf "$WORK" 2>/dev/null || true
  [ -n "$CLEANUP_SRC" ] && rm -rf "$CLEANUP_SRC" 2>/dev/null || true
}
trap cleanup EXIT

# ----------------------------------------------------------------------------- #
# Platform detection → GoReleaser's {{.Os}}_{{.Arch}} tokens
# ----------------------------------------------------------------------------- #
detect_platform() {
  local os arch
  os="$(uname -s | tr '[:upper:]' '[:lower:]')"
  case "$os" in
    linux)  OS=linux ;;
    darwin) OS=darwin ;;
    *)      OS="" ;;   # unsupported → forces the source fallback
  esac
  arch="$(uname -m)"
  case "$arch" in
    x86_64|amd64)  ARCH=amd64 ;;
    aarch64|arm64) ARCH=arm64 ;;
    *)             ARCH="" ;;  # unsupported → forces the source fallback
  esac
}

sha256_of() { # $1=file → prints hex digest
  if command -v sha256sum >/dev/null 2>&1; then
    sha256sum "$1" | awk '{print $1}'
  elif command -v shasum >/dev/null 2>&1; then
    shasum -a 256 "$1" | awk '{print $1}'
  else
    return 1
  fi
}

# resolve_tag: echo the release tag to install. OPENBOX_VERSION wins; otherwise
# follow the /releases/latest redirect and read the tag off the final URL (no jq,
# no API token needed).
resolve_tag() {
  if [ -n "${OPENBOX_VERSION:-}" ]; then
    printf '%s' "$OPENBOX_VERSION"
    return 0
  fi
  local eff
  eff="$(curl -fsSLI -o /dev/null -w '%{url_effective}' \
    "https://github.com/${GH_OWNER}/${RELEASE_REPO}/releases/latest" 2>/dev/null)" || return 1
  case "$eff" in
    */releases/tag/*) printf '%s' "${eff##*/releases/tag/}" ;;
    *)                return 1 ;;   # no published release yet
  esac
}

# ----------------------------------------------------------------------------- #
# Fast path: download a prebuilt release asset + verify checksum
# ----------------------------------------------------------------------------- #
install_prebuilt() {
  command -v curl >/dev/null 2>&1 || { warn "curl not found — cannot download a prebuilt binary."; return 1; }
  command -v tar  >/dev/null 2>&1 || { warn "tar not found — cannot unpack a prebuilt binary.";  return 1; }

  if [ -z "$OS" ] || [ -z "$ARCH" ]; then
    warn "no prebuilt binary for $(uname -s)/$(uname -m) — will build from source."
    return 1
  fi

  local tag ver base asset url tarball sums
  tag="$(resolve_tag)" || { warn "no published release found — will build from source."; return 1; }
  # Preserve the selected release if its asset is unavailable. A caller's
  # explicit source ref remains the override, including for resolved latest.
  if [ -z "${OPENBOX_REF:-}" ]; then REF="$tag"; fi
  ver="${tag#v}"  # GoReleaser {{.Version}} drops the leading v
  asset="openbox_${ver}_${OS}_${ARCH}.tar.gz"
  base="https://github.com/${GH_OWNER}/${RELEASE_REPO}/releases/download/${tag}"
  url="${base}/${asset}"
  tarball="${WORK}/${asset}"

  info "Downloading ${BIN_NAME} ${tag} for ${OS}/${ARCH} …"
  if ! curl -fsSL -o "$tarball" "$url"; then
    warn "prebuilt asset not found: ${url} — will build from source."
    return 1
  fi

  # A downloaded archive must be verified before extraction or execution. A
  # verification failure is fatal, never a reason to build different source.
  sums="${WORK}/checksums.txt"
  curl -fsSL -o "$sums" "${base}/checksums.txt" 2>/dev/null || \
    die "could not download checksums.txt for ${tag} — refusing to install."
  local want got
  want="$(awk -v asset="$asset" '
    $2 == asset || $2 == "*" asset {
      count++
      if (NF != 2 || length($1) != 64 || $1 ~ /[^[:xdigit:]]/) invalid = 1
      digest = tolower($1)
    }
    END {
      if (count != 1 || invalid) exit 1
      print digest
    }' "$sums")" || die "invalid checksum entry for ${asset} (expected exactly one SHA-256) — refusing to install."
  got="$(sha256_of "$tarball")" || die "could not compute SHA-256 for ${asset}; install sha256sum or shasum and retry — refusing to install."
  [[ "$got" =~ ^[[:xdigit:]]{64}$ ]] || die "invalid SHA-256 output for ${asset} — refusing to install."
  got="$(printf '%s' "$got" | tr '[:upper:]' '[:lower:]')"
  [ "$want" = "$got" ] || die "checksum mismatch for ${asset} (expected ${want}, got ${got}) — refusing to install."
  ok "Checksum verified (sha256)"

  tar -xzf "$tarball" -C "$WORK" || { warn "failed to unpack ${asset} — will build from source."; return 1; }
  [ -x "${WORK}/${BIN_NAME}" ] || { warn "archive did not contain an executable ${BIN_NAME} — will build from source."; return 1; }

  if [ "$OS" = darwin ] && [ ! -x "$WORK/openbox-confirm" ]; then
    die "missing signed openbox-confirm in the macOS archive — refusing to install this release.
   Use a current source checkout that includes the native approval helpers.
   Install Go 1.${MIN_GO_MINOR}+, Git, Rust and Xcode Command Line Tools, then run
   from that checkout's root:
     OPENBOX_SRC=\"\$PWD\" bash install.sh"
  fi
  BUILT="$WORK/$BIN_NAME"
  return 0
}

# ----------------------------------------------------------------------------- #
# Fallback path: build the unified engine from source (needs go 1.27+ and git)
# ----------------------------------------------------------------------------- #
build_from_source() {
  command -v git >/dev/null 2>&1 || die "git is required for the source build but was not found on PATH."
  command -v go  >/dev/null 2>&1 || die \
"Go 1.${MIN_GO_MINOR}+ is required for the source build but 'go' was not found on PATH.
   Either install Go from https://go.dev/dl/ and re-run, or install a tagged release
   (which ships a prebuilt binary) with:  OPENBOX_VERSION=vX.Y.Z bash install.sh"

  if [ "$OS" = darwin ]; then
    local prerequisite
    for prerequisite in rustc cargo codesign xcrun; do
      command -v "$prerequisite" >/dev/null 2>&1 || die \
"$prerequisite is required for a macOS source build. Install Rust and Xcode Command Line Tools, then retry."
    done
    xcrun --find clang >/dev/null 2>&1 || die "Xcode Command Line Tools are not ready; run xcode-select --install and retry."
  fi

  # Parse `go version` → major.minor and enforce >= 1.MIN_GO_MINOR.
  local GO_VER GO_MAJOR GO_REST GO_MINOR
  GO_VER="$(go env GOVERSION 2>/dev/null || go version | awk '{print $3}')"
  GO_VER="${GO_VER#go}"
  GO_MAJOR="${GO_VER%%.*}"
  GO_REST="${GO_VER#*.}"; GO_MINOR="${GO_REST%%.*}"
  if [ "${GO_MAJOR:-0}" -lt 1 ] || { [ "${GO_MAJOR:-0}" -eq 1 ] && [ "${GO_MINOR:-0}" -lt "$MIN_GO_MINOR" ]; }; then
    die "Go 1.${MIN_GO_MINOR}+ required; found ${GO_VER}. Upgrade from https://go.dev/dl/."
  fi
  ok "Go toolchain: ${GO_VER}"

  local SRC
  if [ -n "${OPENBOX_SRC:-}" ]; then
    SRC="$OPENBOX_SRC"
    [ -f "$SRC/go.mod" ] || die "OPENBOX_SRC=$SRC does not look like a Catalyst checkout (no go.mod)."
    info "Building from existing checkout: $SRC"
  else
    case "$REF" in
      -*) die "source ref must not start with '-'" ;;
    esac
    SRC="$(mktemp -d "${TMPDIR:-/tmp}/openbox-shift-left.XXXXXX")"
    CLEANUP_SRC="$SRC"
    info "Cloning ${REPO_URL} @ ${REF} …"
    if ! git clone --quiet --depth 1 --branch "$REF" -- "$REPO_URL" "$SRC" 2>/dev/null; then
      git clone --quiet -- "$REPO_URL" "$SRC" || die \
"clone failed for ${REPO_URL}. Choose a source-bearing release from
   https://github.com/${GH_OWNER}/${RELEASE_REPO}/releases or use a local checkout:
     OPENBOX_SRC=/path/to/catalyst bash install.sh"
      git -C "$SRC" checkout --quiet "$REF" || die "ref '$REF' not found in $REPO_URL"
    fi
    ok "Source ready"
  fi

  local VERSION OUT
  VERSION="$(git -C "$SRC" describe --tags --always --dirty 2>/dev/null || echo "0.1.0-dev")"
  OUT="$WORK/$BIN_NAME"
  info "Building ${BIN_NAME} ${VERSION} (static, no-cgo) …"
  (
    cd "$SRC"
    pins=""
    if [ "$OS" = darwin ]; then
      target="$(rustc -vV | sed -n 's/^host: //p')"
      "$SRC/desktop/scripts/native-approvals.sh" "$target" "$WORK"
      hash="$(codesign -d --verbose=4 "$WORK/openbox-confirm" 2>&1 | sed -n 's/^CDHash=//p' | head -1)"
      [[ "$hash" =~ ^[0-9a-f]{40}$ ]] || die "could not pin openbox-confirm"
      pins="-X github.com/openbox-ai/openbox-shift-left/internal/confirm.HelperCDHash=$hash"
    fi
    CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$VERSION $pins" -o "$OUT" ./cmd/openbox
  )
  [ -x "$OUT" ] || die "build produced no binary at $OUT"
  if [ "$OS" = darwin ]; then
    # The administrator step installs this binary as the engine every managed
    # hook runs and names it in the approval key's Keychain access list; it
    # refuses one without the hardened runtime, which keeps DYLD_INSERT_LIBRARIES
    # and debuggers out. An ad hoc signature (no identity, no keychain) with
    # the runtime passes that check but carries no OpenBox team, so the step
    # also needs an administrator's pin of this exact build (printed below).
    codesign --force --sign - --options runtime --identifier ai.openbox.cli "$OUT" >/dev/null 2>&1 \
      || die "could not sign $OUT with the hardened runtime"
    DEV_CDHASH="$(codesign -d --verbose=4 "$OUT" 2>&1 | sed -n 's/^CDHash=//p' | head -1)"
    [[ "$DEV_CDHASH" =~ ^[0-9a-f]{40}$ ]] || die "could not read the code directory hash of $OUT"
  fi
  BUILT="$OUT"
}

# ----------------------------------------------------------------------------- #
# Obtain the binary: prebuilt fast path, else source fallback
# ----------------------------------------------------------------------------- #
BUILT=""
DEV_CDHASH=""
detect_platform
if [ -n "${OPENBOX_SRC:-}" ] || [ "${OPENBOX_FROM_SOURCE:-0}" = "1" ]; then
  build_from_source
else
  install_prebuilt || build_from_source
fi
[ -n "$BUILT" ] && [ -x "$BUILT" ] || die "internal error: no binary produced."

if [ "${OPENBOX_SKIP_TESTS:-0}" != "1" ]; then
  "$BUILT" version >/dev/null 2>&1 || die "the ${BIN_NAME} binary failed to run ('$BUILT version')."
fi
ok "Ready: $("$BUILT" version 2>/dev/null || echo "$BIN_NAME")"

# ----------------------------------------------------------------------------- #
# Install onto PATH
# ----------------------------------------------------------------------------- #
DEST="$INSTALL_DIR/$BIN_NAME"
# Only a staged CLI that retains session protection may replace an existing
# executable. A legacy candidate cannot perform this preflight and is refused.
# An empty-state snapshot would race creation of a new preset, so incompatible
# downgrades are unsupported even when no preset is currently active.
if [ -e "$DEST" ] || [ -L "$DEST" ]; then
  "$BUILT" version --check-replacement-of "$DEST" || die "session protection compatibility could not be verified; kept the installed CLI and helper. Use a build that supports session protection."
fi
mkdir -p "$INSTALL_DIR" || die "cannot create install dir $INSTALL_DIR"

install_binary() {
  local artifact="$1" name="$2" temp="$INSTALL_DIR/.$2.new.$$"
  if cp "$artifact" "$temp" && chmod 0755 "$temp" && mv -f "$temp" "$INSTALL_DIR/$name"; then return; fi
  sudo install -m 0755 "$artifact" "$temp" && sudo mv -f "$temp" "$INSTALL_DIR/$name" || die "failed to install $name"
}
if [ "$OS" = darwin ]; then
  codesign --verify --strict "$WORK/openbox-confirm" || die "invalid confirmation helper"
  install_binary "$WORK/openbox-confirm" openbox-confirm
fi
install_binary "$BUILT" "$BIN_NAME"
if [ "$OS" = darwin ]; then "$DEST" lms migrate || die "could not finish the inference upgrade; retry this installer"; fi
ok "Installed → $DEST"


# ----------------------------------------------------------------------------- #
# PATH check + next steps
# ----------------------------------------------------------------------------- #
case ":${PATH}:" in
  *":${INSTALL_DIR}:"*) ON_PATH=1 ;;
  *)                    ON_PATH=0 ;;
esac
CMD="$([ "$ON_PATH" -eq 1 ] && echo "$BIN_NAME" || echo "$DEST")"

echo
if [ "$ON_PATH" -ne 1 ]; then
  warn "${INSTALL_DIR} is not on your PATH. Add it, e.g.:"
  printf '     %sexport PATH="%s:$PATH"%s   # add to ~/.bashrc or ~/.zshrc\n' "$DIM" "$INSTALL_DIR" "$RST"
  echo
fi

if [ -n "$DEV_CDHASH" ]; then
  # A source build has no OpenBox signing team, so `init` installs it as the
  # administrator-owned engine only once an administrator pins this exact build.
  info "${BOLD}This source build needs an administrator's pin before \`init\`:${RST}"
  printf '     %ssudo /bin/sh -c '"'"'umask 022; mkdir -p "/Library/Application Support/OpenBox" && echo %s > "/Library/Application Support/OpenBox/allow-dev-engine"'"'"'%s\n' "$BOLD" "$DEV_CDHASH" "$RST"
  printf '   It allows this build (code directory hash %s) and no other; rebuild, pin again.\n' "$DEV_CDHASH"
  echo
fi

info "${BOLD}Next — wire OpenBox into Claude Code (two commands):${RST}"
echo
printf '     %s%s auth%s                          # prompts, then logs you in once\n' "$BOLD" "$CMD" "$RST"
printf '     %s%s init --provider claude-code%s   # hooks, lanes and posture\n' "$BOLD" "$CMD" "$RST"
printf '     %sSelf-hosted core? answer both URL prompts in%s %s auth %s— one default and one\n' "$DIM" "$RST" "$CMD" "$DIM"
printf '     override sends your events to the SaaS core and surfaces later as a 401.%s\n' "$RST"
echo
printf '   `auth` saves your login; `init` governs EVERY session on this machine,\n'
printf '   in any directory, and takes effect immediately — nothing to restart.\n'
printf '   Check anytime with:  %s doctor\n' "$CMD"
printf '\n   Full walkthrough (credentials, self-hosted, troubleshooting):\n'
printf '     %shttps://docs.openbox.ai/getting-started/claude-code/%s\n' "$DIM" "$RST"
echo
ok "Done."
