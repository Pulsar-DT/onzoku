#!/bin/sh
# Onzoku scanner worker-pool benchmark — companion to docs/conformance/
# m1-pass.sh. Compares scan wall time across ONZOKU_SCAN_WORKERS values on
# the same library:
#
#   sh test/scan-bench.sh [LIBRARY]
#
# Method (per worker count, per iteration):
#   - fresh throwaway data dir (never touches a real $ONZOKU_DATA)
#   - boot the server: the first-boot auto-scan runs and is DISCARDED,
#     but it warms the page cache and the DB for the measured scan
#   - explicit startScan, timed from the scan row's started_at /
#     finished_at (nanosecond precision in SQLite — no poll jitter)
#   - process CPU time (utime+stime from /proc/PID/stat) across the
#     measured scan: cpu/wall > 1 proves the parse phase actually
#     parallelizes; the wall-time floor is the serial walk + commit
#     (single-writer) work — Amdahl, not a bug
#
# Wall times discard the first BENCH_WARMUP iterations per worker
# count and report median + min of the rest.
#
# The scanner's worker pool has existed since M1 (spec §5.1.3); this
# harness is the scaling curve + parallelism proof for it.
#
# Environment:
#   BENCH_LIB      library dir               (default: $HOME/Music)
#   BENCH_PORT     server port               (default 4600)
#   BENCH_WORKERS  worker counts to sweep    (default "1 2 4 8")
#   BENCH_ITERS    iterations per count      (default 7)
#   BENCH_WARMUP   iterations discarded      (default 2)
#
# Dependencies: go (builds with -tags sqlite_fts5), curl, jq, python3
# (sqlite3 module), coreutils.

set -u

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$SCRIPT_DIR/.." && pwd)

LIB="${1:-${BENCH_LIB:-$HOME/Music}}"
PORT="${BENCH_PORT:-4600}"
WORKERS="${BENCH_WORKERS:-1 2 4 8}"
ITERS="${BENCH_ITERS:-7}"
WARMUP="${BENCH_WARMUP:-2}"
URL="http://localhost:$PORT"
MKEY="0123456789abcdef0123456789abcdef"
V="1.16.1"
C="onzoku-bench"
U="admin"
P="password"
CLK_TCK=$(getconf CLK_TCK 2>/dev/null || echo 100)

die() {
	echo "scan-bench: $*" >&2
	exit 1
}

for tool in go curl jq python3; do
	command -v "$tool" >/dev/null 2>&1 || die "missing dependency: $tool"
done
python3 -c 'import sqlite3' 2>/dev/null || die "python3 sqlite3 module missing"
[ -d "$LIB" ] || die "library dir not found: $LIB"

AUDIO_COUNT=$(find "$LIB" -type f 2>/dev/null | grep -ciE '\.(flac|mp3|ogg|opus|m4a|aac|wav|aiff|ape|wv|dsf)$')
[ "$AUDIO_COUNT" -gt 0 ] || die "no supported audio files under $LIB"

WORK=$(mktemp -d /tmp/opencode/onzoku-scan-bench.XXXXXX)
SRV_PID=""

cleanup() {
	if [ -n "${SRV_PID:-}" ] && kill -0 "$SRV_PID" 2>/dev/null; then
		kill -9 "$SRV_PID" 2>/dev/null
		wait "$SRV_PID" 2>/dev/null
	fi
	rm -rf "$WORK"
}
trap cleanup EXIT

echo "building onzoku (sqlite_fts5)..."
(cd "$REPO" && go build -tags sqlite_fts5 -o "$WORK/onzoku" ./cmd/main) || die "build failed"

# --- preflight: port free ---
if curl -s --max-time 1 --get "$URL/rest/ping.view" -d "c=$C" -d "v=$V" -d "f=json" 2>/dev/null | grep -q 'subsonic-response'; then
	die "port $PORT already serving; set BENCH_PORT"
fi

# --- server lifecycle ---
start_server() { # $1 data-dir $2 logfile $3 workers
	ONZOKU_PORT="$PORT" ONZOKU_MASTER_KEY="$MKEY" ONZOKU_DATA="$1" ONZOKU_LIBRARIES="$LIB" \
		ONZOKU_SCAN_WORKERS="$3" "$WORK/onzoku" >>"$2" 2>&1 &
	SRV_PID=$!
}

