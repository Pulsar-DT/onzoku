#!/bin/sh
# Onzoku M2 scanner conformance harness — Postgres leg (tech-spec delta
# v1.5). Same phases and the same exact assertions as m2-pass.sh, but
# the server runs on ONZOKU_DB=postgres and dbq() goes through psql.
#
#   sh docs/conformance/m2-pass-pg.sh
#
# Phases:
#   1. fixture library: first scan (16 work items) ->
#        cover chain v2: embedded beats folder art (Album One),
#        canonical + 120/220/384 tiers materialized, tiered serving
#        via getCoverArt?size=;
#        CAA fill (delta v1.47): the fill is a single request per
#        album, GET {base}/{mbid}/front (the real CAA surface —
#        200 image bytes, honest 404 when the release has no front
#        cover). Album Two (mbz id, no local art) <- a local mock CAA
#        server (ONZOKU_CAA_BASE) serving /{mbid}/front; cover_source='caa'.
#        Best Of (second mbz id, no local art) <- mock 404: stays
#        cover_source='' (honest absence, no invented cover). The
#        mock's request log pins the URL shape: requests hit
#        /{mbid}/front, never the bare JSON release endpoint.
#        CAA never overwrites the local Album One.
#      then incremental work items, one rescan each:
#        unambiguous move (size+mtime, unique candidate) -> 1 item,
#        ID preserved;
#        ambiguous move, gone side has no stored hash -> path-order
#        fallback (1 move + 1 add), hashes persisted;
#        ambiguous move, gone side has stored hash -> content-hash
#        tiebreak pairs the content-identical twin (not path order);
#        .lrc sidecar appear -> lyrics item + sidecar source entry;
#        .lrc edit -> item, text updated; .lrc disappear -> item,
#        back to [];
#      final clean rescan -> 0 work items (single-open principle).
#   2. multi-library: two libraries scanned independently (per-library
#      scan rows); deleting one library's album removes only its rows
#      (per-library keep sets), the other library is untouched.
#   3. inotify (ONZOKU_INOTIFY=1): filesystem changes trigger an
#      automatic rescan (2 s debounce coalesces both events into one
#      scan row), no startScan call.
#
# Kill-mid-scan resume semantics are pinned by m1-pass.sh /
# m1-pass-pg.sh phase A (both engines); m2 does not repeat them.
#
# Differences from m2-pass.sh (the SQLite leg):
#   - dbq() runs psql inside the PG container (docker exec ... psql),
#     so the host needs docker, not a psql client.
#   - The test database (M2P_PG_DB) is dropped and recreated before
#     every phase; the server's own Migrate builds the schema.
#   - Exact lyrics JSON goes through dbqf (SQL file) and compares
#     lyrics::text against a plain SQL string: jsonb ::text escapes
#     newlines as literal \n sequences, puts a space after each
#     colon/comma, and orders keys short-key-first.
#
# Dependencies: go (builds with -tags sqlite_fts5), curl, jq, cmp, dd,
# python3 (CAA mock), docker, a running postgres:16 (docker-compose.yml
# or the onzoku-pg container), coreutils.
#
# Environment:
#   M2P_PORT         server port               (default 4220)
#   M2P_CAA_PORT     mock CAA server port      (default 4221)
#   M2P_PG_CONTAINER container exposing psql   (default onzoku-pg)
#   M2P_PG_USER      psql superuser            (default onzoku)
#   M2P_PG_HOSTPORT  DSN host                  (default 127.0.0.1:5432)
#   M2P_PG_DB        test database             (default onzoku_m2)
#
# Exit: 0 when every check passed, 1 otherwise. On failure the scratch
# workdir (DB logs) is kept and its path is printed.

set -u

# Serialize conformance runs: at boot some harnesses kill every `onzoku`
# process (pkill -x onzoku), so two runs started at once SIGTERM each
# other's in-flight server (seen 2026-11-13: m5-pass-pg lost 21/47
# checks after a sibling harness killed its server 23 s in). flock
# blocks until the previous run has finished.
exec 200>/tmp/opencode/onzoku-conformance.lock
flock 200

SCRIPT_DIR=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$SCRIPT_DIR/../.." && pwd)
FIX="$REPO/test/data/fixtures"

PORT="${M2P_PORT:-4220}"
CAA_PORT="${M2P_CAA_PORT:-4221}"
URL="http://localhost:$PORT"
CAA_BASE="http://127.0.0.1:$CAA_PORT/"
MBID="64e42c44-7483-4461-a923-d8595b0120d5"
MBID404="00000000-1111-4222-8333-444444444444"
MKEY="0123456789abcdef0123456789abcdef"
V="1.16.1"
C="onzoku-m2-pg"
U="admin"
P="password"

PG_CONTAINER="${M2P_PG_CONTAINER:-onzoku-pg}"
PG_USER="${M2P_PG_USER:-onzoku}"
PG_HOSTPORT="${M2P_PG_HOSTPORT:-127.0.0.1:5432}"
PG_DB="${M2P_PG_DB:-onzoku_m2}"
PG_DSN="postgres://onzoku:onzoku@$PG_HOSTPORT/$PG_DB"

PASS_COUNT=0
FAIL_COUNT=0
SRV_PID=""
CAA_PID=""
WORK=""

pass() { PASS_COUNT=$((PASS_COUNT + 1)); echo "PASS  $1"; }
fail() { FAIL_COUNT=$((FAIL_COUNT + 1)); echo "FAIL  $1  $2"; }
note() { echo "      $*"; }

