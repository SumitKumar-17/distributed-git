#!/usr/bin/env bash
# Clean benchmark run: refuses to start on a busy machine, runs the quick matrix,
# the replica scaling study and the group commit ablation in order (plus the full
# profiles with --full), validates every result file and prints their paths.
#
# Usage: benchmarks/run_clean.sh [--wait] [--full] [--out DIR] [--max-load N] [--only STEPS] [--bench-args ARGS]
#   --wait      if the 1 minute load average is not below the limit, poll for up
#               to 20 minutes instead of refusing at once
#   --full      after the quick runs also run the full profiles (long, hours)
#   --out DIR   results directory (default benchmarks/results)
#   --max-load  start threshold for the 1 minute load average (default 2)
#   --only      comma list of steps to run: quick-matrix, scaling-quick, groupcommit-quick,
#               full-matrix, scaling-full, groupcommit-full (default: the quick ones)
#   --bench-args  extra flags appended to every bench invocation (smoke tests only)
#
# Exit codes: 0 all valid and clean, 1 refused or a run or validation failed,
# 3 all valid but at least one run was exploratory (load above 4 during the run).
set -u

here=$(cd "$(dirname "$0")" && pwd)
root=$(cd "$here/.." && pwd)
cd "$root" || exit 1

wait=0 full=0 out=benchmarks/results maxload=2 only='' extra=''
while [ $# -gt 0 ]; do
	case "$1" in
	--wait) wait=1 ;;
	--full) full=1 ;;
	--out) out=${2:?--out needs a directory}; shift ;;
	--max-load) maxload=${2:?--max-load needs a number}; shift ;;
	--only) only=${2:?--only needs a list}; shift ;;
	--bench-args) extra=${2:?--bench-args needs flags}; shift ;;
	-h | --help) sed -n '2,17p' "$0" | sed 's/^# \{0,1\}//'; exit 0 ;;
	*) echo "unknown option: $1" >&2; exit 1 ;;
	esac
	shift
done

load() { cut -d' ' -f1 /proc/loadavg; }
below() { awk -v l="$1" -v m="$2" 'BEGIN { exit !(l < m) }'; }
above() { awk -v l="$1" -v m="$2" 'BEGIN { exit !(l > m) }'; }

start_load=$(load)
if ! below "$start_load" "$maxload"; then
	if [ "$wait" -eq 0 ]; then
		echo "refusing to start: 1 minute load average is $start_load, need below $maxload (use --wait to wait up to 20 minutes)" >&2
		exit 1
	fi
	deadline=$(($(date +%s) + 1200))
	while ! below "$start_load" "$maxload"; do
		if [ "$(date +%s)" -ge "$deadline" ]; then
			echo "gave up after 20 minutes: load average still $start_load, need below $maxload" >&2
			exit 1
		fi
		echo "waiting for load below $maxload (now $start_load)" >&2
		sleep 15
		start_load=$(load)
	done
fi

mkdir -p "$out" benchmarks/.work
ts=$(date -u +%Y%m%dT%H%M%SZ)
bin=benchmarks/.work/bench-bin
log=benchmarks/.work/run_clean-$ts.log
echo "load at start: $start_load" | tee "$log"
go build -o "$bin" ./benchmarks/cmd/bench || exit 1

files=()
status=0
exploratory=0

# step NAME ARGS...: run the bench binary, find the file it wrote, validate it.
step() {
	local name=$1
	shift
	if [ -n "$only" ] && ! [[ ",$only," == *",$name,"* ]]; then return; fi
	local before nlog
	before=$(load)
	nlog=$(wc -l <"$log")
	echo "== $name (load $before): $*" | tee -a "$log"
	# shellcheck disable=SC2086
	"$bin" -out "$out" "$@" $extra 2>&1 | tee -a "$log" | grep -E "^(wrote|run is PARTIAL|bench:)" >&2
	local rc=${PIPESTATUS[0]}
	local f
	f=$(tail -n +"$((nlog + 1))" "$log" | grep "^wrote " | tail -1 | sed 's/^wrote //')
	if [ "$rc" -ne 0 ] || [ -z "$f" ]; then
		echo "FAILED: $name exited with $rc" | tee -a "$log" >&2
		status=1
		[ -n "$f" ] && files+=("$f")
		return
	fi
	files+=("$f")
	if ! "$bin" -validate "$f" | tee -a "$log"; then
		status=1
	fi
	grep -q '"exploratory_contended": true' "$f" && exploratory=1
}

step quick-matrix -profile quick -sim-replica-latency 5ms -sim-s3-latency 5ms
step scaling-quick -experiment scaling -profile quick
step groupcommit-quick -experiment groupcommit -profile quick
if [ "$full" -eq 1 ] || [ -n "$only" ]; then
	step full-matrix -profile full -sim-replica-latency 5ms,20ms -sim-s3-latency 10ms,30ms
	step scaling-full -experiment scaling -profile full -scale-sync-latency 5ms
	step groupcommit-full -experiment groupcommit -profile full
fi

end_load=$(load)
manifest=$out/clean-run-$ts.manifest.json
{
	printf '{\n  "started_at_utc": "%s",\n  "loadavg_1m_at_start": %s,\n  "loadavg_1m_at_end": %s,\n  "full_profiles": %s,\n  "results": [' "$ts" "$start_load" "$end_load" "$([ "$full" -eq 1 ] && echo true || echo false)"
	sep=""
	for f in "${files[@]}"; do
		printf '%s\n    "%s"' "$sep" "$f"
		sep=","
	done
	printf '\n  ]\n}\n'
} >"$manifest"

echo
echo "load at start: $start_load, at end: $end_load"
echo "result files:"
for f in "${files[@]}"; do echo "  $f"; done
echo "  $manifest"
echo "log: $log"
if above "$end_load" 4; then exploratory=1; fi
if [ "$status" -ne 0 ]; then
	echo "SOME RUNS FAILED VALIDATION OR EXECUTION" >&2
	exit 1
fi
if [ "$exploratory" -eq 1 ]; then
	echo "EXPLORATORY: load rose above 4 during the run, do not present these numbers as clean" >&2
	exit 3
fi
echo "all results valid and clean"