stop_server() {
	kill -TERM "$SRV_PID" 2>/dev/null
	wait "$SRV_PID" 2>/dev/null
	SRV_PID=""
}

wait_ping() {
	# NOTE: unique loop var (wp_n) — POSIX sh has no local vars; helpers
	# must not clobber the caller's counters.
	wp_n=0
	while [ $wp_n -lt 100 ]; do
		out=$(curl -s --get "$URL/rest/ping.view" -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" 2>/dev/null)
		case $out in *'"status":"ok"'*) return 0 ;; esac
		wp_n=$((wp_n + 1)); sleep 0.1
	done
	return 1
}

api() {
	ep=$1; shift
	curl -sS --get "$URL/rest/$ep.view" \
		-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" "$@"
}

# wait_done <seconds> — polls getScanStatus until scanning=false
wait_done() {
	wd_n=0
	max=$(( $1 * 10 ))
	while [ $wd_n -lt $max ]; do
		st=$(api getScanStatus 2>/dev/null || true)
		sc=$(printf '%s' "$st" | jq -r '.["subsonic-response"].scanStatus.scanning | if . == null then "n/a" else tostring end')
		if [ "$sc" = "false" ]; then
			return 0
		fi
		wd_n=$((wd_n + 1)); sleep 0.1
	done
	return 1
}

# cpu_ticks <pid> — utime+stime in clock ticks (comm is "onzoku", no spaces)
cpu_ticks() {
	awk '{print $14 + $15}' "/proc/$1/stat" 2>/dev/null || echo 0
}

# scan_wall_ms <db> — latest scan row, finished_at - started_at in ms
scan_wall_ms() {
	python3 - "$1" <<'PY'
import re, sqlite3, sys
from datetime import datetime

def p(ts):
    # '2026-11-03 04:57:28.158988325+08:00' (Go time.Time, ns precision)
    m = re.match(r'(.+?)\.(\d+)([+-]\d\d:\d\d)$', ts)
    if m:
        ts = m.group(1) + '.' + m.group(2)[:6] + m.group(3)
    return datetime.fromisoformat(ts)

con = sqlite3.connect("file:%s?mode=ro&busy_timeout=5000" % sys.argv[1], uri=True)
row = con.execute("select started_at, finished_at, status from scan order by id desc limit 1").fetchone()
if row is None or row[2] != "complete" or not row[1]:
    print("0")
else:
    print(int((p(row[1]) - p(row[0])).total_seconds() * 1000))
PY
}

median() {
	sort -n | awk '{a[NR]=$1} END {if (NR==0) print "n/a"; else if (NR%2) print a[(NR+1)/2]; else print (a[NR/2]+a[NR/2+1])/2}'
}
min_of() {
	sort -n | head -1
}

# =====================================================================
echo ""
echo "scan-bench: lib=$LIB audio=$AUDIO_COUNT workers=[$WORKERS] iters=$ITERS warmup=$WARMUP port=$PORT"
echo "note: wall times discard the first $WARMUP iterations per worker count (median/min of the rest)"
printf '%-8s %14s %14s %12s %12s %12s %10s %10s\n' workers wall_med_ms wall_min_ms walk_med_ms parse_med_ms commit_med_ms cpu/wall speedup_vs_1

base_med=""
for w in $WORKERS; do
	walls=""
	cpus=""
	walks=""
	parses=""
	commits=""
	i=1
	while [ $i -le $ITERS ]; do
		DATA="$WORK/data-$w-$i"
		LOG="$WORK/srv-$w-$i.log"
		mkdir -p "$DATA"
		start_server "$DATA" "$LOG" "$w"
		ok=1
		if ! wait_ping; then
			echo "  (w=$w i=$i) boot failed; see $LOG"
			ok=0
		else
			# Discard the first-boot auto-scan (warms cache + DB). It
			# must complete: startScan is single-flight and would
			# return the running scan's id.
			if wait_done 300; then
				t0=$(cpu_ticks "$SRV_PID")
				api startScan >/dev/null 2>&1
				if wait_done 300; then
					t1=$(cpu_ticks "$SRV_PID")
					wall=$(scan_wall_ms "$DATA/onzoku.db")
					if [ "${wall:-0}" -gt 0 ] 2>/dev/null; then
						cpu=$(( (t1 - t0) * 1000 / CLK_TCK ))
						walls="$walls