cleanup() {
	if [ -n "${SRV_PID:-}" ] && kill -0 "$SRV_PID" 2>/dev/null; then
		kill -9 "$SRV_PID" 2>/dev/null
		wait "$SRV_PID" 2>/dev/null
	fi
	if [ -n "${CAA_PID:-}" ] && kill -0 "$CAA_PID" 2>/dev/null; then
		kill "$CAA_PID" 2>/dev/null
		wait "$CAA_PID" 2>/dev/null
	fi
	if [ "$FAIL_COUNT" -eq 0 ] && [ -n "$WORK" ]; then
		rm -rf "$WORK"
		note "workdir removed: $WORK"
	else
		note "workdir kept: $WORK"
	fi
}
trap cleanup EXIT

# --- dependencies ---
for tool in go curl jq python3 cmp dd touch sha256sum docker; do
	if ! command -v "$tool" >/dev/null 2>&1; then
		echo "m2-pass-pg: missing dependency: $tool" >&2
		exit 1
	fi
done
if ! docker ps --format '{{.Names}}' 2>/dev/null | grep -qx "$PG_CONTAINER"; then
	echo "m2-pass-pg: PG container '$PG_CONTAINER' not running (docker compose up -d?)" >&2
	exit 1
fi
[ -d "$FIX" ] || { echo "m2-pass-pg: fixtures missing at $FIX (run test/data/fixtures/generate.sh)" >&2; exit 1; }

# --- scratch space ---
WORK=$(mktemp -d /tmp/opencode/onzoku-m2-pass-pg.XXXXXX)
DATA1="$WORK/data1"
: > "$WORK/dbq.err"

# --- psql access: docker exec into the PG container ---
pgo() { # $1 db $2 sql
	docker exec "$PG_CONTAINER" psql -U "$PG_USER" -d "$1" -At -c "$2"
}

freshdb() { # drop + recreate the test database
	pgo postgres "drop database if exists $PG_DB" >/dev/null 2>&1
	if ! pgo postgres "create database $PG_DB" >/dev/null 2>&1; then
		echo "m2-pass-pg: failed to create database $PG_DB" >&2
		exit 1
	fi
}

# dbq <sql> — one psql read against $PG_DB
dbq() {
	pgo "$PG_DB" "$1"
}

# dbqf <sql-file> — run a SQL file against $PG_DB (psql on stdin);
# stderr is appended to $WORK/dbq.err so SQL errors can't pass silently
# as "no mismatch rows".
dbqf() {
	docker exec -i "$PG_CONTAINER" psql -U "$PG_USER" -d "$PG_DB" -At <"$1" 2>>"$WORK/dbq.err"
}

# --- server lifecycle ---
start_server() { # $1 data-dir $2 lib-env $3 logfile [$4 extra-env...]
	local kv
	for kv in "${@:4}"; do export "$kv"; done
	ONZOKU_DB=postgres ONZOKU_DB_DSN="$PG_DSN" ONZOKU_PORT="$PORT" ONZOKU_MASTER_KEY="$MKEY" \
		ONZOKU_DATA="$1" ONZOKU_LIBRARIES="$2" "$WORK/onzoku" >>"$3" 2>&1 &
	SRV_PID=$!
}

stop_server() { # SIGTERM; exit code in SRV_EXIT
	kill -TERM "$SRV_PID" 2>/dev/null
	wait "$SRV_PID" 2>/dev/null
	SRV_EXIT=$?
	SRV_PID=""
}

wait_ping() {
	i=0
	while [ $i -lt 100 ]; do
		out=$(curl -s --get "$URL/rest/ping.view" -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" 2>/dev/null)
		case $out in *'"status":"ok"'*) return 0 ;; esac
		i=$((i + 1)); sleep 0.1
	done
	return 1
}

# api <endpoint> [k=v ...] -> JSON body (f=json)
api() {
	ep=$1; shift
	curl -sS --get "$URL/rest/$ep.view" \
		-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" "$@"
}

# wait_done <seconds> — polls getScanStatus until scanning=false
wait_done() {
	i=0
	max=$(( $1 * 10 ))
	while [ $i -lt $max ]; do
		st=$(api getScanStatus 2>/dev/null || true)
		sc=$(printf '%s' "$st" | jq -r '.["subsonic-response"].scanStatus.scanning | if . == null then "n/a" else tostring end')
		if [ "$sc" = "false" ]; then
			LAST_ST="$st"
			return 0
		fi
		i=$((i + 1)); sleep 0.1
	done
	LAST_ST="$st"
	return 1
}

# scan_row <n-th-from-top> -> status/total/processed of the newest row
scan_row() {
	dbq "select status || '/' || total || '/' || processed from scan order by id desc limit 1 offset $1"
}

# --- build ---
echo "building onzoku (postgres) + tagset..."
(cd "$REPO" && go build -tags sqlite_fts5 -o "$WORK/onzoku" ./cmd/main \
	&& go build -o "$WORK/tagset" ./test/tools/tagset) || {
	echo "m2-pass-pg: build failed" >&2
	exit 1
}

# Real 64x64 JPEG (stdlib only, deterministic) for the mock CAA server —
# the fixture's cover.jpg is PNG bytes under a .jpg name, so the mock
# can't rely on it for a true jpeg path.
cat > "$WORK/caajpg.go" <<'EOF'
package main

import (
	"image"
	"image/color"
	"image/jpeg"
	"os"
)

