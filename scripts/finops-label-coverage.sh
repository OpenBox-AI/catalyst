#!/usr/bin/env bash
# finops-label-coverage.sh: how much FinOps work is unlabelled, for one window and timezone.
#
# Read-only: it runs only `openbox finops status|summary|items --json` and writes nothing.
# (A summary or items read may start the FinOps worker in the background, exactly as opening
# the desktop's FinOps screen does.) Uses the `openbox` first on PATH, and jq.
#
# The window ends yesterday by default, so sessions still running add nothing to it. The
# FinOps queue is rarely empty while agents work, so the script reports anyway and prints
# pending_jobs and pending_collections beside the shares; use the same rule for every run
# you compare. --require-idle restores the strict gate: exit 3 while anything is queued.
#
# Usage: scripts/finops-label-coverage.sh [--start YYYY-MM-DD] [--end YYYY-MM-DD] [--tz ZONE] [--json] [--require-idle]
#   --start  first day of the window, inclusive (default: 29 days before --end), or an
#            RFC 3339 time such as 2026-11-21T00:00:00+07:00
#   --end    last day of the window, inclusive (default: yesterday in --tz), or an RFC 3339
#            time, exclusive. Use times when FinOps history is younger than a day.
#   --tz     IANA timezone for day boundaries (default: Asia/Saigon)
#   --json   print one JSON line instead of the table
# Re-run with the same --start/--end/--tz to compare before and after.
#
# Shares (all of the coding usage OpenBox counts; uncertain and session-aggregate usage, such
# as Codex per-session rollups, is reported on its own lines and excluded from the others):
#   activity unlabelled   cost outside investigate/implement/test/document/review/rework
#   general/uncategorized tasks and cost whose type is unknown, other ("General") or empty
#   unassigned            coding records and cost with no task
set -euo pipefail

tz=Asia/Saigon start="" end="" as_json=0 require_idle=0
while [ $# -gt 0 ]; do
	case $1 in
	--start) start=$2; shift 2 ;;
	--end) end=$2; shift 2 ;;
	--tz) tz=$2; shift 2 ;;
	--json) as_json=1; shift ;;
	--require-idle) require_idle=1; shift ;;
	-h | --help) sed -n '2,26p' "$0"; exit 0 ;;
	*) echo "unknown argument: $1" >&2; exit 2 ;;
	esac
done
command -v jq >/dev/null || { echo "jq is required" >&2; exit 2; }
command -v openbox >/dev/null || { echo "openbox is not on PATH" >&2; exit 2; }

# day_shift DAY N: DAY moved by N days (BSD or GNU date).
day_shift() {
	date -j -v"${2}"d -f %Y-%m-%d "$1" +%Y-%m-%d 2>/dev/null || date -d "$1 $2 days" +%Y-%m-%d
}
# midnight DAY: RFC 3339 for 00:00 of DAY in $tz, with that day's own offset.
midnight() {
	local o
	o=$(TZ=$tz date -j -f '%Y-%m-%d %H:%M:%S' "$1 00:00:00" +%z 2>/dev/null || TZ=$tz date -d "$1 00:00:00" +%z)
	printf '%sT00:00:00%s:%s' "$1" "${o:0:3}" "${o:3:2}"
}
[ -n "$end" ] || end=$(day_shift "$(TZ=$tz date +%Y-%m-%d)" -1)
[ -n "$start" ] || start=$(day_shift "${end%%T*}" -29)
# A bare day is midnight in $tz (the end day is inclusive); a time is used as given.
case $start in *T*) from=$start ;; *) from=$(midnight "$start") ;; esac
case $end in *T*) until=$end ;; *) until=$(midnight "$(day_shift "$end" +1)") ;; esac

status=$(openbox finops status --json)
jobs=$(jq -r '.data.pending_jobs // 0' <<<"$status")
collections=$(jq -r '.data.pending_collections // 0' <<<"$status")
earliest=$(jq -r '.data.earliest_available // "unknown"' <<<"$status")
if [ "$require_idle" = 1 ] && { [ "$jobs" != 0 ] || [ "$collections" != 0 ]; }; then
	echo "FinOps is still working: pending_jobs=$jobs pending_collections=$collections." >&2
	echo "Numbers taken now could move. Wait a few minutes and run again, or drop --require-idle." >&2
	exit 3
fi

query() { jq -cn --arg s "$from" --arg e "$until" --arg tz "$tz" "{start:\$s,end:\$e,timezone:\$tz} + $1"; }
summary_by() { query "{group_by:\"$1\"}" | openbox finops summary --json --query-stdin; }
by_activity=$(summary_by activity)
by_type=$(summary_by work_type)

# Every task with usage in the window, paged 500 at a time.
items='[]' offset=0
while :; do
	page=$(query "{limit:500,offset:$offset}" | openbox finops items --json --query-stdin)
	items=$(jq -c --argjson acc "$items" '$acc + .data.items' <<<"$page")
	total=$(jq -r '.data.total' <<<"$page")
	offset=$((offset + 500))
	[ "$offset" -lt "$total" ] || break
done

