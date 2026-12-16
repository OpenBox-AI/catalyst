#!/usr/bin/env bash
# Run one share of the race-enabled Go test suite, so CI can spread it across
# runners. cmd/openbox's tests share package-level test seams and run one at a
# time, which makes that package alone take as long as all the others together.
#
#   scripts/go-test-shard.sh cli  INDEX COUNT   every COUNT-th top-level test of cmd/openbox
#   scripts/go-test-shard.sh rest INDEX COUNT   every COUNT-th other package
#
# INDEX counts from 1. The shares are worked out from the current tree each
# run, so a new test or package always lands in exactly one of them.
set -euo pipefail
group="${1:?usage: go-test-shard.sh cli|rest INDEX COUNT}"
index="${2:?shard index, from 1}"
count="${3:?shard count}"
if ! [[ "$index" =~ ^[0-9]+$ && "$count" =~ ^[0-9]+$ ]] || ((index < 1 || index > count)); then
  echo "shard index must be between 1 and the shard count" >&2
  exit 2
fi
cd "$(git rev-parse --show-toplevel)"

# -race matters: the spool, the liveness registry and the findings cursor are
# all concurrently-written files with existing race tests. No -short: the
# tests that exec the real built binary pin the hook contract (exit 0, empty
# stdout).
#
# -count=1 is a CORRECTNESS flag, not a speed knob. A test's own file reads
# are tracked by the test cache; a CHILD PROCESS's are not, because they never
# reach the test log. internal/depguard's conformance closure guard shells out
# to `go list`, so a cached result could pass while the closure has changed.
flags=(-race -count=1 -timeout 30m)
cli=$(go list ./cmd/openbox)

case "$group" in
  cli)
    # Listing builds the same race test binary the run below reuses.
    # Benchmarks only run with -bench, so they are left out.
    mapfile -t names < <(go test "${flags[@]}" -list . "$cli" | grep -E '^(Test|Example|Fuzz)' | sort)
    ((${#names[@]} > 0)) || { echo "no tests listed in $cli" >&2; exit 1; }
    mine=()
    for i in "${!names[@]}"; do
      if ((i % count == index - 1)); then mine+=("${names[$i]}"); fi
    done
    echo "cmd/openbox shard $index of $count: ${#mine[@]} of ${#names[@]} tests"
    ((${#mine[@]} > 0)) || exit 0
    pattern="^($(IFS='|'; echo "${mine[*]}"))\$"
    go test "${flags[@]}" -run "$pattern" "$cli"
    ;;
  rest)
    mapfile -t pkgs < <(go list ./... | grep -Fxv "$cli" | sort)
    mine=()
    for i in "${!pkgs[@]}"; do
      if ((i % count == index - 1)); then mine+=("${pkgs[$i]}"); fi
    done
    echo "package shard $index of $count: ${#mine[@]} of ${#pkgs[@]} packages"
    ((${#mine[@]} > 0)) || exit 0
    go test "${flags[@]}" -p 2 "${mine[@]}"
    ;;
  *)
    echo "unknown group $group: want cli or rest" >&2
    exit 2
    ;;
esac