func main() {
	m := image.NewRGBA(image.Rect(0, 0, 64, 64))
	for x := 0; x < 64; x++ {
		for y := 0; y < 64; y++ {
			m.SetRGBA(x, y, color.RGBA{uint8(x), uint8(y), 128, 255})
		}
	}
	f, err := os.Create(os.Args[1])
	if err != nil {
		panic(err)
	}
	defer f.Close()
	if err := jpeg.Encode(f, m, nil); err != nil {
		panic(err)
	}
}
EOF
(cd "$WORK" && go run caajpg.go "$WORK/caa-cover.jpg") || {
	echo "m2-pass-pg: caa jpeg generation failed" >&2
	exit 1
}

# --- preflight: ports free ---
for pr in "$PORT" "$CAA_PORT"; do
	if curl -s --max-time 1 "http://localhost:$pr/" >/dev/null 2>&1; then
		echo "m2-pass-pg: port $pr already serving; set M2P_PORT / M2P_CAA_PORT" >&2
		exit 1
	fi
done

# =====================================================================
# Phase 1 — cover chain v2 + CAA fill + incremental work items
# =====================================================================
echo ""
echo "== phase 1: fixture library — covers, CAA, moves, lrc (postgres) =="

LIB="$WORK/lib"
rm -rf "$LIB" "$DATA1"
cp -a "$FIX" "$LIB"
freshdb

# Album Two gets a MusicBrainz release id (CAA fill candidate, §2.6);
# it has no embedded art and no folder art. Best Of gets a second
# release id (delta v1.47: honest-404 candidate — the mock has no
# front cover for it; the album must stay cover_source='').
"$WORK/tagset" "$LIB/album2/track-a.flac" MUSICBRAINZ_ALBUMID="$MBID" >/dev/null
"$WORK/tagset" "$LIB/album2/track-b.ogg" MUSICBRAINZ_ALBUMID="$MBID" >/dev/null
"$WORK/tagset" "$LIB/compilation/track-x.flac" MUSICBRAINZ_ALBUMID="$MBID404" >/dev/null
"$WORK/tagset" "$LIB/compilation/track-y.ogg" MUSICBRAINZ_ALBUMID="$MBID404" >/dev/null

# Mock CAA server (delta v1.47): the real CAA surface,
# GET /{mbid}/front — 200 image bytes for the known release, honest
# 404 for any other release. A request log ($WORK/caa-reqs.log)
# records every path so the harness can pin the URL shape.
cat > "$WORK/caa.py" <<'PY'
import http.server, sys
port = int(sys.argv[1])
mbid = sys.argv[2]
img = open(sys.argv[3], "rb").read()
reqlog = open(sys.argv[4], "a")
class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        reqlog.write(self.path + "\n"); reqlog.flush()
        if self.path == "/" + mbid + "/front":
            self.send_response(200)
            self.send_header("Content-Type", "image/jpeg")
            self.end_headers()
            self.wfile.write(img)
        else:
            self.send_response(404)
            self.end_headers()
    def log_message(self, *a):
        pass
http.server.HTTPServer(("127.0.0.1", port), H).serve_forever()
PY
python3 "$WORK/caa.py" "$CAA_PORT" "$MBID" "$WORK/caa-cover.jpg" "$WORK/caa-reqs.log" &
CAA_PID=$!
# Wait for the mock CAA to actually be listening: python3 startup can
# take a few seconds while the first scan's CAA fill runs within
# milliseconds of boot (a lost race fails the fill, which only
# retries on the next rescan).
i=0
while ! curl -s --max-time 1 "http://127.0.0.1:$CAA_PORT/$MBID/front" >/dev/null 2>&1; do
	i=$((i + 1))
	[ $i -ge 100 ] && { fail "mock CAA" "port $CAA_PORT not listening"; exit 1; }
	sleep 0.1
done

start_server "$DATA1" "$LIB" "$WORK/srv-1.log" "ONZOKU_CAA_BASE=$CAA_BASE"
wait_ping || { fail "phase 1 boot" "ping timeout"; exit 1; }
pass "phase 1 boot (auto-scan on first boot)"

if wait_done 120; then
	pass "first scan completed"
else
	fail "first scan" "timed out: $LAST_ST"
fi
row=$(scan_row 0)
if [ "$row" = "complete/16/16" ]; then
	pass "first scan row: complete/16/16 (15 audio adds + 1 lrc work item)"
else
	fail "first scan row" "$row"
fi

A1ID=$(dbq "select id from album where name='Album One'")
A2ID=$(dbq "select id from album where name='Album Two'")
ARTID=$(dbq "select id from artist where name='Test Artist'")
[ -n "$A1ID" ] && [ -n "$A2ID" ] || { fail "phase 1" "album ids missing"; exit 1; }

# --- cover chain v2: embedded beats folder art; tiers materialized ---
src=$(dbq "select cover_source from album where id='$A1ID'")
if [ "$src" = "embedded" ]; then
	pass "cover chain: Album One cover_source=embedded (beats folder cover.jpg)"
else
	fail "cover chain Album One" "cover_source=$src"
fi
CANON1="$DATA1/art/album/$A1ID.png"
if cmp -s "$FIX/cover.png" "$CANON1"; then
	pass "Album One canonical == source art bytes (verbatim copy)"
else
	fail "Album One canonical" "missing or differs from $CANON1"
fi
tiers=1
for t in 120 220 384; do
	[ -s "${CANON1%.png}.$t.png" ] || { tiers=0; note "tier $t missing"; }
done
if [ "$tiers" = "1" ]; then
	pass "Album One tiers 120/220/384 materialized"
else
	fail "Album One tiers" "not all of 120/220/384 present"
fi

