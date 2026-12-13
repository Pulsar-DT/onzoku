#!/bin/sh
# Onzoku M3 transcoding conformance harness — Postgres leg. Same phases
# and the same exact assertions as m3-pass.sh (the SQLite leg), but the
# server runs on ONZOKU_DB=postgres and dbq() goes through psql.
# Self-test proof for docs/milestones/m3-transcode.md §3. One command:
#
#   sh docs/conformance/m3-pass-pg.sh
#
# Phases (conformance item numbers in parens):
#   1. raw (1): no params -> source bytes verbatim (sha256), Range ->
#      206 with the exact byte slice, format=raw -> raw.
#   2. encodes (2-4): format=mp3&maxBitRate=192 -> audio/mpeg @ 192 k
#      exact target, repeat served from cache (fake-ffmpeg invocation
#      count stays 1, bodies identical); format=opus&maxBitRate=96 ->
#      opus @ 96 k; maxBitRate=128 on wav -> transcode, tie-break
#      opus-128.
#   3. budget (5-6): maxBitRate=5000 on flac -> raw (playable native);
#      maxBitRate = the mp3 fixture's stored kbps -> raw (<= budget);
#      maxBitRate=64 on the 10 s flac -> smallest tier opus-96,
#      measured output inside the 96 k tier band (libopus overshoots
#      the CBR target on synthetic sine: ~117 k measured at 96 k).
#   4. seek (7-8): timeOffset=1 -> output duration ~ source - 1 s;
#      Range on a transcode -> 206, Content-Range total = duration x
#      effective bitrate (m3-transcode.md §2.7), body decodable from
#      the seek point (ffprobe codec).
#   5. disconnect (9): mid-encode client drop -> ffmpeg killed
#      (wrapper), no .tmp entry, no cache entry, singleflight key
#      released (re-stream re-encodes cleanly).
#   6. re-parse (10): touch source -> startScan -> the track's cache
#      entries deleted.
#   7. pref (12): transcode_pref row for (admin, 'prefcli') -> bare
#      stream from that client transcodes to opus-96; another client
#      stays raw.
#   8. decision + advertisement (13-14): getTranscodeDecision
#      direct-play (flac, capable client), classic-params transcode
#      (wav, maxBitRate=320 -> mp3-320), POST + ClientInfo body
#      (maxTranscodingAudioBitrate=128000 -> opus-128);
#      getOpenSubsonicExtensions lists transcodeOffset.
#   9. budget eviction (11): fresh server with ONZOKU_TRANS_CACHE_SIZE=1
#      (MB), three 30 s 128 k encodes -> the oldest entry evicted,
#      dir under budget.
#   10. getTranscodeStream (15-22, delta v1.35): the decision now
#      mints transcodeParams (classic params + ClientInfo body), the
#      transcoding extension is advertised, the token exchanges for the
#      raw encoded stream (200 + codec/bitrate), Range -> 206 exact
#      slice, tampered token -> 400, expired token -> 410, missing
#      token -> 400.
#   11. estimateContentLength (23, delta v1.46): opt-in estimated
#      Content-Length on a full transcode stream, scaled per format
#      as an upper bound on the real body (scaled above nominal,
#      body within the declared size, encode completes and writes its
#      cache entry); default stays chunked.
#   12. 206 seek semantics (24, delta v1.46): open-ended seek Range
#      with the estimate -> 206 + Content-Range (total = declared
#      estimate), chunked, no Content-Length, clean EOF (pre-fix:
#      the tail re-encode emits the final frame even for a one-byte
#      request, exceeded the declared remainder, net/http aborted
#      the connection and the client looped the same seek); seek to
#      the last declared byte -> 206 decodable tail; range at the
#      declared end -> 416 bytes */total; closed range -> exact
#      Content-Length + exact body; seek mapped in estimate space
#      (body duration ~ D/2 at N = total/2).
#
# Hermetic: the server's ffmpeg is a wrapper (ONZOKU_FFMPEG_PATH) that
# logs every invocation to $WORK/ffinv.txt then execs the real ffmpeg,
# so cache proofs count invocations; a $WORK/slow flag makes it sleep
# 5 s first for the disconnect test.
#
# Extra fixtures are generated next to album1 (m3extra/): 10 s wav +
# flac sine (bitrate-accurate encodes), two 30 s wav sines (eviction).
#
# Dependencies: go (builds with -tags sqlite_fts5), curl, jq, ffmpeg,
# ffprobe, cmp, dd, sha256sum, docker, a running postgres:16 (the
# onzoku-pg container).
#
# Environment:
#   M3P_PORT         server port            (default 4241)
#   M3P_PG_CONTAINER container exposing psql (default onzoku-pg)
#   M3P_PG_USER      psql superuser          (default onzoku)
#   M3P_PG_HOSTPORT  DSN host                (default 127.0.0.1:5432)
#   M3P_PG_DB        test database           (default onzoku_m3)
#
# Exit: 0 when every check passed, 1 otherwise. On failure the scratch
# workdir (server data dirs + logs) is kept and its path is printed.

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

PORT="${M3P_PORT:-4241}"
URL="http://localhost:$PORT"
MKEY="0123456789abcdef0123456789abcdef"
V="1.16.1"
C="onzoku-m3-pg"
U="admin"
P="password"

PG_CONTAINER="${M3P_PG_CONTAINER:-onzoku-pg}"
PG_USER="${M3P_PG_USER:-onzoku}"
PG_HOSTPORT="${M3P_PG_HOSTPORT:-127.0.0.1:5432}"
PG_DB="${M3P_PG_DB:-onzoku_m3}"
PG_DSN="postgres://onzoku:onzoku@$PG_HOSTPORT/$PG_DB"

PASS_COUNT=0
FAIL_COUNT=0
SRV_PID=""
WORK=""
SRVLOG=""

pass() { PASS_COUNT=$((PASS_COUNT + 1)); echo "PASS  $1"; }
fail() { FAIL_COUNT=$((FAIL_COUNT + 1)); echo "FAIL  $1  $2"; }
note() { echo "      $*"; }