out=$(jq -n --arg start "$start" --arg end "$end" --arg tz "$tz" --argjson jobs "$jobs" --argjson collections "$collections" --arg earliest "$earliest" \
	--argjson a "$by_activity" --argjson t "$by_type" --argjson items "$items" '
	def bp(n; d): if d > 0 then (n * 10000 / d | floor) else null end;
	def cost(gs): [gs[].totals.estimated_usd_nanos] | add // 0;
	def units(gs): [gs[].totals.units] | add // 0;
	def counts: {units: .totals.units, estimated_usd_nanos: .totals.estimated_usd_nanos};
	["investigate","implement","test","document","review","rework"] as $labelled
	| ["unknown","other",""] as $general
	| $a.data as $sa | $t.data as $st
	| ($sa.groups | map(select(.key as $k | $labelled | index($k) | not))) as $unl
	| ($st.groups | map(select(.key as $k | $general | index($k)))) as $gen
	| ($items | map(select(.type as $k | $general | index($k)))) as $gitems
	| ($sa.coding.units + $sa.uncertain.units + $sa.session_aggregates.units) as $all_units
	| ($sa.coding.estimated_usd_nanos + $sa.uncertain.estimated_usd_nanos + $sa.session_aggregates.estimated_usd_nanos) as $all_cost
	| {
		window: {start: $start, end: $end, timezone: $tz},
		measured_at: (now | todate), queue: {pending_jobs: $jobs, pending_collections: $collections}, history_starts: $earliest,
		coding: {units: $sa.coding.units, estimated_usd_nanos: $sa.coding.estimated_usd_nanos, unpriced_units: $sa.coding.unpriced_units},
		activity_unlabelled: {cost_bp: bp(cost($unl); cost($sa.groups)), units_bp: bp(units($unl); units($sa.groups)),
			by_key: ($unl | map({(.key): counts}) | add // {})},
		general_uncategorized: {cost_bp: bp(cost($gen); cost($st.groups)), units_bp: bp(units($gen); units($st.groups)),
			tasks: ($gitems | length), tasks_total: ($items | length), tasks_bp: bp($gitems | length; $items | length),
			tasks_by_title_source: ($gitems | group_by(.title_source // "") | map({(.[0].title_source // "" | if . == "" then "named_or_legacy" else . end): length}) | add // {}),
			by_key: ($gen | map({(if .key == "" then "empty" else .key end): counts}) | add // {})},
		unassigned: {units_bp: bp($sa.unassigned.units; $sa.coding.units), cost_bp: bp($sa.unassigned.estimated_usd_nanos; $sa.coding.estimated_usd_nanos),
			units: $sa.unassigned.units},
		uncertain: {units_bp: bp($sa.uncertain.units; $all_units), cost_bp: bp($sa.uncertain.estimated_usd_nanos; $all_cost), units: $sa.uncertain.units},
		session_aggregates: {units_bp: bp($sa.session_aggregates.units; $all_units), cost_bp: bp($sa.session_aggregates.estimated_usd_nanos; $all_cost), units: $sa.session_aggregates.units},
		partial: ($sa.partial or $st.partial), earliest_available: $sa.earliest_available
	}')

if [ "$as_json" = 1 ]; then
	jq -c . <<<"$out"
	exit 0
fi
jq -r '
	def pct: if . == null then "n/a" else ((. / 100 * 100 | floor) / 100 | tostring) + "%" end;
	"FinOps label coverage, \(.window.start) to \(.window.end) (\(.window.timezone)), measured \(.measured_at)",
	"  FinOps queue at measurement: pending_jobs=\(.queue.pending_jobs) pending_collections=\(.queue.pending_collections); history starts \(.history_starts)",
	(if .coding.units == 0 then "  NO coding records in this window: check it overlaps the history start above (use --start/--end times)." else empty end),
	"  coding records: \(.coding.units) (unpriced \(.coding.unpriced_units))\(if .partial then "; history partial, earliest \(.earliest_available)" else "" end)",
	"",
	"  activity unlabelled      cost \(.activity_unlabelled.cost_bp | pct)   records \(.activity_unlabelled.units_bp | pct)",
	"  general/uncategorized    cost \(.general_uncategorized.cost_bp | pct)   records \(.general_uncategorized.units_bp | pct)   tasks \(.general_uncategorized.tasks)/\(.general_uncategorized.tasks_total) (\(.general_uncategorized.tasks_bp | pct))",
	"  unassigned               cost \(.unassigned.cost_bp | pct)   records \(.unassigned.units_bp | pct) (\(.unassigned.units))",
	"",
	"  reported apart (not in the shares above):",
	"  uncertain                cost \(.uncertain.cost_bp | pct)   records \(.uncertain.units_bp | pct) (\(.uncertain.units))",
	"  session aggregates       cost \(.session_aggregates.cost_bp | pct)   records \(.session_aggregates.units_bp | pct) (\(.session_aggregates.units))",
	"",
	"  unlabelled activity by key: \(.activity_unlabelled.by_key | to_entries | map("\(.key)=\(.value.units)") | join(" "))",
	"  general type by key:        \(.general_uncategorized.by_key | to_entries | map("\(.key)=\(.value.units)") | join(" "))",
	"  general tasks by title:     \(.general_uncategorized.tasks_by_title_source | to_entries | map("\(.key)=\(.value)") | join(" "))"
' <<<"$out"
printf '\nRepeat with: scripts/finops-label-coverage.sh --start %s --end %s --tz %s\n' "$start" "$end" "$tz"