# --- tiered serving: getCoverArt?size= ---
cover_bytes() { # $1 ref [$2 size] -> downloads; prints "code type bytes-path"
	local out="$WORK/cov-$1.bin"
	if [ -n "${2:-}" ]; then
		curl -sS -o "$out" -w '%{http_code} %{content_type}' \
			--get "$URL/rest/getCoverArt.view" -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" \
			-d "id=$1" -d "size=$2"
	else
		curl -sS -o "$out" -w '%{http_code} %{content_type}' \
			--get "$URL/rest/getCoverArt.view" -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" \
			-d "id=$1"
	fi
}
line=$(cover_bytes "al-$A1ID"); out="$WORK/cov-al-$A1ID.bin"
if [ "$line" = "200 image/png" ] && cmp -s "$CANON1" "$out"; then
	pass "getCoverArt (no size): canonical bytes"
else
	fail "getCoverArt canonical" "$line"
fi
line=$(cover_bytes "al-$A1ID" 100); out="$WORK/cov-al-$A1ID.bin"
if [ "$line" = "200 image/png" ] && cmp -s "${CANON1%.png}.120.png" "$out"; then
	pass "getCoverArt size=100: serves the 120 tier"
else
	fail "getCoverArt size=100" "$line"
fi
line=$(cover_bytes "al-$A1ID" 300); out="$WORK/cov-al-$A1ID.bin"
if [ "$line" = "200 image/png" ] && cmp -s "${CANON1%.png}.220.png" "$out"; then
	pass "getCoverArt size=300: serves the 220 tier"
else
	fail "getCoverArt size=300" "$line"
fi
line=$(cover_bytes "al-$A1ID" 500); out="$WORK/cov-al-$A1ID.bin"
if [ "$line" = "200 image/png" ] && cmp -s "${CANON1%.png}.384.png" "$out"; then
	pass "getCoverArt size=500: serves the 384 tier (largest)"
else
	fail "getCoverArt size=500" "$line"
fi
line=$(cover_bytes "ar-$ARTID"); out="$WORK/cov-ar-$ARTID.bin"
if [ "$line" = "200 image/png" ] && cmp -s "$CANON1" "$out"; then
	pass "artist cover: mode over Test Artist's album covers (Album One)"
else
	fail "artist cover" "$line"
fi

# --- CAA fill: Album Two (mbz id, no local art) <- mock CAA ---
i=0
src=$(dbq "select cover_source from album where id='$A2ID'")
while [ "$src" != "caa" ] && [ $i -lt 60 ]; do
	i=$((i + 1)); sleep 0.5
	src=$(dbq "select cover_source from album where id='$A2ID'")
done
if [ "$src" = "caa" ]; then
	pass "CAA fill: Album Two cover_source=caa (background phase after scan)"
else
	fail "CAA fill" "cover_source=$src (want caa)"
fi
CANON2="$DATA1/art/album/$A2ID.jpg"
if cmp -s "$WORK/caa-cover.jpg" "$CANON2" 2>/dev/null; then
	pass "CAA canonical == mock image bytes"
else
	fail "CAA canonical" "missing or differs from $CANON2"
fi
line=$(cover_bytes "al-$A2ID"); out="$WORK/cov-al-$A2ID.bin"
if [ "$line" = "200 image/jpeg" ] && cmp -s "$CANON2" "$out"; then
	pass "getCoverArt Album Two: serves CAA image"
else
	fail "getCoverArt Album Two" "$line"
fi
src=$(dbq "select cover_source from album where id='$A1ID'")
if [ "$src" = "embedded" ]; then
	pass "CAA fill never overwrote the local Album One cover"
else
	fail "CAA overwrite" "Album One cover_source=$src"
fi

# --- delta v1.47: URL shape + honest 404 (Best Of, MBID404) ---
# Wait for the mock's request log to show both /front requests (the
# fill is 1 req/s; both candidates fill within a few seconds).
i=0
reqs=""
while [ $i -lt 60 ]; do
	reqs=$(cat "$WORK/caa-reqs.log" 2>/dev/null || true)
	{ printf '%s\n' "$reqs" | grep -q "^/$MBID/front$" \
		&& printf '%s\n' "$reqs" | grep -q "^/$MBID404/front$"; } && break
	i=$((i + 1)); sleep 0.5
done
if printf '%s\n' "$reqs" | grep -q "^/$MBID/front$"; then
	pass "CAA request shape: GET /{mbid}/front (the real CAA surface)"
else
	fail "CAA request shape" "no /$MBID/front in mock request log: $reqs"
fi
if printf '%s\n' "$reqs" | grep -q "^/$MBID404/front$"; then
	pass "CAA request shape: 404 release queried the same /front endpoint"
else
	fail "CAA 404 request" "no /$MBID404/front in mock request log: $reqs"
fi
if printf '%s\n' "$reqs" | grep -qE "^/$MBID(\?|$)"; then
	fail "CAA no JSON fetch" "bare release endpoint requested (old shape): $reqs"
else
	pass "CAA no JSON fetch: the bare release endpoint is never requested"
fi
A3ID0=$(dbq "select id from album where name='Best Of'")
i=0
src3=$(dbq "select cover_source from album where id='$A3ID0'")
while [ -n "$src3" ] && [ $i -lt 30 ]; do
	i=$((i + 1)); sleep 0.5
	src3=$(dbq "select cover_source from album where id='$A3ID0'")
done
if [ -z "$src3" ]; then
	pass "CAA honest 404: Best Of stays cover_source='' (no invented cover)"
else
	fail "CAA honest 404" "Best Of cover_source=$src3 (want empty)"
fi