cleanup() {
	if [ -n "${SRV_PID:-}" ] && kill -0 "$SRV_PID" 2>/dev/null; then
		kill -9 "$SRV_PID" 2>/dev/null
		wait "$SRV_PID" 2>/dev/null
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
for tool in go curl jq ffmpeg ffprobe cmp dd sha256sum docker; do
	if ! command -v "$tool" >/dev/null 2>&1; then
		echo "m3-pass-pg: missing dependency: $tool" >&2
		exit 1
	fi
done
if ! docker ps --format '{{.Names}}' 2>/dev/null | grep -qx "$PG_CONTAINER"; then
	echo "m3-pass-pg: PG container '$PG_CONTAINER' not running (docker compose up -d?)" >&2
	exit 1
fi
[ -d "$FIX" ] || { echo "m3-pass-pg: fixtures missing at $FIX (run test/data/fixtures/generate.sh)" >&2; exit 1; }

# --- scratch space ---
WORK=$(mktemp -d /tmp/opencode/onzoku-m3-pass-pg.XXXXXX)
DATA1="$WORK/data1"
DATA2="$WORK/data2"
LIB="$WORK/lib"
REALFF=$(command -v ffmpeg)
FFPROBE=$(command -v ffprobe)

# Run the server from $WORK so the repo's dev config.json (repo CWD)
# is never picked up; every path the server needs is absolute.
cd "$WORK"

# --- psql access: docker exec into the PG container ---
pgo() { # $1 db $2 sql
	docker exec "$PG_CONTAINER" psql -U "$PG_USER" -d "$1" -At -c "$2"
}

# freshdb — drop + recreate the test database; the server's own
# Migrate builds the schema (built-in profiles seeded idempotently).
freshdb() {
	pgo postgres "drop database if exists $PG_DB" >/dev/null 2>&1
	if ! pgo postgres "create database $PG_DB" >/dev/null 2>&1; then
		echo "m3-pass-pg: failed to create database $PG_DB" >&2
		exit 1
	fi
}

# --- fake ffmpeg wrapper: logs invocations, then execs the real one ---
cat > "$WORK/ffmpeg" <<EOF
#!/bin/sh
echo "\$*" >> "$WORK/ffinv.txt"
[ -f "$WORK/slow" ] && sleep 5
exec "$REALFF" "\$@"
EOF
chmod +x "$WORK/ffmpeg"
: > "$WORK/ffinv.txt"
ffinv() { wc -l < "$WORK/ffinv.txt" | tr -d ' '; }

# --- generated fixtures (m3extra) ---
gen() { # $1 outfile $2 duration
	$REALFF -hide_banner -loglevel error -f lavfi -i "sine=frequency=440:duration=$2" \
		-ar 44100 -ac 1 -c:a pcm_s16le "$1" || return 1
}

# --- server lifecycle ---
start_server() { # $1 data-dir $2 lib $3 logfile [$4 KEY=VAL ...]
	local data libs log
	data="$1"; libs="$2"; log="$3"
	shift 3
	env "$@" \
		ONZOKU_DB=postgres ONZOKU_DB_DSN="$PG_DSN" \
		ONZOKU_PORT="$PORT" ONZOKU_MASTER_KEY="$MKEY" \
		ONZOKU_DATA="$data" ONZOKU_LIBRARIES="$libs" \
		ONZOKU_TRANS_CACHE_DIR="$data/transcode" \
		ONZOKU_SCAN_INTERVAL=0 ONZOKU_FFMPEG_PATH="$WORK/ffmpeg" \
		"$WORK/onzoku" >>"$log" 2>&1 &
	SRV_PID=$!
	SRVLOG="$log"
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

# stream <outfile> <client> [k=v ...] — binary stream/download fetch
stream() {
	out=$1; cli=$2; shift 2
	curl -sS --get "$URL/rest/stream.view" \
		-d "c=$cli" -d "v=$V" -d "u=$U" -d "p=$P" "$@" -o "$out"
}

# wait_done <seconds> — polls getScanStatus until scanning=false
wait_done() {
	i=0
	max=$(( $1 * 10 ))
	while [ $i -lt $max ]; do
		st=$(api getScanStatus 2>/dev/null || true)
		sc=$(printf '%s' "$st" | jq -r '.["subsonic-response"].scanStatus.scanning | if . == null then "n/a" else tostring end')
		if [ "$sc" = "false" ]; then
			return 0
		fi
		i=$((i + 1)); sleep 0.1
	done
	return 1
}

# dbq <sql> — one psql read against $PG_DB
dbq() {
	pgo "$PG_DB" "$1"
}

# sqlexec <sql> — one psql write against $PG_DB
sqlexec() {
	docker exec "$PG_CONTAINER" psql -U "$PG_USER" -d "$PG_DB" -q -c "$1"
}

# sr <jq expr> — apply to the last API response (R)
sr() {
	printf '%s' "$R" | jq -r "$1"
}

# check <label> <jq-expr> <want>
check() {
	local got
	got=$(sr "$2")
	if [ "$got" = "$3" ]; then
		pass "$1"
	else
		fail "$1" "got $got want $3"
	fi
}

# ffmeta <file> -> sets FM_CODEC FM_BR FM_DUR. Three separate probes so
# the fields are never order-ambiguous (ffprobe does not honor the
# requested -show_entries field order under -of csv).
ffmeta() {
	FM_CODEC=$($FFPROBE -v error -show_entries stream=codec_name -of csv=p=0 "$1" 2>/dev/null | head -1)
	FM_BR=$($FFPROBE -v error -show_entries format=bit_rate -of csv=p=0 "$1" 2>/dev/null | head -1)
	FM_DUR=$($FFPROBE -v error -show_entries format=duration -of csv=p=0 "$1" 2>/dev/null | head -1)
	case $FM_BR in '' | N/A) FM_BR=0 ;; esac
}

# br_in <br> <lo> <hi>
br_in() {
	[ "$1" -ge "$2" ] && [ "$1" -le "$3" ]
}

# dur_near <dur> <target> <tol>
dur_near() {
	awk -v d="$1" -v t="$2" -v tol="$3" 'BEGIN{d=d-t; if(d<0)d=-d; exit (d<=tol)?0:1}'
}

# logsince <offset-line> — server log lines appended after $offset
logsince() {
	tail -n +"$1" "$SRVLOG"
}

# --- build ---
echo "building onzoku (postgres)..."
(cd "$REPO" && go build -tags sqlite_fts5 -o "$WORK/onzoku" ./cmd/main) || {
	echo "m3-pass-pg: build failed" >&2
	exit 1
}

# --- preflight: port free ---
if curl -s --max-time 1 "http://localhost:$PORT/" >/dev/null 2>&1; then
	echo "m3-pass-pg: port $PORT already serving; set M3P_PORT" >&2
	exit 1
fi

# =====================================================================
# Phase 0 — library + boot
# =====================================================================
echo ""
echo "== phase 0: library setup + boot =="

rm -rf "$LIB" "$DATA1"
mkdir -p "$LIB"
cp -a "$FIX/album1" "$LIB/album1"
mkdir -p "$LIB/m3extra"
if ! { gen "$LIB/m3extra/sine10.wav" 10 \
	&& $REALFF -hide_banner -loglevel error -i "$LIB/m3extra/sine10.wav" -c:a flac "$LIB/m3extra/sine10.flac" \
	&& gen "$LIB/m3extra/evict1.wav" 30 \
	&& gen "$LIB/m3extra/evict2.wav" 30; }; then
	echo "m3-pass-pg: fixture generation failed" >&2
	exit 1
fi

freshdb
start_server "$DATA1" "$LIB" "$WORK/srv-main.log"
wait_ping || { fail "boot" "ping timeout"; exit 1; }
pass "boot (auto-scan on first boot)"
if wait_done 120; then
	pass "first scan completed"
else
	fail "first scan" "timed out"; exit 1
fi

TAID=$(dbq "select id from media_file where path='$LIB/album1/track-a.flac'")
TKID=$(dbq "select id from media_file where path='$LIB/album1/track-k.mp3'")
TFID=$(dbq "select id from media_file where path='$LIB/album1/track-f.wav'")
S10W=$(dbq "select id from media_file where path='$LIB/m3extra/sine10.wav'")
S10F=$(dbq "select id from media_file where path='$LIB/m3extra/sine10.flac'")
for t in TAID TKID TFID S10W S10F; do
	[ -n "$(eval echo \$$t)" ] || { fail "boot" "track id missing: $t"; exit 1; }
done

# =====================================================================
# Phase 1 — raw (item 1)
# =====================================================================
echo ""
echo "== phase 1: raw — verbatim bytes, Range, format=raw =="

SRC="$LIB/album1/track-a.flac"
EXP_SHA=$(sha256sum "$SRC" | cut -d' ' -f1)

stream "$WORK/raw-full.bin" "$C" -d "id=$TAID"
GOT_SHA=$(sha256sum "$WORK/raw-full.bin" | cut -d' ' -f1)
if [ "$GOT_SHA" = "$EXP_SHA" ]; then
	pass "1: no params -> source bytes verbatim (sha256)"
else
	fail "1: raw sha256" "got $GOT_SHA want $EXP_SHA"
fi

# Range on raw: exact byte slice, 206
curl -sS -D "$WORK/hdr1.txt" -H "Range: bytes=1000-1999" \
	--get "$URL/rest/stream.view" -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" \
	-d "id=$TAID" -o "$WORK/raw-range.bin"
grep -qi '^HTTP/1.1 206' "$WORK/hdr1.txt" && pass "1: Range -> 206" \
	|| fail "1: Range status" "$(head -1 "$WORK/hdr1.txt")"
grep -qi '^Content-Range: bytes 1000-1999/' "$WORK/hdr1.txt" \
	&& pass "1: Content-Range exact" || fail "1: Content-Range" "$(grep -i content-range "$WORK/hdr1.txt")"
dd if="$SRC" bs=1 skip=1000 count=1000 2>/dev/null > "$WORK/raw-slice.bin"
if cmp -s "$WORK/raw-range.bin" "$WORK/raw-slice.bin"; then
	pass "1: Range body is the exact byte slice"
else
	fail "1: Range body" "differs from source slice"
fi

# format=raw disables transcoding
stream "$WORK/raw-explicit.bin" "$C" -d "id=$TAID" -d "format=raw"
GOT_SHA=$(sha256sum "$WORK/raw-explicit.bin" | cut -d' ' -f1)
if [ "$GOT_SHA" = "$EXP_SHA" ]; then
	pass "1: format=raw -> source bytes verbatim"
else
	fail "1: format=raw sha256" "got $GOT_SHA want $EXP_SHA"
fi

# =====================================================================
# Phase 2 — encodes (items 2-4)
# =====================================================================
echo ""
echo "== phase 2: encodes — mp3 default tier, opus 96 k, wav tie-break =="

# --- item 2: format=mp3&maxBitRate=192 on 10 s wav -> mp3-192 (exact
# target), then cache ---
LOGN=$(wc -l < "$SRVLOG")
INV0=$(ffinv)
curl -sS -D "$WORK/hdr2.txt" --get "$URL/rest/stream.view" \
	-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" \
	-d "id=$S10W" -d "format=mp3" -d "maxBitRate=192" -o "$WORK/enc-mp3-1.bin"
grep -qi '^HTTP/1.1 200' "$WORK/hdr2.txt" || fail "2: status" "$(head -1 "$WORK/hdr2.txt")"
grep -qi '^Content-Type: audio/mpeg' "$WORK/hdr2.txt" \
	&& pass "2: format=mp3 -> audio/mpeg" || fail "2: content type" "$(grep -i content-type "$WORK/hdr2.txt")"
ffmeta "$WORK/enc-mp3-1.bin"
if [ "$FM_CODEC" = "mp3" ] && br_in "$FM_BR" 185000 200000; then
	pass "2: ffprobe mp3 @ 192 k exact target (measured ${FM_BR} bps)"
else
	fail "2: mp3 encode" "codec=$FM_CODEC br=$FM_BR"
fi
logsince $((LOGN + 1)) | grep -q "profile=mp3-192" \
	&& pass "2: server log profile=mp3-192" || fail "2: profile log" "no mp3-192 line"
INV1=$(ffinv)
if [ "$INV1" -eq $((INV0 + 1)) ]; then
	pass "2: exactly one ffmpeg invocation"
else
	fail "2: ffmpeg invocations" "got +$((INV1 - INV0)) want +1"
fi

# repeat -> served from cache: no new invocation, identical bytes
stream "$WORK/enc-mp3-2.bin" "$C" -d "id=$S10W" -d "format=mp3" -d "maxBitRate=192"
INV2=$(ffinv)
if [ "$INV2" -eq "$INV1" ]; then
	pass "2: repeat served from cache (invocation count stays 1)"
else
	fail "2: cache invocation count" "got +$((INV2 - INV1)) want +0"
fi
if cmp -s "$WORK/enc-mp3-1.bin" "$WORK/enc-mp3-2.bin"; then
	pass "2: cache body identical"
else
	fail "2: cache body" "differs from first encode"
fi

# --- item 3: format=opus&maxBitRate=96 on 10 s wav -> opus-96 ---
LOGN=$(wc -l < "$SRVLOG")
stream "$WORK/enc-opus96.bin" "$C" -d "id=$S10W" -d "format=opus" -d "maxBitRate=96"
ffmeta "$WORK/enc-opus96.bin"
# libopus overshoots the CBR target on synthetic sine (96 k -> ~117 k
# measured); the band keeps 96 k clearly below the 128 k tier (~155 k+).
if [ "$FM_CODEC" = "opus" ] && br_in "$FM_BR" 60000 130000; then
	pass "3: opus @ 96 k tier (measured ${FM_BR} bps)"
else
	fail "3: opus 96 k" "codec=$FM_CODEC br=$FM_BR"
fi
logsince $((LOGN + 1)) | grep -q "profile=opus-96" \
	&& pass "3: server log profile=opus-96" || fail "3: profile log" "no opus-96 line"

# --- item 4: maxBitRate=128 on wav -> transcode, tie-break opus-128 ---
LOGN=$(wc -l < "$SRVLOG")
stream "$WORK/enc-tie.bin" "$C" -d "id=$TFID" -d "maxBitRate=128"
ffmeta "$WORK/enc-tie.bin"
if [ "$FM_CODEC" = "opus" ]; then
	pass "4: wav maxBitRate=128 transcodes (opus)"
else
	fail "4: wav transcode" "codec=$FM_CODEC"
fi
logsince $((LOGN + 1)) | grep -q "profile=opus-128" \
	&& pass "4: tie-break opus-128 (log)" || fail "4: tie-break" "no opus-128 line"

# =====================================================================
# Phase 3 — budget (items 5-6)
# =====================================================================
echo ""
echo "== phase 3: maxBitRate budget — raw when playable, smallest tier else =="

# --- item 5: maxBitRate=5000 on flac -> raw (playable native) ---
LOGN=$(wc -l < "$SRVLOG")
INV0=$(ffinv)
stream "$WORK/b5.bin" "$C" -d "id=$TAID" -d "maxBitRate=5000"
GOT_SHA=$(sha256sum "$WORK/b5.bin" | cut -d' ' -f1)
INV1=$(ffinv)
if [ "$GOT_SHA" = "$EXP_SHA" ] && [ "$INV1" -eq "$INV0" ]; then
	pass "5: flac maxBitRate=5000 -> raw (sha256, no ffmpeg)"
else
	fail "5: flac budget raw" "sha=$GOT_SHA inv+$((INV1 - INV0))"
fi

# --- item 6a: source within its own stored bitrate -> raw (<= budget).
# The resolver compares src.BitRate <= maxBitRate, so the fixture's
# stored kbps is the exact boundary; use it verbatim. ---
SRCMP3="$LIB/album1/track-k.mp3"
EXPK=$(sha256sum "$SRCMP3" | cut -d' ' -f1)
KB=$(dbq "select bit_rate from media_file where id='$TKID'")
stream "$WORK/b6a.bin" "$C" -d "id=$TKID" -d "maxBitRate=$KB"
GOT_SHA=$(sha256sum "$WORK/b6a.bin" | cut -d' ' -f1)
if [ "$GOT_SHA" = "$EXPK" ]; then
	pass "6: mp3 @ maxBitRate=$KB (its stored rate) -> raw (<= budget)"
else
	fail "6: mp3 budget raw" "got $GOT_SHA want $EXPK (kbps=$KB)"
fi

# --- item 6b: maxBitRate=64 on 10 s flac -> smallest tier opus-96 ---
LOGN=$(wc -l < "$SRVLOG")
stream "$WORK/b6b.bin" "$C" -d "id=$S10F" -d "maxBitRate=64"
ffmeta "$WORK/b6b.bin"
logsince $((LOGN + 1)) | grep -q "profile=opus-96" \
	&& pass "6: flac @ maxBitRate=64 -> smallest tier opus-96 (log)" \
	|| fail "6: opus-96 log" "no opus-96 line"
if [ "$FM_CODEC" = "opus" ] && br_in "$FM_BR" 60000 130000; then
	pass "6: measured output inside the 96 k tier band (${FM_BR} bps)"
else
	fail "6: opus-96 measured" "codec=$FM_CODEC br=$FM_BR"
fi

# =====================================================================
# Phase 4 — seek (items 7-8)
# =====================================================================
echo ""
echo "== phase 4: timeOffset + Range on a transcode =="

# --- item 7: timeOffset=1 on 10 s wav -> ~9 s output ---
stream "$WORK/off1.bin" "$C" -d "id=$S10W" -d "format=mp3" -d "timeOffset=1"
ffmeta "$WORK/off1.bin"
if [ "$FM_CODEC" = "mp3" ] && dur_near "$FM_DUR" 9.0 0.5; then
	pass "7: timeOffset=1 -> duration ~ source - 1 s (measured ${FM_DUR} s)"
else
	fail "7: timeOffset" "codec=$FM_CODEC dur=$FM_DUR"
fi

# --- item 8: Range on a transcode -> 206, decodable from the seek point ---
# The sine10 mp3-192 encode is cached from phase 2. Per §2.7 a Range on
# a transcode seeks (rangeStart*8/(bitRate*1000)) and streams live; the
# Content-Range total is duration x effective bitrate.
curl -sS -D "$WORK/hdr8.txt" -H "Range: bytes=20000-21999" \
	--get "$URL/rest/stream.view" -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" \
	-d "id=$S10W" -d "format=mp3" -o "$WORK/range-enc.bin"
grep -qi '^HTTP/1.1 206' "$WORK/hdr8.txt" \
	&& pass "8: Range on transcode -> 206" || fail "8: status" "$(head -1 "$WORK/hdr8.txt")"
tr -d '\r' < "$WORK/hdr8.txt" | grep -qiE '^Content-Range: bytes 20000-21999/[0-9]+$' \
	&& pass "8: Content-Range with computed total" || fail "8: Content-Range" "$(grep -i content-range "$WORK/hdr8.txt")"
SZ=$(stat -c%s "$WORK/range-enc.bin")
if [ "$SZ" -eq 2000 ]; then
	pass "8: body length = range length"
else
	fail "8: body length" "got $SZ want 2000"
fi
CODEC8=$($FFPROBE -v error -show_entries stream=codec_name -of csv=p=0 "$WORK/range-enc.bin" 2>/dev/null | head -1)
if [ "$CODEC8" = "mp3" ]; then
	pass "8: slice decodable from the seek point (ffprobe mp3)"
else
	fail "8: slice decodable" "codec=$CODEC8"
fi

# =====================================================================
# Phase 5 — disconnect mid-encode (item 9)
# =====================================================================
echo ""
echo "== phase 5: disconnect mid-encode =="

touch "$WORK/slow"
LOGN=$(wc -l < "$SRVLOG")
INV0=$(ffinv)
# Item 3 already cached an opus-96 entry for sine10; count the existing
# entries so the check proves the aborted encode (highest tier
# opus-160) added none.
N0=$(ls "$DATA1/transcode" 2>/dev/null | grep -c "t-$S10W-.*\.ogg" || true)
# The wrapper sleeps 5 s so the client drop (max-time 1 s) lands
# mid-encode.
curl -s --max-time 1 --get "$URL/rest/stream.view" \
	-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" \
	-d "id=$S10W" -d "format=opus" -o "$WORK/disc.bin" 2>/dev/null || true
sleep 3.5
INV1=$(ffinv)
if [ "$INV1" -gt "$INV0" ]; then
	pass "9: ffmpeg was invoked before the drop"
else
	fail "9: ffmpeg invocation" "no new invocation"
fi
N=$(pgrep -f "$WORK/ffmpeg" 2>/dev/null | wc -l | tr -d ' ')
if [ "$N" -eq 0 ]; then
	pass "9: ffmpeg killed after disconnect"
else
	fail "9: ffmpeg killed" "$N still running"
fi
N=$(ls "$DATA1/transcode" 2>/dev/null | grep -c '\.tmp$' || true)
if [ "$N" -eq 0 ]; then
	pass "9: no .tmp entry left"
else
	fail "9: tmp entry" "$N remain"
fi
N=$(ls "$DATA1/transcode" 2>/dev/null | grep -c "t-$S10W-.*\.ogg" || true)
if [ "$N" -eq "$N0" ]; then
	pass "9: no cache entry for the aborted encode"
else
	fail "9: cache entry" "found $N want $N0"
fi
rm -f "$WORK/slow"

# singleflight key released: re-stream re-encodes cleanly
stream "$WORK/disc2.bin" "$C" -d "id=$S10W" -d "format=opus"
ffmeta "$WORK/disc2.bin"
if [ "$FM_CODEC" = "opus" ]; then
	pass "9: key released — re-stream re-encodes"
else
	fail "9: re-stream" "codec=$FM_CODEC"
fi

# =====================================================================
# Phase 6 — re-parse invalidation (item 10)
# =====================================================================
echo ""
echo "== phase 6: re-parse -> cache invalidation =="

stream "$WORK/rp.bin" "$C" -d "id=$TAID" -d "format=mp3"
N=$(ls "$DATA1/transcode" 2>/dev/null | grep -c "t-$TAID-" || true)
if [ "$N" -ge 1 ]; then
	pass "10: cache entry exists before re-parse"
else
	fail "10: pre-condition" "no t-$TAID-* entry"
fi

touch "$LIB/album1/track-a.flac"
R=$(api startScan)
if wait_done 120; then
	pass "10: rescan completed"
else
	fail "10: rescan" "timed out"
fi
sleep 0.5
N=$(ls "$DATA1/transcode" 2>/dev/null | grep -c "t-$TAID-" || true)
if [ "$N" -eq 0 ]; then
	pass "10: re-parse deleted the track's cache entries"
else
	fail "10: invalidation" "$N entries remain"
fi

# =====================================================================
# Phase 7 — per-client pref (item 12)
# =====================================================================
echo ""
echo "== phase 7: per-user/client transcode pref =="

ADMIN_ID=$(dbq "select id from \"user\" where user_name='admin'")
[ -n "$ADMIN_ID" ] || { fail "12" "admin user id missing"; exit 1; }
sqlexec "insert into transcode_pref(user_id, client, format, bit_rate)
         values('$ADMIN_ID', 'prefcli', 'opus', 96)
         on conflict(user_id, client) do update
           set format=excluded.format, bit_rate=excluded.bit_rate"

LOGN=$(wc -l < "$SRVLOG")
stream "$WORK/pref.bin" "prefcli" -d "id=$TAID"
ffmeta "$WORK/pref.bin"
if [ "$FM_CODEC" = "opus" ]; then
	pass "12: pref client bare stream transcodes to opus"
else
	fail "12: pref transcode" "codec=$FM_CODEC"
fi
logsince $((LOGN + 1)) | grep -q "profile=opus-96" \
	&& pass "12: pref tier opus-96 (log)" || fail "12: pref tier" "no opus-96 line"

stream "$WORK/nopref.bin" "$C" -d "id=$TAID"
GOT_SHA=$(sha256sum "$WORK/nopref.bin" | cut -d' ' -f1)
if [ "$GOT_SHA" = "$EXP_SHA" ]; then
	pass "12: other client stays raw (sha256)"
else
	fail "12: other client raw" "got $GOT_SHA want $EXP_SHA"
fi
sqlexec "delete from transcode_pref where client='prefcli'"

# =====================================================================
# Phase 8 — getTranscodeDecision + advertisement (items 13-14)
# =====================================================================
echo ""
echo "== phase 8: getTranscodeDecision + transcodeOffset advertisement =="

# 13a: direct-play — flac to a capable client (POST + ClientInfo body)
R=$(curl -sS -X POST "$URL/rest/getTranscodeDecision.view?c=$C&v=$V&u=$U&p=$P&f=json&mediaId=$TAID&mediaType=song" \
	-H 'Content-Type: application/json' \
	--data '{"name":"capable","maxAudioBitrate":2000000,"directPlayProfiles":[{"containers":["flac"],"audioCodecs":["flac"],"protocols":["http"]}]}' )
check "13: flac capable client canDirectPlay=true" \
	'.["subsonic-response"].transcodeDecision.canDirectPlay' "true"
check "13: sourceStream populated (codec flac)" \
	'.["subsonic-response"].transcodeDecision.sourceStream.codec' "flac"

# 13b: classic params — wav, maxBitRate=320 -> canTranscode, mp3-320
R=$(curl -sS -X POST "$URL/rest/getTranscodeDecision.view?c=$C&v=$V&u=$U&p=$P&f=json&mediaId=$TFID&mediaType=song&maxBitRate=320")
check "13: wav maxBitRate=320 canTranscode=true" \
	'.["subsonic-response"].transcodeDecision.canTranscode' "true"
check "13: transcodeStream codec mp3" \
	'.["subsonic-response"].transcodeDecision.transcodeStream.codec' "mp3"
check "13: transcodeStream audioBitrate 320000" \
	'.["subsonic-response"].transcodeDecision.transcodeStream.audioBitrate' "320000"

# 13c: POST + ClientInfo body — transcoding cap 128 k -> opus-128
R=$(curl -sS -X POST "$URL/rest/getTranscodeDecision.view?c=$C&v=$V&u=$U&p=$P&f=json&mediaId=$TAID&mediaType=song" \
	-H 'Content-Type: application/json' \
	--data '{"name":"tc","maxTranscodingAudioBitrate":128000,"transcodingProfiles":[{"container":"ogg","audioCodec":"vorbis","protocol":"http"}]}')
check "13: ClientInfo transcoding canTranscode=true" \
	'.["subsonic-response"].transcodeDecision.canTranscode' "true"
check "13: ClientInfo tier codec opus" \
	'.["subsonic-response"].transcodeDecision.transcodeStream.codec' "opus"
check "13: ClientInfo tier audioBitrate 128000" \
	'.["subsonic-response"].transcodeDecision.transcodeStream.audioBitrate' "128000"

# 14: getOpenSubsonicExtensions lists transcodeOffset
R=$(api getOpenSubsonicExtensions)
check "14: transcodeOffset advertised" \
	'.["subsonic-response"].openSubsonicExtensions | map(.name) | index("transcodeOffset") | if . == null then "absent" else "present" end' "present"

# =====================================================================
# Phase 9 — budget eviction (item 11)
# =====================================================================
echo ""
echo "== phase 9: transcode cache budget eviction (1 MB) =="

stop_server
freshdb
start_server "$DATA2" "$LIB" "$WORK/srv-evict.log" ONZOKU_TRANS_CACHE_SIZE=1
wait_ping || { fail "11: eviction server boot" "ping timeout"; exit 1; }
wait_done 120 || { fail "11: scan" "timed out"; exit 1; }

E1ID=$(dbq "select id from media_file where path='$LIB/m3extra/evict1.wav'")
E2ID=$(dbq "select id from media_file where path='$LIB/m3extra/evict2.wav'")
[ -n "$E1ID" ] && [ -n "$E2ID" ] || { fail "11" "eviction track ids missing"; exit 1; }

# three 30 s @ 128 k encodes (~480 kB each): the 3rd pushes the dir
# past 1 MB and the oldest entry must be evicted.
stream "$WORK/ev-a.bin" "$C" -d "id=$E1ID" -d "format=mp3" -d "maxBitRate=128"
stream "$WORK/ev-b.bin" "$C" -d "id=$E2ID" -d "format=mp3" -d "maxBitRate=128"
stream "$WORK/ev-c.bin" "$C" -d "id=$E1ID" -d "format=opus" -d "maxBitRate=128"

NA=$(ls "$DATA2/transcode" 2>/dev/null | grep -c "t-$E1ID-.*\.mp3" || true)
NB=$(ls "$DATA2/transcode" 2>/dev/null | grep -c "t-$E2ID-.*\.mp3" || true)
NC=$(ls "$DATA2/transcode" 2>/dev/null | grep -c "t-$E1ID-.*\.ogg" || true)
if [ "$NA" -eq 0 ] && [ "$NB" -eq 1 ] && [ "$NC" -eq 1 ]; then
	pass "11: oldest entry evicted, newer ones kept"
else
	fail "11: eviction" "A=$NA B=$NB C=$NC (want 0 1 1)"
fi
KB=$(du -sk "$DATA2/transcode" 2>/dev/null | cut -f1)
if [ -n "$KB" ] && [ "$KB" -le 1040 ]; then
	pass "11: dir under 1 MB budget (${KB} KB)"
else
	fail "11: budget" "${KB:-?} KB > 1040 KB"
fi

# =====================================================================
# Phase 10 — getTranscodeStream (items 15-22, delta v1.35)
# =====================================================================
echo ""
echo "== phase 10: getTranscodeStream (transcoding extension, delta v1.35) =="

# Re-fetch the ids from the CURRENT database (the eviction phase
# restarted the server on a fresh data dir).
TA2=$(dbq "select id from media_file where path='$LIB/album1/track-a.flac'")
TF2=$(dbq "select id from media_file where path='$LIB/album1/track-f.wav'")
[ -n "$TA2" ] && [ -n "$TF2" ] || { fail "15" "track ids missing (TA2=$TA2 TF2=$TF2)"; exit 1; }

# 15: classic-params decision now mints transcodeParams.
R=$(curl -sS -X POST "$URL/rest/getTranscodeDecision.view?c=$C&v=$V&u=$U&p=$P&f=json&mediaId=$TF2&mediaType=song&maxBitRate=320")
check "15: classic decision mints transcodeParams" \
	'.["subsonic-response"].transcodeDecision.transcodeParams | if . == null or . == "" then "empty" else "present" end' "present"
TOK=$(sr '.["subsonic-response"].transcodeDecision.transcodeParams')

# 16: ClientInfo-body decision mints as well.
R=$(curl -sS -X POST "$URL/rest/getTranscodeDecision.view?c=$C&v=$V&u=$U&p=$P&f=json&mediaId=$TA2&mediaType=song" \
	-H 'Content-Type: application/json' \
	--data '{"name":"tc","maxTranscodingAudioBitrate":128000,"transcodingProfiles":[{"container":"ogg","audioCodec":"vorbis","protocol":"http"}]}')
check "16: ClientInfo decision mints transcodeParams" \
	'.["subsonic-response"].transcodeDecision.transcodeParams | if . == null or . == "" then "empty" else "present" end' "present"

# 17: the transcoding extension is advertised.
R=$(api getOpenSubsonicExtensions)
check "17: transcoding advertised" \
	'.["subsonic-response"].openSubsonicExtensions | map(.name) | index("transcoding") | if . == null then "absent" else "present" end' "present"

# 18: token -> raw encoded stream (mp3-320 of the wav fixture).
HDR=$(curl -sS -D - -o "$WORK/ts-full.bin" --get "$URL/rest/getTranscodeStream.view" \
	-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" \
	-d "mediaId=$TF2" -d "mediaType=song" -d "transcodeParams=$TOK")
CODE=$(printf '%s' "$HDR" | head -1 | awk '{print $2}')
CT=$(printf '%s' "$HDR" | grep -i '^content-type:' | tr -d '\r' | cut -d' ' -f2)
[ "$CODE" = "200" ] && pass "18: getTranscodeStream -> 200" || fail "18: status" "got $CODE want 200"
[ "$CT" = "audio/mpeg" ] && pass "18: content-type audio/mpeg" || fail "18: content-type" "got $CT"
ffmeta "$WORK/ts-full.bin"
[ "$FM_CODEC" = "mp3" ] && pass "18: ffprobe codec mp3" || fail "18: codec" "got $FM_CODEC"
if [ "$FM_BR" -ge 288000 ] && [ "$FM_BR" -le 352000 ]; then
	pass "18: bitrate ~320k ($FM_BR)"
else
	fail "18: bitrate" "got $FM_BR want 288000-352000"
fi

# 19: Range on a token stream -> 206 with the exact byte slice.
HDR=$(curl -sS -D - -o "$WORK/ts-range.bin" -H "Range: bytes=0-999" --get "$URL/rest/getTranscodeStream.view" \
	-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" \
	-d "mediaId=$TF2" -d "mediaType=song" -d "transcodeParams=$TOK")
CODE=$(printf '%s' "$HDR" | head -1 | awk '{print $2}')
CR=$(printf '%s' "$HDR" | grep -i '^content-range:' | tr -d '\r' | cut -d' ' -f2-)
SZ=$(wc -c < "$WORK/ts-range.bin" | tr -d ' ')
[ "$CODE" = "206" ] && pass "19: Range -> 206" || fail "19: status" "got $CODE want 206"
case $CR in "bytes 0-999/"*) pass "19: Content-Range prefix ($CR)" ;; *) fail "19: Content-Range" "got $CR" ;; esac
[ "$SZ" = "1000" ] && pass "19: body exactly 1000 bytes" || fail "19: body size" "got $SZ want 1000"

# 20: tampered payload -> 400 signature mismatch.
TOKT=$(python3 - "$TOK" <<'PY'
import sys
p, m = sys.argv[1].split(".")
c = "B" if p[1] != "B" else "A"
print(p[:1] + c + p[2:] + "." + m)
PY
)
CODE=$(curl -s -o "$WORK/ts-tampered.txt" -w '%{http_code}' --get "$URL/rest/getTranscodeStream.view" \
	-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" \
	-d "mediaId=$TF2" -d "mediaType=song" -d "transcodeParams=$TOKT")
if [ "$CODE" = "400" ] && grep -q "signature" "$WORK/ts-tampered.txt"; then
	pass "20: tampered token -> 400 (signature mismatch)"
else
	fail "20: tampered token" "code=$CODE body=$(cat "$WORK/ts-tampered.txt")"
fi

# 21: expired token (freshly signed with the known master key) -> 410.
TOKX=$(python3 - "$TF2" "$MKEY" <<'PY'
import base64, hashlib, hmac, json, sys, time
key = hashlib.sha256(sys.argv[2].encode() + b"\x00onzoku:transcode-params:v1").digest()
claim = {"mediaId": sys.argv[1], "mediaType": "song", "profileId": "mp3-320",
         "format": "mp3", "bitrate": 320, "exp": int(time.time()) - 60}
payload = base64.urlsafe_b64encode(json.dumps(claim).encode()).decode().rstrip("=")
mac = base64.urlsafe_b64encode(hmac.new(key, payload.encode(), hashlib.sha256).digest()).decode().rstrip("=")
print(payload + "." + mac)
PY
)
CODE=$(curl -s -o "$WORK/ts-expired.txt" -w '%{http_code}' --get "$URL/rest/getTranscodeStream.view" \
	-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" \
	-d "mediaId=$TF2" -d "mediaType=song" -d "transcodeParams=$TOKX")
if [ "$CODE" = "410" ] && grep -q "expired" "$WORK/ts-expired.txt"; then
	pass "21: expired token -> 410"
else
	fail "21: expired token" "code=$CODE body=$(cat "$WORK/ts-expired.txt")"
fi

# 22: missing token -> 400.
CODE=$(curl -s -o "$WORK/ts-missing.txt" -w '%{http_code}' --get "$URL/rest/getTranscodeStream.view" \
	-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" \
	-d "mediaId=$TF2" -d "mediaType=song")
if [ "$CODE" = "400" ] && grep -q "malformed" "$WORK/ts-missing.txt"; then
	pass "22: missing token -> 400"
else
	fail "22: missing token" "code=$CODE body=$(cat "$WORK/ts-missing.txt")"
fi

# =====================================================================
# Phase 11 — estimateContentLength (item 23, delta v1.46)
# =====================================================================
echo ""
echo "== phase 11: estimateContentLength upper bound (delta v1.46) =="

# 23: estimateContentLength=true -> the server declares an estimated
# Content-Length, sized as an upper bound on the real encoded body
# (a declared length shorter than the body truncates the tail and
# drops the cache entry). The encode must run to a clean exit and
# write its cache entry; the default stays chunked.
DUR23=$(dbq "select duration from media_file where id='$TA2'")
HDR=$(curl -sS -D - -o "$WORK/est23.bin" --get "$URL/rest/stream.view" \
	-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" \
	-d "id=$TA2" -d "format=opus" -d "maxBitRate=128" \
	-d "estimateContentLength=true")
CODE=$(printf '%s' "$HDR" | head -1 | awk '{print $2}')
CL23=$(printf '%s' "$HDR" | grep -i '^content-length:' | tr -d '\r' | awk '{print $2}')
[ "$CODE" = "200" ] && pass "23: estimateContentLength -> 200" || fail "23: status" "got $CODE want 200"
[ -n "$CL23" ] && pass "23: Content-Length declared ($CL23)" || fail "23: Content-Length" "absent"
SZ23=$(wc -c < "$WORK/est23.bin" | tr -d ' ')
EXP23=$(python3 -c "import sys; print(int(float(sys.argv[1])*128*125*1.25))" "$DUR23")
NOM23=$(python3 -c "import sys; print(int(float(sys.argv[1])*128*125))" "$DUR23")
if [ -n "$CL23" ] && [ "$CL23" -gt "$NOM23" ] 2>/dev/null; then
	pass "23: estimate scaled above nominal ($CL23 > $NOM23)"
else
	fail "23: scaling" "CL=$CL23 nominal=$NOM23"
fi
if [ -n "$CL23" ] && [ "$SZ23" -le "$CL23" ]; then
	pass "23: declared length >= real body ($SZ23 <= $CL23; scaled estimate $EXP23)"
else
	fail "23: upper bound" "body=$SZ23 declared=$CL23 (scaled estimate $EXP23)"
fi
ffmeta "$WORK/est23.bin"
[ "$FM_CODEC" = "opus" ] && pass "23: body decodes (opus, $FM_BR b/s)" || fail "23: ffprobe" "codec=$FM_CODEC"
NTMP=$(ls "$DATA2/transcode"/*.tmp 2>/dev/null | wc -l | tr -d ' ')
NENT=$(ls "$DATA2/transcode" 2>/dev/null | grep -cv '\.tmp$')
if [ "$NTMP" = "0" ] && [ "$NENT" -ge 1 ]; then
	pass "23: encode completed, cache entry written ($NENT entries, no .tmp)"
else
	fail "23: cache entry" "entries=$NENT tmp=$NTMP"
fi

# 23b: default stays chunked — no Content-Length on a full transcode
# stream without the opt-in.
HDR=$(curl -sS -D - -o "$WORK/est23b.bin" --get "$URL/rest/stream.view" \
	-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" \
	-d "id=$TA2" -d "format=mp3" -d "maxBitRate=128")
CODE=$(printf '%s' "$HDR" | head -1 | awk '{print $2}')
NCL23=$(printf '%s' "$HDR" | grep -ci '^content-length:')
if [ "$CODE" = "200" ] && [ "$NCL23" = "0" ]; then
	pass "23b: default stays chunked (no Content-Length)"
else
	fail "23b: default chunked" "code=$CODE content-length-hits=$NCL23"
fi

# =====================================================================
# Phase 12 — 206 seek semantics (item 24, delta v1.46)
# =====================================================================
echo ""
echo "== phase 12: 206 seek semantics (delta v1.46) =="

# 24: an open-ended seek Range with estimateContentLength=true ->
# 206 + Content-Range (total = the declared estimate, which is what
# the client's byte offsets are derived from), chunked, NO
# Content-Length. Pre-fix, the tail re-encode emits the final frame
# even when only a byte or two remain declared (the encoder's
# minimum), the body exceeded the declared remainder, net/http
# aborted the connection, and the client retried the same seek in an
# infinite loop. Chunked + read-to-EOF removes the failure mode;
# closed ranges still declare the exact capped length.
N_MID=$((CL23 / 2))
N_LAST=$((CL23 - 1))
CODE=$(curl -sS -D "$WORK/hdr24.txt" -o "$WORK/seek24.bin" --get "$URL/rest/stream.view" \
	-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" \
	-d "id=$TA2" -d "format=opus" -d "maxBitRate=128" \
	-d "estimateContentLength=true" -H "Range: bytes=$N_MID-" \
	-w '%{http_code}')
RC24=$?
CR24=$(grep -i '^content-range:' "$WORK/hdr24.txt" | tr -d '\r' | sed 's/^[Cc]ontent-[Rr]ange:[[:space:]]*//')
NCL24=$(grep -ci '^content-length:' "$WORK/hdr24.txt")
if [ "$CODE" = "206" ] && [ "$CR24" = "bytes $N_MID-$N_LAST/$CL23" ]; then
	pass "24: open-ended seek -> 206 + Content-Range ($CR24)"
else
	fail "24: open-ended seek" "code=$CODE CR=$CR24 want bytes $N_MID-$N_LAST/$CL23"
fi
if [ "$NCL24" = "0" ]; then
	pass "24: open-ended seek is chunked (no Content-Length)"
else
	fail "24: chunked" "Content-Length present"
fi
ffmeta "$WORK/seek24.bin"
DUR24=$FM_DUR
if [ "$RC24" = "0" ] && [ "$FM_CODEC" = "opus" ] && [ -s "$WORK/seek24.bin" ]; then
	pass "24: tail decodes (opus, ${FM_DUR}s) with clean EOF (curl exit 0)"
else
	fail "24: tail" "rc=$RC24 codec=$FM_CODEC size=$(wc -c < "$WORK/seek24.bin" | tr -d ' ')"
fi

# 24b: seek to the last declared byte — the owner's retry-loop case
# (pre-fix: declared 1 byte, encoder emits the final ~80 ms frame,
# connection aborted, same seek retried every ~330 ms).
CODE=$(curl -sS -D "$WORK/hdr24b.txt" -o "$WORK/seek24b.bin" --get "$URL/rest/stream.view" \
	-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" \
	-d "id=$TA2" -d "format=opus" -d "maxBitRate=128" \
	-d "estimateContentLength=true" -H "Range: bytes=$N_LAST-" \
	-w '%{http_code}')
RC24B=$?
ffmeta "$WORK/seek24b.bin"
if [ "$CODE" = "206" ] && [ "$RC24B" = "0" ] && [ "$FM_CODEC" = "opus" ] && [ -s "$WORK/seek24b.bin" ]; then
	pass "24b: seek to last declared byte -> 206, decodes, clean EOF"
else
	fail "24b: last-byte seek" "code=$CODE rc=$RC24B codec=$FM_CODEC size=$(wc -c < "$WORK/seek24b.bin" | tr -d ' ')"
fi

# 24c: range at/past the declared end -> 416 with bytes */total
# (RFC 7233 §4.1) instead of a clamped seek that re-emits the tail.
CODE=$(curl -sS -D "$WORK/hdr24c.txt" -o "$WORK/seek24c.bin" --get "$URL/rest/stream.view" \
	-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" \
	-d "id=$TA2" -d "format=opus" -d "maxBitRate=128" \
	-d "estimateContentLength=true" -H "Range: bytes=$CL23-" \
	-w '%{http_code}')
CR24C=$(grep -i '^content-range:' "$WORK/hdr24c.txt" | tr -d '\r' | sed 's/^[Cc]ontent-[Rr]ange:[[:space:]]*//')
if [ "$CODE" = "416" ] && [ "$CR24C" = "bytes */$CL23" ]; then
	pass "24c: range at declared end -> 416 ($CR24C)"
else
	fail "24c: 416" "code=$CODE CR=$CR24C want bytes */$CL23"
fi

# 24d: closed range -> exact Content-Length + exact body (the
# LimitReader caps the body at the declared slice).
N_C1=$((N_MID + 999))
CODE=$(curl -sS -D "$WORK/hdr24d.txt" -o "$WORK/seek24d.bin" --get "$URL/rest/stream.view" \
	-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" \
	-d "id=$TA2" -d "format=opus" -d "maxBitRate=128" \
	-d "estimateContentLength=true" -H "Range: bytes=$N_MID-$N_C1" \
	-w '%{http_code}')
CL24D=$(grep -i '^content-length:' "$WORK/hdr24d.txt" | tr -d '\r' | awk '{print $2}')
SZ24D=$(wc -c < "$WORK/seek24d.bin" | tr -d ' ')
if [ "$CODE" = "206" ] && [ "$CL24D" = "1000" ]; then
	pass "24d: closed range -> 206 + exact Content-Length ($CL24D)"
else
	fail "24d: closed CL" "code=$CODE CL=$CL24D want 1000"
fi
[ "$SZ24D" = "1000" ] && pass "24d: closed body is the exact 1000-byte slice" \
	|| fail "24d: closed body" "size=$SZ24D want 1000"

# 24e: the byte->time seek mapping must use the same scaled rate the
# client's byte offsets were derived from (pre-fix it used nominal
# kbps, landing scale× too late — 25% for opus, past EOF for
# end-of-track seeks). N = total/2 must land at ~ D/2.
HALF24=$(python3 -c "import sys; print(float(sys.argv[1]) / 2)" "$DUR23")
if python3 -c "import sys; sys.exit(0 if abs(float(sys.argv[1]) - float(sys.argv[2])) < 0.2 else 1)" \
	"$DUR24" "$HALF24"; then
	pass "24e: seek mapped in estimate space (body ${DUR24}s ~= ${HALF24}s)"
else
	fail "24e: seek mapping" "body=${DUR24}s want ~${HALF24}s (±0.2)"
fi

# =====================================================================
# Graceful shutdown
# =====================================================================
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
echo "m3-pass-pg: $PASS_COUNT passed, $FAIL_COUNT failed"
if [ "$FAIL_COUNT" -eq 0 ]; then
	echo "m3-pass-pg: PASS"
	exit 0
fi
echo "m3-pass-pg: FAIL"
exit 1