$wall"
						cpus="$cpus
$cpu"
						# phase breakdown of the measured scan (the
						# second 'scan complete' line; the first is
						# the discarded auto-scan)
						phase=$(grep 'scan complete' "$LOG" | tail -1)
						walks="$walks
$(printf '%s' "$phase" | grep -o 'walk_ms=[0-9]*' | cut -d= -f2)"
						parses="$parses
$(printf '%s' "$phase" | grep -o 'parse_ms=[0-9]*' | cut -d= -f2)"
						commits="$commits
$(printf '%s' "$phase" | grep -o 'commit_ms=[0-9]*' | cut -d= -f2)"
					else
						echo "  (w=$w i=$i) no complete scan row; see $LOG"
						ok=0
					fi
				else
					echo "  (w=$w i=$i) measured scan timed out; see $LOG"
					ok=0
				fi
			else
				echo "  (w=$w i=$i) auto-scan timed out; see $LOG"
				ok=0
			fi
		fi
		stop_server
		rm -rf "$DATA"
		if [ $ok -eq 1 ]; then
			printf '  w=%-3s i=%d ok\n' "$w" "$i"
		fi
		i=$((i + 1))
	done

	n=$(printf '%s\n' "$walls" | grep -c .)
	[ "$n" -gt 0 ] || { printf '%-8s %s\n' "$w" "(no successful iterations)"; continue; }
	# drop warmup
	measured=$(printf '%s\n' "$walls" | grep . | tail -n +"$((WARMUP + 1))")
	if [ -z "$measured" ]; then
		measured=$(printf '%s\n' "$walls" | grep .)
	fi
	cpu_measured=$(printf '%s\n' "$cpus" | grep . | tail -n +"$((WARMUP + 1))")
	if [ -z "$cpu_measured" ]; then
		cpu_measured=$(printf '%s\n' "$cpus" | grep .)
	fi
	walk_measured=$(printf '%s\n' "$walks" | grep . | tail -n +"$((WARMUP + 1))")
	parse_measured=$(printf '%s\n' "$parses" | grep . | tail -n +"$((WARMUP + 1))")
	commit_measured=$(printf '%s\n' "$commits" | grep . | tail -n +"$((WARMUP + 1))")
	wmed=$(printf '%s\n' "$measured" | median)
	wmin=$(printf '%s\n' "$measured" | min_of)
	cmed=$(printf '%s\n' "$cpu_measured" | median)
	walk_med=$(printf '%s\n' "$walk_measured" | median)
	parse_med=$(printf '%s\n' "$parse_measured" | median)
	commit_med=$(printf '%s\n' "$commit_measured" | median)
	ratio=$(awk -v c="$cmed" -v w="$wmed" 'BEGIN {if (w+0 > 0) printf "%.1f", c/w; else print "n/a"}')
	# Headline vs: speedup of this worker count's wall median against the
	# single-threaded baseline (the first worker count measured).
	if [ -z "$base_med" ]; then
		base_med="$wmed"
	fi
	speedup=$(awk -v c="$wmed" -v b="$base_med" 'BEGIN {if (b+0 > 0 && c+0 > 0) printf "%.2fx", b/c; else print "n/a"}')
	printf '%-8s %14s %14s %12s %12s %12s %10s %10s\n' \
		"$w" "$wmed" "$wmin" "$walk_med" "$parse_med" "$commit_med" "$ratio" "$speedup"
done

echo ""
echo "interpretation (columns in ms; parse includes commit):"
echo "  - wall_med   total scan wall (scan row started_at -> finished_at)"
echo "  - walk_med   serial walk + manifest phase (never parallelized)"
echo "  - commit_med serial single-writer batched commits (spec-locked"
echo "               ~50/tx); this is the scaling floor for full scans."
echo "  - cpu/wall>1 proves the parse phase parallelizes; its parallel"
echo "    share is (parse_med - commit_med)."
echo "  - rescan (non-empty DB) commits cost ~2x a first scan: upserts"
echo "    hit existing rows + FTS churn. M2's incremental skip"
echo "    ((path,mtime,size)) removes that work entirely."