# =====================================================================
# 1b — move detection (three rescans)
# =====================================================================
# --- unambiguous move: unique size+mtime candidate ---
mkdir -p "$LIB/moved"
mv "$LIB/album1/track-d.m4a" "$LIB/moved/track-d.m4a"
api startScan >/dev/null 2>&1
if wait_done 60; then
	pass "unambiguous move: rescan completed"
else
	fail "unambiguous move" "timed out: $LAST_ST"
fi
row=$(scan_row 0)
if [ "$row" = "complete/1/1" ]; then
	pass "unambiguous move: 1 work item (move), rest skipped"
else
	fail "unambiguous move row" "$row"
fi
TDID=$(dbq "select id from media_file where path='$LIB/moved/track-d.m4a'")
n=$(dbq "select count(*) from media_file")
if [ -n "$TDID" ] && [ "$n" = "15" ]; then
	pass "unambiguous move: track id + row preserved, count still 15"
else
	fail "unambiguous move" "id=$TDID count=$n"
fi

# --- ambiguous move, gone side has NO stored hash -> path order ---
TFF="$LIB/album1/track-f.wav"
TFID=$(dbq "select id from media_file where path='$TFF'")
cp -p "$TFF" "$LIB/album1/twin1.wav"
cp -p "$TFF" "$LIB/album1/twin2.wav"
rm "$TFF"
api startScan >/dev/null 2>&1
if wait_done 60; then
	pass "ambiguous move (no hash): rescan completed"
else
	fail "ambiguous move (no hash)" "timed out: $LAST_ST"
fi
row=$(scan_row 0)
if [ "$row" = "complete/2/2" ]; then
	pass "ambiguous move (no hash): 2 work items (1 move + 1 add)"
else
	fail "ambiguous move (no hash) row" "$row"
fi
p=$(dbq "select path from media_file where id='$TFID'")
n=$(dbq "select count(*) from media_file")
if [ "$p" = "$LIB/album1/twin1.wav" ] && [ "$n" = "16" ]; then
	pass "path-order fallback: gone row paired to first path (twin1), twin2 added"
else
	fail "path-order fallback" "path=$p count=$n"
fi
h=$(dbq "select hash from scan_file where path='$LIB/album1/twin1.wav'")
if [ -n "$h" ] && [ "$h" != "0000000000000000000000000000000000000000000000000000000000000000" ] \
	&& [ "$(printf '%s' "$h" | wc -c | tr -d ' ')" = "64" ]; then
	pass "ambiguous resolution persisted content hashes (scan_file.hash)"
else
	fail "hash persistence" "hash=$h"
fi

# --- ambiguous move, gone side HAS stored hash -> content tiebreak ---
# twin3 = same size+mtime as twin1, content changed (1 byte flipped);
# twin4 = byte-identical copy of twin1. Gone twin1 must pair with
# twin4 (content match), NOT twin3 (path order would say twin3).
cp -p "$LIB/album1/twin1.wav" "$LIB/album1/twin3.wav"
python3 - "$LIB/album1/twin3.wav" <<'PY'
import sys
p = sys.argv[1]
b = bytearray(open(p, "rb").read())
b[100] ^= 0xFF
open(p, "wb").write(bytes(b))
PY
touch -r "$LIB/album1/twin1.wav" "$LIB/album1/twin3.wav"
cp -p "$LIB/album1/twin1.wav" "$LIB/album1/twin4.wav"
rm "$LIB/album1/twin1.wav"
api startScan >/dev/null 2>&1
if wait_done 60; then
	pass "ambiguous move (hash): rescan completed"
else
	fail "ambiguous move (hash)" "timed out: $LAST_ST"
fi
row=$(scan_row 0)
if [ "$row" = "complete/2/2" ]; then
	pass "ambiguous move (hash): 2 work items (1 move + 1 add)"
else
	fail "ambiguous move (hash) row" "$row"
fi
p=$(dbq "select path from media_file where id='$TFID'")
n=$(dbq "select count(*) from media_file")
n3=$(dbq "select count(*) from media_file where path='$LIB/album1/twin3.wav'")
if [ "$p" = "$LIB/album1/twin4.wav" ] && [ "$n" = "17" ] && [ "$n3" = "1" ]; then
	pass "content-hash tiebreak: gone row paired to content-identical twin4 (not path order)"
else
	fail "content-hash tiebreak" "path=$p count=$n twin3rows=$n3"
fi

# =====================================================================
# 1c — reparse / delete / star+move / folder art (m2-scanner.md §4 A)
# =====================================================================
# --- modified track: reparse, stable id, new comment visible ---
TB="$LIB/album2/track-b.ogg"
TBID=$(dbq "select id from media_file where path='$TB'")
"$WORK/tagset" "$TB" DESCRIPTION="reparse probe" >/dev/null
api startScan >/dev/null 2>&1
if wait_done 60; then
	pass "reparse: rescan completed"
else
	fail "reparse" "timed out: $LAST_ST"
fi
row=$(scan_row 0)
c=$(dbq "select comment from media_file where id='$TBID'")
n=$(dbq "select count(*) from media_file where id='$TBID'")
if [ "$row" = "complete/1/1" ] && [ "$c" = "reparse probe" ] && [ "$n" = "1" ]; then
	pass "modified track re-parsed (new comment visible), stable id, 1 work item"
else
	fail "reparse" "row=$row comment=$c rows=$n"
fi
grep -q "reparse=1" "$WORK/srv-1.log" && pass "reparse: work items log shows reparse=1" \
	|| fail "reparse log" "no reparse=1 in work items line"

