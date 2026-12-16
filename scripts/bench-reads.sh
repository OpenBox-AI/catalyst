#!/usr/bin/env bash
# bench-reads.sh: p50/p95 (ms) of the read verbs against this machine's history.
# Times the `openbox` first on PATH. Usage: scripts/bench-reads.sh [runs]
set -euo pipefail
runs=${1:-20}
ref=$(openbox session list --json 2>/dev/null | perl -ne 'if (/"session_ref":"(sref1_[0-9a-f]+)"/) { print $1; exit }' || true)
now_ms() { perl -MTime::HiRes=time -e 'printf "%.1f\n", time*1000'; }
bench() {
	local label=$1; shift; local s=() i a b
	for ((i = 0; i < runs; i++)); do a=$(now_ms); "$@" >/dev/null 2>&1 || { echo "$label failed" >&2; return 0; }; b=$(now_ms); s+=("$(perl -e "printf '%.1f', $b - $a")"); done
	printf '%s\n' "${s[@]}" | sort -n | perl -e 'my @s=map{chomp;$_}<STDIN>; my $p=sub{$s[int($_[0]*(@s-1)+0.5)]}; printf "%-32s %8.1f %8.1f\n",$ARGV[0],$p->(0.5),$p->(0.95)' "$label"
}
printf '# %s, %s runs, %s\n%-32s %8s %8s\n' "$(command -v openbox)" "$runs" "$(date -u +%FT%TZ)" case p50_ms p95_ms
bench "version (start-up)" openbox version
for m in "" --no-ingest; do
	bench "session list $m" openbox session list --json $m
	bench "today $m" openbox today --json $m
	bench "review $m" openbox review --json $m
	bench "status --summary $m" openbox status --summary --json $m
	bench "attention $m" openbox attention --json $m
	[ -z "$ref" ] || bench "timeline list $m" openbox timeline --json --session-ref "$ref" --from-end $m
done
bench "search" sh -c "echo '{\"text\":\"main.go\"}' | openbox search --json --query-stdin"
bench "finops summary" sh -c "echo '{}' | openbox finops summary --json --query-stdin"
