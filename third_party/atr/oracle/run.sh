#!/bin/sh
# run.sh <tag>: regenerate third_party/atr/oracle/<tag>.json and heldout-<tag>.json
# from the Agent Threat Rules TypeScript engine, following
# tools/atr-catalogue/oracle/RUNBOOK.md. Upstream code runs only inside the
# container: dependencies are installed with lifecycle scripts disabled, and the
# oracle run has no network and a read-only checkout.
#
# Requires git and docker. Work dir: $ATR_ORACLE_DIR, default
# /private/tmp/claude-501/atr-oracle-<tag>; it is recreated on every run.
set -eu

TAG=${1:-}
case $TAG in
  v[0-9]*.[0-9]*.[0-9]*) ;;
  *) echo "usage: run.sh <tag>  (for example v4.2.4)" >&2; exit 2 ;;
esac

ROOT=$(cd "$(dirname "$0")/../../.." && pwd)
ATR=$ROOT/third_party/atr
GEN=$ROOT/tools/atr-catalogue/oracle
S=${ATR_ORACLE_DIR:-/private/tmp/claude-501/atr-oracle-$TAG}
IMAGE=openbox-atr-oracle:$TAG

die() { echo "run.sh: $*" >&2; exit 1; }
now() { date +%s; }

URL=$(sed -n 's/^url=//p' "$ATR/SOURCE")
WANT=$(sed -n 's/^commit=//p' "$ATR/SOURCE")
PINNED=$(sed -n 's/^tag=//p' "$ATR/SOURCE")
[ -n "$URL" ] && [ -n "$WANT" ] || die "third_party/atr/SOURCE lacks url= or commit="
[ "$PINNED" = "$TAG" ] || die "SOURCE pins $PINNED, not $TAG; vendor the tag first"

rm -rf "$S"
mkdir -p "$S/out"
LOG=$S/run.log
: > "$LOG"

# Clone with the user's and the system's git config ignored, so no URL rewrite
# or credential helper changes where the public corpus comes from.
t0=$(now)
GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 git clone --quiet "$URL" "$S/src"
git -C "$S/src" -c advice.detachedHead=false checkout --quiet --detach "refs/tags/$TAG"
HEAD=$(git -C "$S/src" rev-parse HEAD)
[ "$HEAD" = "$WANT" ] || die "tag $TAG is $HEAD upstream, SOURCE pins $WANT"
EPOCH=$(git -C "$S/src" log -1 --format=%ct)
echo "clone_s=$(( $(now) - t0 )) commit=$HEAD source_date_epoch=$EPOCH" >> "$LOG"

# 1. Image (FROM node:20-bookworm-slim, WORKDIR /atr) and the base image digest.
t0=$(now)
# Pull the base explicitly: BuildKit does not leave it in the image store,
# and its digest is what the oracle header records.
docker pull -q node:20-bookworm-slim > /dev/null
docker build -q -t "$IMAGE" "$GEN" > /dev/null
DIGEST=$(docker image inspect --format '{{index .RepoDigests 0}}' node:20-bookworm-slim)
NODE=$(docker run --rm --network none "$IMAGE" node --version)
echo "build_s=$(( $(now) - t0 )) image_digest=$DIGEST node=$NODE" >> "$LOG"

# 2. Install and compile: network on, no lifecycle scripts.
t0=$(now)
docker run --rm -v "$S/src:/atr" "$IMAGE" sh -c 'npm ci --ignore-scripts --no-audit --no-fund >/dev/null && npx tsc -p tsconfig.json' >&2
echo "install_s=$(( $(now) - t0 ))" >> "$LOG"

# 3. Run: no network, checkout read-only, only /out writable. `;` not `&&`:
# atr test exits non-zero when the engine fails some of ATR's own cases.
RUN="docker run --rm --network none --read-only --tmpfs /tmp -e HOME=/tmp -e DIGEST=$DIGEST -e ATR_COMMIT=$HEAD -e SOURCE_DATE_EPOCH=$EPOCH -v $S/src:/atr:ro -v $GEN:/gen:ro -v $S/out:/out $IMAGE"
t0=$(now)
$RUN sh -c "node /atr/dist/cli.js test /atr/rules --json > /out/atr-test.json; node /gen/gen-oracle.mjs --atr /atr --test-json /out/atr-test.json --image-digest \"\$DIGEST\" --out /out/$TAG.json" 2>> "$LOG"
echo "oracle_s=$(( $(now) - t0 ))" >> "$LOG"
t0=$(now)
$RUN sh -c "node /gen/gen-oracle.mjs --heldout --atr /atr --image-digest \"\$DIGEST\" --out /out/heldout-$TAG.json" 2>> "$LOG"
echo "heldout_s=$(( $(now) - t0 ))" >> "$LOG"

# 5. Copy the two files into the corpus.
mkdir -p "$ATR/oracle"
cp "$S/out/$TAG.json" "$S/out/heldout-$TAG.json" "$ATR/oracle/"
echo "wrote third_party/atr/oracle/$TAG.json and heldout-$TAG.json; log $LOG" >&2