# --- deleted file: media_file row gone + FTS entry gone ---
rm "$TB"
api startScan >/dev/null 2>&1
if wait_done 60; then
	pass "delete: rescan completed"
else
	fail "delete" "timed out: $LAST_ST"
fi
row=$(scan_row 0)
n=$(dbq "select count(*) from media_file where id='$TBID'")
f=$(dbq "select count(*) from search_index where item_id='$TBID' and item_type='track'")
if [ "$row" = "complete/1/1" ] && [ "$n" = "0" ] && [ "$f" = "0" ]; then
	pass "deleted file: 1 work item, media_file row + FTS entry gone"
else
	fail "delete" "row=$row rows=$n fts=$f"
fi

# --- move preserves stars + play_count (star + scrobble before move) ---
TE="$LIB/album1/track-e.aac"
TEID=$(dbq "select id from media_file where path='$TE'")
# pg_catalog.user (a view) shadows our table; quote it.
UID_ADM=$(dbq "select id from \"user\" where user_name='admin'")
api star "-d" "id=$TEID" > "$WORK/star-resp.json" 2>&1
api scrobble "-d" "id=$TEID" > "$WORK/scrob-resp.json" 2>&1
mv "$TE" "$LIB/moved/track-e.aac"
api startScan >/dev/null 2>&1
if wait_done 60; then
	pass "star+move: rescan completed"
else
	fail "star+move" "timed out: $LAST_ST"
fi
row=$(scan_row 0)
n=$(dbq "select count(*) from media_file where id='$TEID' and path='$LIB/moved/track-e.aac'")
# bool::text is 't' in stock PG but 'true' in the alpine 16.15 build —
# compare with an explicit case so the assertion is version-proof.
st=$(dbq "select case when starred then 't' else 'f' end || '/' || play_count from track_stats where user_id='$UID_ADM' and media_file_id='$TEID'")
if [ "$row" = "complete/1/1" ] && [ "$n" = "1" ] && [ "$st" = "t/1" ]; then
	pass "moved track: same id, star + play_count preserved across move"
else
	fail "star+move" "row=$row rows=$n stats=$st (want t/1)"
fi

# --- folder art served for an art-less album (Best Of) ---
cp "$FIX/album1/cover.jpg" "$LIB/compilation/cover.jpg"
api startScan >/dev/null 2>&1
if wait_done 60; then
	pass "folder art: rescan completed"
else
	fail "folder art" "timed out: $LAST_ST"
fi
A3ID=$(dbq "select id from album where name='Best Of'")
src=$(dbq "select cover_source from album where id='$A3ID'")
line=$(cover_bytes "al-$A3ID")
if [ "$src" = "folder" ] && [ "$line" = "200 image/png" ] \
	&& cmp -s "$FIX/album1/cover.jpg" "$WORK/cov-al-$A3ID.bin"; then
	pass "folder art: Best Of cover_source=folder, bytes served"
else
	fail "folder art" "source=$src line=$line"
fi

# =====================================================================
# 1d — .lrc sidecar lifecycle (appear / edit / disappear)
# =====================================================================
LRC="$LIB/album2/track-a.flac.lrc"
printf '[00:05.00] m2 sidecar line1\n[00:06.00] line2\n' > "$LRC"
api startScan >/dev/null 2>&1
if wait_done 60; then
	pass "lrc appear: rescan completed"
else
	fail "lrc appear" "timed out: $LAST_ST"
fi
row=$(scan_row 0)
if [ "$row" = "complete/1/1" ]; then
	pass "lrc appear: 1 lyrics work item (no re-parse)"
else
	fail "lrc appear row" "$row"
fi
# jsonb ::text: space after colon, keys short-first, \n escaped.
cat > "$WORK/lrc-appear.sql" <<EOF
select case when lyrics::text = '[{"text": "[00:05.00] m2 sidecar line1\n[00:06.00] line2\n", "source": "sidecar:$LRC"}]' then '' else lyrics::text end
from media_file where path='$LIB/album2/track-a.flac'
EOF
got=$(dbqf "$WORK/lrc-appear.sql")
if [ -z "$got" ]; then
	pass "lrc appear: lyrics = [sidecar entry] (full path as source)"
else
	fail "lrc appear lyrics" "$got"
fi

printf '[00:07.00] line3\n' >> "$LRC"
api startScan >/dev/null 2>&1
if wait_done 60; then
	pass "lrc edit: rescan completed"
else
	fail "lrc edit" "timed out: $LAST_ST"
fi
row=$(scan_row 0)
if [ "$row" = "complete/1/1" ]; then
	pass "lrc edit: 1 lyrics work item"
else
	fail "lrc edit row" "$row"
fi
cat > "$WORK/lrc-edit.sql" <<EOF
select case when lyrics::text = '[{"text": "[00:05.00] m2 sidecar line1\n[00:06.00] line2\n[00:07.00] line3\n", "source": "sidecar:$LRC"}]' then '' else lyrics::text end
from media_file where path='$LIB/album2/track-a.flac'
EOF
got=$(dbqf "$WORK/lrc-edit.sql")
if [ -z "$got" ]; then
	pass "lrc edit: lyrics text updated (line3 present)"
else
	fail "lrc edit lyrics" "$got"
fi

rm "$LRC"
api startScan >/dev/null 2>&1
if wait_done 60; then
	pass "lrc disappear: rescan completed"
else
	fail "lrc disappear" "timed out: $LAST_ST"
fi
row=$(scan_row 0)
lyr=$(dbq "select lyrics::text from media_file where path='$LIB/album2/track-a.flac'")
if [ "$row" = "complete/1/1" ] && [ "$lyr" = "[]" ]; then
	pass "lrc disappear: 1 work item, lyrics back to [] (no embedded lyrics)"
else
	fail "lrc disappear" "row=$row lyrics=$lyr"
fi

# --- clean rescan: zero work (single-open principle) ---
api startScan >/dev/null 2>&1
if wait_done 60; then
	pass "clean rescan completed"
else
	fail "clean rescan" "timed out: $LAST_ST"
fi
row=$(scan_row 0)
if [ "$row" = "complete/0/0" ]; then
	pass "clean rescan: 0 work items (nothing opened)"
else
	fail "clean rescan" "$row"
fi
n=$(dbq "select count(*) from album where name in ('Album One','Album Two','Best Of')")
if [ "$n" = "3" ]; then
	pass "album names preserved after 7 skip-heavy rescans (finalize does not clobber)"
else
	fail "album names after rescan" "$n named albums (want 3)"
fi
n=$(dbq "select count(*) from scan")
if [ "$n" = "12" ]; then
	pass "12 per-library scan rows after first scan + 11 incremental rescans"
else
	fail "scan rows" "$n rows (want 12)"
fi
stop_server
if [ "$SRV_EXIT" = "0" ]; then
	pass "graceful SIGTERM (exit 0)"
else
	fail "graceful SIGTERM" "exit $SRV_EXIT"
fi
kill "$CAA_PID" 2>/dev/null; wait "$CAA_PID" 2>/dev/null; CAA_PID=""

# =====================================================================
# Phase 2 — multi-library: independent scans + per-library keep sets
# =====================================================================
echo ""
echo "== phase 2: multi-library (2 libraries, per-library scans) =="

DATA2="$WORK/data2"
LIBA="$WORK/liba"   # full fixture
LIBB="$WORK/libb"   # one unique album "M2 Duo" (2 retagged tracks)
rm -rf "$DATA2" "$LIBA" "$LIBB"
cp -a "$FIX" "$LIBA"
mkdir -p "$LIBB/duo"
cp "$FIX/album2/track-a.flac" "$LIBB/duo/duo1.flac"
cp "$FIX/album2/track-b.ogg"  "$LIBB/duo/duo2.ogg"
"$WORK/tagset" "$LIBB/duo/duo1.flac" TITLE="Duo One" ALBUM="M2 Duo" \
	ALBUMARTIST="M2 Duo Artist" ARTIST="M2 Duo Artist" TRACKNUMBER=1/2 >/dev/null
"$WORK/tagset" "$LIBB/duo/duo2.ogg" TITLE="Duo Two" ALBUM="M2 Duo" \
	ALBUMARTIST="M2 Duo Artist" ARTIST="M2 Duo Artist" TRACKNUMBER=2/2 >/dev/null
freshdb

start_server "$DATA2" "$LIBA,$LIBB" "$WORK/srv-2.log"
wait_ping || { fail "phase 2 boot" "ping timeout"; exit 1; }
if wait_done 120; then
	pass "phase 2: both libraries scanned"
else
	fail "phase 2 scan" "timed out: $LAST_ST"
fi
rows=$(dbq "select l.name || '/' || s.status || '/' || s.total || '/' || s.processed from scan s join library l on l.id = s.library_id order by s.id")
want="liba/complete/16/16
libb/complete/2/2"
if [ "$rows" = "$want" ]; then
	pass "per-library scan rows: liba complete/16/16, libb complete/2/2"
else
	fail "per-library scan rows" "$rows"
fi
row=$(dbq "select (select count(*) from media_file) || '/' || (select count(*) from album)")
if [ "$row" = "17/4" ]; then
	pass "combined counts: 17 tracks / 4 albums (3 fixture + M2 Duo)"
else
	fail "combined counts" "$row"
fi
MANA=$(dbq "select count(*) from scan_file where path like '$LIBA%'")
[ "$MANA" = "20" ] || { fail "liba manifest" "$MANA rows"; }

# Delete libb's only album -> rescan -> libb rows gone, liba untouched.
rm -rf "$LIBB/duo"
api startScan >/dev/null 2>&1
if wait_done 60; then
	pass "phase 2: rescan after libb deletion"
else
	fail "phase 2 rescan" "timed out: $LAST_ST"
fi
rows=$(dbq "select l.name || '/' || s.status || '/' || s.total || '/' || s.processed from scan s join library l on l.id = s.library_id order by s.id desc limit 2")
want="libb/complete/2/2
liba/complete/0/0"
if [ "$rows" = "$want" ]; then
	pass "keep sets: libb 2 delete items, liba 0 (independent scans)"
else
	fail "keep sets rows" "$rows"
fi
row=$(dbq "select (select count(*) from media_file) || '/' || (select count(*) from album)")
if [ "$row" = "15/3" ]; then
	pass "libb rows removed (15/3), liba tracks intact"
else
	fail "libb deletion" "$row"
fi
n=$(dbq "select count(*) from album where name='M2 Duo'")
if [ "$n" = "0" ]; then
	pass "orphan album 'M2 Duo' deleted"
else
	fail "M2 Duo orphan" "$n album rows remain"
fi
MANA2=$(dbq "select count(*) from scan_file where path like '$LIBA%'")
if [ "$MANA2" = "20" ]; then
	pass "liba manifest untouched after libb deletion rescan (20 rows)"
else
	fail "liba manifest after rescan" "$MANA2 rows (want 20)"
fi
stop_server
if [ "$SRV_EXIT" = "0" ]; then
	pass "graceful SIGTERM (exit 0)"
else
	fail "graceful SIGTERM" "exit $SRV_EXIT"
fi

# =====================================================================
# Phase 3 — inotify: filesystem change -> automatic rescan
# =====================================================================
echo ""
echo "== phase 3: inotify (ONZOKU_INOTIFY=1) auto-rescan =="

DATA3="$WORK/data3"
LIBINO="$WORK/libino"
rm -rf "$DATA3" "$LIBINO"
cp -a "$FIX" "$LIBINO"
freshdb

start_server "$DATA3" "$LIBINO" "$WORK/srv-3.log" "ONZOKU_INOTIFY=1"
wait_ping || { fail "phase 3 boot" "ping timeout"; exit 1; }
if wait_done 120; then
	pass "phase 3: initial scan completed (inotify enabled)"
else
	fail "phase 3 scan" "timed out: $LAST_ST"
fi
grep -q "filesystem watcher enabled" "$WORK/srv-3.log" && pass "fs watcher started at boot" \
	|| fail "fs watcher" "no 'filesystem watcher enabled' log line"

# Two fs events (file into an existing dir + a brand-new dir with a
# file) — the 2 s debounce must coalesce them into ONE rescan.
cp "$LIBINO/album1/track-k.mp3" "$LIBINO/album2/drop-in.mp3"
mkdir -p "$LIBINO/newbox"
cp "$LIBINO/album2/track-a.flac" "$LIBINO/newbox/box-a.flac"

i=0
n=$(dbq "select count(*) from scan")
while [ "$n" -lt 2 ] && [ $i -lt 60 ]; do
	i=$((i + 1)); sleep 0.5
	n=$(dbq "select count(*) from scan")
done
if [ "$n" -ge 2 ]; then
	pass "inotify: automatic rescan triggered (no startScan call)"
else
	fail "inotify trigger" "scan rows still 1 after 30 s"
fi
wait_done 60 || fail "inotify rescan" "timed out: $LAST_ST"
n=$(dbq "select count(*) from scan")
if [ "$n" = "2" ]; then
	pass "debounce: both fs events coalesced into exactly one rescan"
else
	fail "debounce" "$n scan rows (want 2)"
fi
n=$(dbq "select count(*) from media_file")
m=$(dbq "select count(*) from media_file where path like '%drop-in.mp3' or path like '%box-a.flac'")
if [ "$n" = "17" ] && [ "$m" = "2" ]; then
	pass "inotify rescan picked up both new files (17 tracks, 2 new rows)"
else
	fail "inotify pickup" "tracks=$n new=$m"
fi
stop_server
if [ "$SRV_EXIT" = "0" ]; then
	pass "graceful SIGTERM (exit 0)"
else
	fail "graceful SIGTERM" "exit $SRV_EXIT"
fi

# =====================================================================
# Phase 4 — speed: clean rescan of a big library is far cheaper than
# the full scan (m2-scanner.md §4 B: T2 < T1/2, reparse=0)
# =====================================================================
echo ""
echo "== phase 4: speed (300xalbum1, T2 < T1/2) =="

DATA4="$WORK/data4"
LIBBIG="$WORK/libbig"
rm -rf "$DATA4" "$LIBBIG"
mkdir -p "$LIBBIG"
i=1
while [ "$i" -le 300 ]; do
	cp -a "$FIX/album1" "$LIBBIG/album$i"
	i=$((i+1))
done
freshdb

T1S=$(date +%s)
start_server "$DATA4" "$LIBBIG" "$WORK/srv-4.log"
wait_ping || { fail "phase 4 boot" "ping timeout"; exit 1; }
if wait_done 600; then
	pass "phase 4: full scan of 3300 files completed"
else
	fail "phase 4 full scan" "timed out: $LAST_ST"
fi
T1=$(( $(date +%s) - T1S ))
n=$(dbq "select count(*) from media_file")
if [ "$n" = "3300" ]; then
	pass "phase 4: 3300 tracks indexed"
else
	fail "phase 4 count" "$n tracks (want 3300)"
fi

api startScan >/dev/null 2>&1
T2S=$(date +%s)
if wait_done 300; then
	pass "phase 4: clean rescan completed"
else
	fail "phase 4 rescan" "timed out: $LAST_ST"
fi
T2=$(( $(date +%s) - T2S ))
row=$(scan_row 0)
if [ "$row" = "complete/0/0" ]; then
	pass "phase 4: rescan 0 work items (all skipped, nothing re-opened)"
else
	fail "phase 4 rescan row" "$row"
fi
if [ $(( T2 * 2 )) -lt "$T1" ]; then
	pass "phase 4: rescan T2=${T2}s < T1/2 (full T1=${T1}s)"
else
	fail "phase 4 speed" "T2=${T2}s not < T1/2 (T1=${T1}s)"
fi
grep -q "reparse=0" "$WORK/srv-4.log" && pass "phase 4: work items log shows reparse=0" \
	|| fail "phase 4 log" "no reparse=0 in work items line"
stop_server
if [ "$SRV_EXIT" = "0" ]; then
	pass "graceful SIGTERM (exit 0)"
else
	fail "graceful SIGTERM" "exit $SRV_EXIT"
fi

# =====================================================================
# Summary
# =====================================================================
echo ""
echo "m2-pass-pg: $PASS_COUNT passed, $FAIL_COUNT failed"
if [ "$FAIL_COUNT" -eq 0 ]; then
	echo "m2-pass-pg: PASS"
	exit 0
fi
echo "m2-pass-pg: FAIL"
exit 1
