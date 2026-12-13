#!/bin/sh
# Onzoku M4 lyrics conformance harness — Postgres leg (tech-spec delta
# v1.5). Same phases and the same exact assertions as m4-pass.sh, but
# the server runs on ONZOKU_DB=postgres and dbq() goes through psql.
#
#   sh docs/conformance/m4-pass-pg.sh
#
# Phases:
#   1. stored sidecar lyrics (fixture track-a has a .lrc sidecar AND
#      embedded lyrics — sidecar must win):
#        getLyricsBySongId v1: 2 lines, line 0 keeps its start=0
#        attribute, no v2 fields (kind/cueLine/type absent);
#        getLyricsBySongId enhanced=true: songLyrics v2 — kind=main,
#        no cueLine for a line-level source (stored LRC has no real
#        word timing — invented word positions are never emitted);
#        error paths: missing id -> 10, unknown id -> 70.
#   2. legacy classic endpoints (plain lyrics, no error on miss):
#        getLyrics?artist&title -> plain list, raw LRC text verbatim;
#        getLyricsByArtist?artist (no title) -> first stored-lyrics
#        track in path order; unknown artist -> empty list, ok;
#        getLyrics without artist -> 10.
#   3. provider chain (hermetic: local mocks via ONZOKU_LRCLIB_BASE /
#      ONZOKU_LRARED_BASE / ONZOKU_QQ_BASE, same pattern as ONZOKU_CAA_BASE):
#        the walk order is the user's source hierarchy (delta v1.23;
#        default chain lrclib, lrc.red, qq). Classic requests: first
#        real hit wins and stops. Enhanced requests prioritize word
#        sync (delta v1.24): a line-level hit is held as fallback and
#        the walk keeps looking — a word-synced hit from a lower-
#        ranked source beats a line hit from a higher-ranked one:
#        track B: LRCLIB word-synced hit (first rung) -> provenance
#        source=lrclib timing=word (delta v1.21); repeat -> disk
#        cache (no second provider hit, provenance replayed);
#        track C: all three miss -> empty, no error, legacy
#        getLyrics on the same track -> empty list;
#        track D: LRCLIB miss -> lrc.red line-synced hit (byModel null
#        passes) held as fallback -> the walk keeps looking (QQ
#        misses) -> synced payload, no cueLine (line-level source,
#        delta v1.13), source=lrc.red timing=line; repeat -> cache;
#        track E: LRCLIB line hit is held as fallback -> the walk
#        keeps looking -> lrc.red's word-synced record wins (word
#        sync prioritized, delta v1.24), its TTML carries two
#        voices -> agents[] + per-cueLine agentId (delta v1.18);
#        repeat -> the upgraded word entry is final (cache);
#        track F: line-level from every source -> the walk consults
#        all three, the first line hit in walk order (LRCLIB) is the
#        fallback and stays the result;
#        track G: lrc.red word-synced record with byModel=true is
#        skipped before any file fetch (delta v1.21) -> the walk
#        falls through to QQ -> miss;
#        track H: lrc.red line hit is held as fallback -> the walk
#        keeps looking -> QQ's word-synced record wins (per-char QRC
#        cues) and upgrades the entry; a user preference (qq first,
#        both others off) then serves the final word entry from
#        cache (replayed, no provider hit);
#        track I: LRCLIB line-level with the instrumental flag is
#        held as fallback, the walk misses the rest ->
#        source=lrclib timing=line instrumental=true;
#        track K: LRCLIB line hit under the default classic chain;
#        with off:lrclib the walk reaches lrc.red's word-synced
#        record and upgrades the entry (delta v1.23);
#        getLyricProviders/setLyricProviders: default rows, order +
#        disable, error codes (delta v1.23);
#        mock hit counts pinned per track.
#
# Differences from m4-pass.sh (the SQLite leg):
#   - dbq() runs psql inside the PG container (docker exec ... psql),
#     so the host needs docker, not a psql client.
#   - The test database (M4P_PG_DB) is dropped and recreated before
#     the run; the server's own Migrate builds the schema.
#   - The stored-lyrics shape check goes through jsonb operators
#     (jsonb_array_length / ->0->>'key'); this also proves the
#     rewriter handles the legacy-lyrics query (IFNULL, IN (SELECT),
#     literal LIMIT 100) on PG.
#
# Dependencies: go (builds with -tags sqlite_fts5), curl, jq, python3
# (lyrics mock), docker, a running postgres:16 (docker-compose.yml or
# the onzoku-pg container), coreutils.
#
# Environment:
#   M4P_PORT         server port               (default 4240)
#   M4P_MOCK_PORT    lyrics mock               (default 4241)
#   M4P_PG_CONTAINER container exposing psql   (default onzoku-pg)
#   M4P_PG_USER      psql superuser            (default onzoku)
#   M4P_PG_HOSTPORT  DSN host                  (default 127.0.0.1:5432)
#   M4P_PG_DB        test database             (default onzoku_m4)
#
# Exit: 0 when every check passed, 1 otherwise. On failure the scratch
# workdir (logs + mock hit log) is kept and its path is printed.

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

PORT="${M4P_PORT:-4240}"
MOCK_PORT="${M4P_MOCK_PORT:-4241}"
URL="http://localhost:$PORT"
MKEY="0123456789abcdef0123456789abcdef"
V="1.16.1"
C="onzoku-m4-pg"
U="admin"
P="password"

PG_CONTAINER="${M4P_PG_CONTAINER:-onzoku-pg}"
PG_USER="${M4P_PG_USER:-onzoku}"
PG_HOSTPORT="${M4P_PG_HOSTPORT:-127.0.0.1:5432}"
PG_DB="${M4P_PG_DB:-onzoku_m4}"
PG_DSN="postgres://onzoku:onzoku@$PG_HOSTPORT/$PG_DB"

PASS_COUNT=0
FAIL_COUNT=0
SRV_PID=""
MOCK_PID=""
WORK=""

pass() { PASS_COUNT=$((PASS_COUNT + 1)); echo "PASS  $1"; }
fail() { FAIL_COUNT=$((FAIL_COUNT + 1)); echo "FAIL  $1  $2"; }
note() { echo "      $*"; }

cleanup() {
	if [ -n "${SRV_PID:-}" ] && kill -0 "$SRV_PID" 2>/dev/null; then
		kill -9 "$SRV_PID" 2>/dev/null
		wait "$SRV_PID" 2>/dev/null
	fi
	if [ -n "${MOCK_PID:-}" ] && kill -0 "$MOCK_PID" 2>/dev/null; then
		kill "$MOCK_PID" 2>/dev/null
		wait "$MOCK_PID" 2>/dev/null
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
for tool in go curl jq python3 docker; do
	if ! command -v "$tool" >/dev/null 2>&1; then
		echo "m4-pass-pg: missing dependency: $tool" >&2
		exit 1
	fi
done
if ! docker ps --format '{{.Names}}' 2>/dev/null | grep -qx "$PG_CONTAINER"; then
	echo "m4-pass-pg: PG container '$PG_CONTAINER' not running (docker compose up -d?)" >&2
	exit 1
fi
[ -d "$FIX" ] || { echo "m4-pass-pg: fixtures missing at $FIX (run test/data/fixtures/generate.sh)" >&2; exit 1; }

# --- scratch space ---
WORK=$(mktemp -d /tmp/opencode/onzoku-m4-pass-pg.XXXXXX)
DATA1="$WORK/data1"
: > "$WORK/dbq.err"

# --- psql access: docker exec into the PG container ---
pgo() { # $1 db $2 sql
	docker exec "$PG_CONTAINER" psql -U "$PG_USER" -d "$1" -At -c "$2"
}

freshdb() { # drop + recreate the test database
	pgo postgres "drop database if exists $PG_DB" >/dev/null 2>&1
	if ! pgo postgres "create database $PG_DB" >/dev/null 2>&1; then
		echo "m4-pass-pg: failed to create database $PG_DB" >&2
		exit 1
	fi
}

# dbq <sql> — one psql read against $PG_DB (stderr captured so SQL
# errors can't pass silently as empty results)
dbq() {
	pgo "$PG_DB" "$1" 2>>"$WORK/dbq.err"
}

# --- server lifecycle ---
start_server() { # $1 data-dir $2 lib-env-value $3 logfile [$4 KEY=VAL ...]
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


# sr <jq expr> — apply to the last API response (R)
sr() {
	printf '%s' "$R" | jq -r "$1"
}

# check <label> <jq expr> <want>
check() {
	local got
	got=$(sr "$2")
	if [ "$got" = "$3" ]; then
		pass "$1"
	else
		fail "$1" "got $got want $3"
	fi
}

# --- build ---
echo "building onzoku (sqlite_fts5)..."
(cd "$REPO" && go build -tags sqlite_fts5 -o "$WORK/onzoku" ./cmd/main) || {
	echo "m4-pass-pg: build failed" >&2
	exit 1
}

# --- preflight: ports free ---
for pr in "$PORT" "$MOCK_PORT"; do
	if curl -s --max-time 1 "http://localhost:$pr/" >/dev/null 2>&1; then
		echo "m4-pass-pg: port $pr already serving; set M4P_PORT / M4P_MOCK_PORT" >&2
		exit 1
	fi
done

# =====================================================================
# Phase 0 — hermetic lyrics provider mock (LRCLIB + lrc.red + QQ)
# =====================================================================
# /api/get (live LRCLIB shape) keyed by track_name:
#   Track B -> single synced result object (200) incl. a word-synced
#              lyricsfile; Tracks E/F/I/K -> line-level (I carries
#              instrumental=true, delta v1.21 provenance);
#              Track C/D/G/H -> 404.
#   The request's duration param is recorded (matching precision).
# /search.json + /s/{isrc}.* (lrc.red shape) keyed by q:
#   "Test Artist Track D" -> one hit (isrc LRCRED0000001) whose track
#              record is line-synced (files.lrc, no word entries);
#   "Test Artist Track E" -> one hit (isrc LRCRED0000002), word-synced
#              (lrc with inline word markers + lyricsfile);
#   "Test Artist Track F" -> one hit (isrc LRCRED0000003), line-synced;
#   "Test Artist Track G" -> one hit (isrc LRCRED0000004), word-synced
#              but byModel=true on .song.json (delta v1.21: must be
#              skipped before any file fetch);
#   "Test Artist Track H" -> one hit (isrc LRCRED0000005), line-synced
#              (QQ's word-synced record must displace it);
#   /s/{isrc}.song.json -> {"byModel": null|true} (the delta v1.21
#              model-generated check);
#   anything else -> empty hits.
# POST /cgi-bin/musics.fcg (QQ shape, delta v1.21): the sign is
#   verified against the exact request body (a mismatch is logged as a
#   hit). "Track H Test Artist" -> song QQMIDH with a word-synced QRC
#   payload (per-character onsets, each marker following the character
#   it times); "Track F Test Artist" -> QQMIDF, line-level; anything
#   else -> empty search.
# Every request is appended to $WORK/hits.txt as "lrc <name> dur=<n>"
# / "red <path>" / "qq <kind> <arg>" so the harness can pin the hit
# counts (cache proof).
cat > "$WORK/lyricsmock.py" <<'PY'
import http.server, json, sys
from urllib.parse import urlparse, parse_qs

port = int(sys.argv[1])
hits = open(sys.argv[2], "a", buffering=1)

# Word-synced lyricsfile (the LRCLIB open format) for Track B: words
# carry their trailing separator and concatenate to the line text.
LF_B = """version: '1.0'
metadata:
  title: Track B
  artist: Test Artist
  language: en
lines:
- text: provider synced line
  start_ms: 3250
  end_ms: 4500
  words:
  - text: 'provider '
    start_ms: 3250
  - text: 'synced '
    start_ms: 3550
  - text: 'line'
    start_ms: 3850
- text: another line
  start_ms: 4500
  end_ms: 5000
  words:
  - text: 'another '
    start_ms: 4500
  - text: 'line'
    start_ms: 4800
"""

LRC = {
    "Track B": {"trackName": "Track B", "artistName": "Test Artist",
                "syncedLyrics": "[00:03.25] provider synced line\n[00:04.50] another line",
                "plainLyrics": "provider plain", "instrumental": False,
                "lyricsfile": LF_B},
    # Track E: line-level only (no lyricsfile). Under the v1.24
    # word-priority walk this record is held as a fallback; the walk
    # keeps looking and lrc.red's word-synced record wins.
    "Track E": {"trackName": "Track E", "artistName": "Test Artist",
                "syncedLyrics": "[00:00.50] e line one\n[00:01.25] e line two",
                "plainLyrics": "e plain", "instrumental": False},
    # Track F: line-level only — every source is line-level here; the
    # v1.24 walk consults all three and the first line hit in walk
    # order (LRCLIB) is the fallback and the result.
    "Track F": {"trackName": "Track F", "artistName": "Test Artist",
                "syncedLyrics":
                "[00:01.00] f lrclib line one\n[00:02.00] f lrclib line two",
                "plainLyrics": "f plain", "instrumental": False},
    # Track I: line-level with the real instrumental flag (delta
    # v1.21) — provenance must replay it (timing=line,
    # instrumental=true).
    "Track I": {"trackName": "Track I", "artistName": "Test Artist",
                "syncedLyrics":
                "[00:01.00] i line one\n[00:02.00] i line two",
                "plainLyrics": "i plain", "instrumental": True},
    # Track K: line-level only — the v1.23 preference target. The
    # default classic chain serves this line record (first hit wins);
    # a user preference that puts lrc.red first (LRCLIB off) serves
    # LRCRED0000006's word-synced record instead.
    "Track K": {"trackName": "Track K", "artistName": "Test Artist",
                "syncedLyrics":
                "[00:01.00] k lrclib line one\n[00:02.00] k lrclib line two",
                "plainLyrics": "k plain", "instrumental": False},
}
# lrc.red data: one line-synced track (Track D). No word entries —
# a line-level source must never produce a cueLine (delta v1.13).
RED_SEARCH = {
    "Test Artist Track D": {"hits": [
        {"isrc": "LRCRED0000001", "title": "Track D",
         "artist": "Test Artist", "duration": 4.0}], "next": None},
    "Test Artist Track E": {"hits": [
        {"isrc": "LRCRED0000002", "title": "Track E",
         "artist": "Test Artist", "duration": 2.0}], "next": None},
    "Test Artist Track F": {"hits": [
        {"isrc": "LRCRED0000003", "title": "Track F",
         "artist": "Test Artist", "duration": 3.0}], "next": None},
    # Track G: word-synced but byModel=true (.song.json) — must be
    # skipped before any file fetch (delta v1.21).
    "Test Artist Track G": {"hits": [
        {"isrc": "LRCRED0000004", "title": "Track G",
         "artist": "Test Artist", "duration": 2.0}], "next": None},
    # Track H: line-synced — under the v1.24 word-priority walk this
    # record is held as a fallback (LRCLIB misses; it is the first
    # line hit), the walk keeps looking and QQ's word-synced record
    # wins.
    "Test Artist Track H": {"hits": [
        {"isrc": "LRCRED0000005", "title": "Track H",
         "artist": "Test Artist", "duration": 2.0}], "next": None},
    # Track K: word-synced — the v1.23 preference target (see LRC
    # Track K): only served when the user's walk reaches lrc.red.
    "Test Artist Track K": {"hits": [
        {"isrc": "LRCRED0000006", "title": "Track K",
         "artist": "Test Artist", "duration": 4.0}], "next": None},
}
RED_TRACK = {
    # Track A's stored ISRC, served under a drifted title (brackets
    # vs parens / "deluxe" styling): the v1.19 direct hit must not
    # round-trip the title, so no search is ever asked for Track A.
    "USX120000001": {"isrc": "USX120000001", "title": "Track A (deluxe)",
                     "artist": "Test Artist", "duration": 2.0,
                     "sync": "line", "page": "/s/USX120000001",
                     "files": {"lrc": "/s/USX120000001.lrc"}},
    "LRCRED0000001": {"isrc": "LRCRED0000001", "title": "Track D",
                      "artist": "Test Artist", "sync": "line",
                      "page": "/s/LRCRED0000001",
                      "files": {"lrc": "/s/LRCRED0000001.lrc"}},
    "LRCRED0000002": {"isrc": "LRCRED0000002", "title": "Track E",
                      "artist": "Test Artist", "sync": "word",
                      "page": "/s/LRCRED0000002",
                      "files": {"lrc": "/s/LRCRED0000002.lrc",
                                 "lyricsfile":
                                 "/s/LRCRED0000002.lyricsfile.yaml",
                                 "ttml": "/s/LRCRED0000002.ttml"}},
    "LRCRED0000003": {"isrc": "LRCRED0000003", "title": "Track F",
                      "artist": "Test Artist", "sync": "line",
                      "page": "/s/LRCRED0000003",
                      "files": {"lrc": "/s/LRCRED0000003.lrc"}},
    "LRCRED0000004": {"isrc": "LRCRED0000004", "title": "Track G",
                      "artist": "Test Artist", "sync": "word",
                      "page": "/s/LRCRED0000004",
                      "files": {"lrc": "/s/LRCRED0000004.lrc",
                                 "lyricsfile":
                                 "/s/LRCRED0000004.lyricsfile.yaml",
                                 "ttml": "/s/LRCRED0000004.ttml"}},
    "LRCRED0000005": {"isrc": "LRCRED0000005", "title": "Track H",
                      "artist": "Test Artist", "sync": "line",
                      "page": "/s/LRCRED0000005",
                      "files": {"lrc": "/s/LRCRED0000005.lrc"}},
    # Track K: word-synced (v1.23 preference target). No TTML — a
    # solo track, agents[] stays omitted (never invented).
    "LRCRED0000006": {"isrc": "LRCRED0000006", "title": "Track K",
                      "artist": "Test Artist", "sync": "word",
                      "page": "/s/LRCRED0000006",
                      "files": {"lrc": "/s/LRCRED0000006.lrc",
                                 "lyricsfile":
                                 "/s/LRCRED0000006.lyricsfile.yaml"}},
}
# byModel (delta v1.21): GET /s/{isrc}.song.json. Only an explicit
# true skips the record (Track G); null keeps it (everything else).
RED_SONG = {
    "USX120000001": {"byModel": None},
    "LRCRED0000001": {"byModel": None},
    "LRCRED0000002": {"byModel": None},
    "LRCRED0000003": {"byModel": None},
    "LRCRED0000004": {"byModel": True},
    "LRCRED0000005": {"byModel": None},
    "LRCRED0000006": {"byModel": None},
}
# Word-synced lyricsfile for Track E (the enhanced chain must prefer
# this over LRCLIB's line-level record — delta v1.15).
LF_E = """version: '1.0'
metadata:
  title: Track E
  artist: Test Artist
  language: en
lines:
- text: e line one
  start_ms: 500
  end_ms: 1200
  words:
  - text: 'e '
    start_ms: 500
  - text: 'line'
    start_ms: 750
  - text: ' one'
    start_ms: 1000
- text: e line two
  start_ms: 1200
  end_ms: 1900
  words:
  - text: 'e '
    start_ms: 1200
  - text: 'line'
    start_ms: 1450
  - text: ' two'
    start_ms: 1700
"""
# Word-timed TTML for Track E (delta v1.18): two voices, one x-bg
# group. Line 1 -> v1, line 2 -> v2 (the first v2 line). The x-bg
# group's start (800 ms) matches no lyricsfile line, so it is
# attributed but never rendered — it still exercises the x-bg parse.
TTML_E = """<tt xmlns=\"http://www.w3.org/ns/ttml\" xmlns:ttm=\"http://www.w3.org/ns/ttml#metadata\">
<head><metadata><ttm:agent type=\"person\" xml:id=\"v1\"/><ttm:agent type=\"person\" xml:id=\"v2\"/></metadata></head>
<body><p begin=\"0.500\" ttm:agent=\"v1\"><span begin=\"0.500\">e</span><span begin=\"0.750\">line</span><span begin=\"1.000\">one</span><span ttm:role=\"x-bg\"><span begin=\"0.800\">ooh</span></span></p>
<p begin=\"1.200\" ttm:agent=\"v2\"><span begin=\"1.200\">e</span><span begin=\"1.450\">line</span><span begin=\"1.700\">two</span></p></body>
</tt>"""

# Word-synced lyricsfile for Track K (delta v1.23 preference target):
# served only when the user's walk reaches lrc.red.
LF_K = """version: '1.0'
metadata:
  title: Track K
  artist: Test Artist
  language: en
lines:
- text: k word one
  start_ms: 1000
  end_ms: 1500
  words:
  - text: 'k '
    start_ms: 1000
  - text: 'word'
    start_ms: 1150
  - text: ' one'
    start_ms: 1350
- text: k word two
  start_ms: 2000
  end_ms: 2500
  words:
  - text: 'k '
    start_ms: 2000
  - text: 'word'
    start_ms: 2150
  - text: ' two'
    start_ms: 2350
"""

RED_FILES = {
    # line-synced .lrc for track-a's drifted-title record (v1.19)
    "/s/USX120000001.lrc": ("text/plain",
                            "[00:00.50] a red direct one\n"
                            "[00:01.00] a red direct two"),
    "/s/LRCRED0000001.lrc": ("text/plain",
                             "[00:01.00] lrc red line1\n[00:02.50] lrc red line2"),
    # word-synced .lrc: inline <mm:ss.xx> word markers in the line
    # text (stripped on fetch; word timing comes from the lyricsfile)
    "/s/LRCRED0000002.lrc": ("text/plain",
                             "[00:00.50]<00:00.50>e <00:00.75>line "
                             "<00:01.00>one\n[00:01.25] e line two"),
    "/s/LRCRED0000002.lyricsfile.yaml": ("application/yaml", LF_E),
    "/s/LRCRED0000002.ttml": ("application/ttml+xml", TTML_E),
    # Track F: line-synced — the v1.24 walk consults it (line hit,
    # noted; the fallback stays LRCLIB's earlier line hit).
    "/s/LRCRED0000003.lrc": ("text/plain",
                             "[00:01.00] f red line one\n"
                             "[00:02.00] f red line two"),
    # Track H: line-synced — the v1.24 walk holds it as the fallback
    # (LRCLIB misses), then QQ's word-synced record wins.
    "/s/LRCRED0000005.lrc": ("text/plain",
                             "[00:01.00] h red line one\n"
                             "[00:02.00] h red line two"),
    # Track K: word-synced (v1.23 preference target)
    "/s/LRCRED0000006.lrc": ("text/plain",
                             "[00:01.00]<00:01.00>k <00:01.15>word "
                             "<00:01.35>one\n[00:02.00] k word two"),
    "/s/LRCRED0000006.lyricsfile.yaml": ("application/yaml", LF_K),
}
# QQ Music (delta v1.21, last-resort lane): search keyed by
# "<title> <artist>"; lyric payloads keyed by songmid.
#   QQMIDH -> word-synced QRC: per-token onsets, the marker follows
#             the token it times (whitespace times itself as a token;
#             CJK line -> the lyricsfile is lang zh).
#   QQMIDF -> line-level (no word markers): rank 1, must not beat a
#             line-level winner (a tie keeps the earlier source).
QQ_SEARCH = {
    "Track H Test Artist": [{"mid": "QQMIDH", "title": "Track H",
                             "singer": [{"name": "Test Artist"}],
                             "interval": 2}],
    "Track F Test Artist": [{"mid": "QQMIDF", "title": "Track F",
                             "singer": [{"name": "Test Artist"}],
                             "interval": 3}],
}
QQ_LYRIC = {
    "QQMIDH": ("[1000,800]\u6674(1000,300)\u5929(1300,500)\n"
               "[2000,1200]go(2000,400) (2400,100)home(2500,700)"),
    "QQMIDF": "[1000,1000]f qq line one\n[2000,1000]f qq line two",
}
import hashlib, base64 as _b64
def qq_sign(body):
    h = hashlib.sha1(body).hexdigest().upper()
    p1 = "".join(h[i] for i in (23, 14, 6, 36, 16, 7, 19))
    scramble = bytes([89, 39, 179, 150, 218, 82, 58, 252, 177, 52,
                      186, 123, 120, 64, 242, 133, 143, 161, 121, 179])
    raw = bytes(scramble[i] ^ int(h[i*2:i*2+2], 16) for i in range(20))
    b64 = _b64.b64encode(raw).decode().translate(
        str.maketrans("", "", "/+="))
    p2 = "".join(h[i] for i in (16, 1, 32, 12, 19, 27, 8, 5))
    return ("zzc" + p1 + b64 + p2).lower()

class H(http.server.BaseHTTPRequestHandler):
    def do_GET(self):
        u = urlparse(self.path)
        q = parse_qs(u.query)
        suffix = ""
        if u.path == "/api/get":
            name = q.get("track_name", [""])[0]
            suffix = " dur=" + q.get("duration", [""])[0]
            r = LRC.get(name)
            if r is None:
                self.send_response(404)
                body = json.dumps({"message": "Failed to find specified track",
                                   "name": "TrackNotFound", "statusCode": 404}).encode()
            else:
                self.send_response(200)
                body = json.dumps(r).encode()
            tag = "lrc"
        elif u.path == "/search.json":
            name = q.get("q", [""])[0]
            self.send_response(200)
            body = json.dumps(RED_SEARCH.get(name, {"hits": [], "next": None})).encode()
            tag = "red"
        elif u.path.startswith("/s/") and u.path.endswith(".song.json"):
            # delta v1.21: the model-generated check (byModel)
            isrc = u.path[3:-10]
            s = RED_SONG.get(isrc)
            if s is None:
                self.send_response(404)
                self.end_headers()
                hits.write("red " + u.path + "\n")
                return
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(json.dumps(s).encode())
            hits.write("red " + u.path + "\n")
            return
        elif u.path.startswith("/s/") and u.path.endswith(".json"):
            isrc = u.path[3:-5]
            self.send_response(200)
            t = RED_TRACK.get(isrc)
            body = (json.dumps(t) if t is not None else
                    json.dumps({"message": "Not in the catalog."})).encode()
            self.send_header("Content-Type", "application/json")
            self.end_headers()
            self.wfile.write(body)
            hits.write("red " + u.path + "\n")
            return
        elif u.path.startswith("/s/") and (
                u.path.endswith(".lrc") or u.path.endswith(".yaml") or
                u.path.endswith(".ttml")):
            f = RED_FILES.get(u.path)
            self.send_response(200)
            body = f[1].encode()
            self.send_header("Content-Type", f[0])
            self.end_headers()
            self.wfile.write(body)
            hits.write("red " + u.path + "\n")
            return
        else:
            name, body, tag = "?", b"{}", "?"
        hits.write(tag + " " + name + suffix + "\n")
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(body)
    def do_POST(self):
        u = urlparse(self.path)
        if u.path != "/cgi-bin/musics.fcg":
            self.send_response(404)
            self.end_headers()
            return
        body = self.rfile.read(int(self.headers.get("Content-Length", "0")))
        if parse_qs(u.query).get("sign", [""])[0] != qq_sign(body):
            hits.write("qq badsign\n")
        req = json.loads(body.decode())
        key, data = "comm", {}
        for k, call in req.items():
            if k == "comm":
                continue
            key = k
            method = call.get("method", "")
            param = call.get("param") or {}
            if method == "DoSearchForQQMusicMobile":
                q = str(param.get("query", ""))
                hits.write("qq search " + q + "\n")
                data = {"body": {"item_song": QQ_SEARCH.get(q, [])}}
            elif method == "GetPlayLyricInfo":
                mid = str(param.get("songmid", ""))
                hits.write("qq lyric " + mid + "\n")
                data = {"qrc": 1, "lyric": QQ_LYRIC.get(mid, "")}
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(json.dumps({"code": 0,
                                     key: {"code": 0, "data": data}}).encode())
    def log_message(self, *a):
        pass

http.server.HTTPServer(("127.0.0.1", port), H).serve_forever()
PY
python3 "$WORK/lyricsmock.py" "$MOCK_PORT" "$WORK/hits.txt" &
MOCK_PID=$!
sleep 0.3
curl -s --max-time 2 "http://127.0.0.1:$MOCK_PORT/api/get?track_name=preflight" >/dev/null 2>&1 || {
	echo "m4-pass-pg: lyrics mock did not come up on :$MOCK_PORT" >&2
	exit 1
}
# preflight touched the counter; the phase 3 counts are relative
LRC_PREFLIGHT=$(grep -c '^lrc' "$WORK/hits.txt" || true)

# =====================================================================
# Phase 1 — stored sidecar lyrics: v1 + v2 payloads
# =====================================================================
echo ""
echo "== phase 1: getLyricsBySongId — stored sidecar (v1 + enhanced v2) =="

LIB="$WORK/lib"
rm -rf "$LIB" "$DATA1"
cp -a "$FIX" "$LIB"
freshdb

start_server "$DATA1" "$LIB" "$WORK/srv-1.log" \
	ONZOKU_LRCLIB_BASE="http://127.0.0.1:$MOCK_PORT/api/get" \
	ONZOKU_LRARED_BASE="http://127.0.0.1:$MOCK_PORT" \
	ONZOKU_QQ_BASE="http://127.0.0.1:$MOCK_PORT/cgi-bin/musics.fcg"
wait_ping || { fail "phase 1 boot" "ping timeout"; exit 1; }
pass "phase 1 boot (auto-scan on first boot)"

if wait_done 120; then
	pass "first scan completed"
else
	fail "first scan" "timed out: $LAST_ST"
fi

# track-a stores BOTH the sidecar and the embedded lyric, sidecar first
# (preference order — the API must serve the sidecar text).
row=$(dbq "select jsonb_array_length(lyrics) || '|' || (lyrics->0->>'source') || '|' || substr(lyrics->0->>'text', 1, 14) from media_file where path='$LIB/album1/track-a.flac'")
ln=${row%%|*}; rest=${row#*|}; src=${rest%%|*}; prefix=${rest#*|}
if [ "$ln" = "2" ] && [ "$src" = "sidecar:$LIB/album1/track-a.flac.lrc" ] && [ "$prefix" = "[00:00.00] fix" ]; then
	pass "stored lyrics: [sidecar, embedded] in preference order (jsonb)"
else
	fail "stored lyrics shape" "$row"
fi

TAID=$(dbq "select id from media_file where path='$LIB/album1/track-a.flac'")
TBID=$(dbq "select id from media_file where path='$LIB/album1/track-b.ogg'")
TCID=$(dbq "select id from media_file where path='$LIB/album1/track-c.opus'")
TDID=$(dbq "select id from media_file where path='$LIB/album1/track-d.m4a'")
TEID=$(dbq "select id from media_file where path='$LIB/album1/track-e.aac'")
TKID=$(dbq "select id from media_file where path='$LIB/album1/track-k.mp3'")
[ -n "$TAID" ] && [ -n "$TBID" ] && [ -n "$TCID" ] && [ -n "$TDID" ] && [ -n "$TEID" ] && [ -n "$TKID" ] || {
	fail "phase 1" "track ids missing"; exit 1;
}

# --- v1 payload: sidecar wins, line 0 keeps start=0, no v2 fields ---
R=$(api getLyricsBySongId -d "id=$TAID")
check "v1: status ok" '.["subsonic-response"].status' "ok"
check "v1: one structuredLyrics" '.["subsonic-response"].lyricsList.structuredLyrics | length' "1"
check "v1: displayArtist" '.["subsonic-response"].lyricsList.structuredLyrics[0].displayArtist' "Test Artist"
check "v1: displayTitle" '.["subsonic-response"].lyricsList.structuredLyrics[0].displayTitle' "Track A"
check "v1: synced" '.["subsonic-response"].lyricsList.structuredLyrics[0].synced' "true"
check "v1: 2 lines" '.["subsonic-response"].lyricsList.structuredLyrics[0].line | length' "2"
check "v1: line 0 start=0 (attribute kept)" '.["subsonic-response"].lyricsList.structuredLyrics[0].line[0].start' "0"
check "v1: line 0 value (sidecar text)" '.["subsonic-response"].lyricsList.structuredLyrics[0].line[0].value' "fixture sidecar lyrics"
check "v1: line 1 start=1000" '.["subsonic-response"].lyricsList.structuredLyrics[0].line[1].start' "1000"
check "v1: line 1 value" '.["subsonic-response"].lyricsList.structuredLyrics[0].line[1].value' "second line"
check "v1: no kind (v2 field gated)" '.["subsonic-response"].lyricsList.structuredLyrics[0].kind' "null"
check "v1: no cueLine (v2 field gated)" '.["subsonic-response"].lyricsList.structuredLyrics[0].cueLine' "null"
check "v1: no line type (none in LRC)" '.["subsonic-response"].lyricsList.structuredLyrics[0].line[0].type' "null"
check "v1: no provenance source (v1 stays pure)" '.["subsonic-response"].lyricsList.structuredLyrics[0].source' "null"
check "v1: no provenance timing (v1 stays pure)" '.["subsonic-response"].lyricsList.structuredLyrics[0].timing' "null"

# --- v2 payload (enhanced=true): kind, line-level timing, no cueLine ---
# Enhanced consults the provider even though stored lyrics exist
# (§7 preference: only a word-synced provider result would displace
# them). The mock 404s Track A on LRCLIB; the lrc.red ISRC direct
# hit (the mock serves it under a drifted title — v1.19) is
# line-level, so the v1.24 word-priority walk holds it as a fallback
# and keeps looking — the QQ search misses and the fallback stands.
# Stored still wins: the provider result is line-synced. The probe
# adds one lrc hit and three red hits to the phase-3 provider
# counters: the direct hit (record + .song.json byModel check, delta
# v1.21 + .lrc; no search, delta v1.19) — plus one QQ search (miss).
R=$(api getLyricsBySongId -d "id=$TAID" -d "enhanced=true")
SL='.["subsonic-response"].lyricsList.structuredLyrics[0]'
check "v2: kind=main" "$SL.kind" "main"
check "v2: no cueLine (line-level source, no word timing)" "$SL.cueLine" "null"
check "v2: line 0 keeps start" "$SL.line[0].start" "0"
check "v2: line 1 keeps start" "$SL.line[1].start" "1000"
check "v2: provenance source (stored: sidecar path)" "$SL.source" "stored:sidecar:$LIB/album1/track-a.flac.lrc"
check "v2: provenance timing (stored LRC is line-level)" "$SL.timing" "line"
check "v2: no instrumental flag (stored lyrics never carry it)" "$SL.instrumental" "null"

# v1.19 pin: the direct ISRC hit is served despite the catalog title
# drift ("Track A (deluxe)") — the record + its .lrc are fetched
# straight off /s/, and the search is never asked for Track A.
# v1.21: the byModel check (.song.json) runs on the direct path too
# (null keeps the record).
if grep -q '^red /s/USX120000001.json$' "$WORK/hits.txt" &&
   grep -q '^red /s/USX120000001.song.json$' "$WORK/hits.txt" &&
   grep -q '^red /s/USX120000001.lrc$' "$WORK/hits.txt" &&
   ! grep -q '^red Test Artist Track A$' "$WORK/hits.txt"; then
	pass "v1.19: ISRC direct hit under a drifted title (no search, byModel null)"
else
	fail "v1.19: direct title drift" "want red /s/USX120000001.json + .song.json + .lrc, no 'red Test Artist Track A' search"
fi

# --- error paths ---
R=$(api getLyricsBySongId)
check "missing id -> error 10" '.["subsonic-response"].error.code' "10"
R=$(api getLyricsBySongId -d "id=nope")
check "unknown id -> error 70 (DataNotFound)" '.["subsonic-response"].error.code' "70"

# =====================================================================
# Phase 2 — legacy classic endpoints (plain lyrics)
# =====================================================================
echo ""
echo "== phase 2: getLyrics / getLyricsByArtist (plain, classic) =="

R=$(api getLyrics -d "artist=Test%20Artist" -d "title=Track%20A")
check "getLyrics: status ok" '.["subsonic-response"].status' "ok"
check "getLyrics: one plain lyric" '.["subsonic-response"].lyricsList.lyrics | length' "1"
check "getLyrics: artist attr" '.["subsonic-response"].lyricsList.lyrics[0].artist' "Test Artist"
check "getLyrics: title attr" '.["subsonic-response"].lyricsList.lyrics[0].title' "Track A"
EXP=$(cat "$LIB/album1/track-a.flac.lrc")
GOT=$(sr '.["subsonic-response"].lyricsList.lyrics[0].value | sub("(\\n)+$"; "")')
if [ "$GOT" = "$EXP" ]; then
	pass "getLyrics: raw LRC text verbatim"
else
	fail "getLyrics: value" "got $GOT want $EXP"
fi

# artist only: first stored-lyrics track in path order (track-a)
R=$(api getLyricsByArtist -d "artist=Test%20Artist")
check "getLyricsByArtist: resolves to Track A" '.["subsonic-response"].lyricsList.lyrics[0].title' "Track A"
GOT=$(sr '.["subsonic-response"].lyricsList.lyrics[0].value | sub("(\\n)+$"; "")')
if [ "$GOT" = "$EXP" ]; then
	pass "getLyricsByArtist: sidecar text served"
else
	fail "getLyricsByArtist: value" "got $GOT want $EXP"
fi

# unknown artist, no title: provider skipped (no title) -> empty list, ok
R=$(api getLyricsByArtist -d "artist=No%20One")
check "getLyricsByArtist unknown: status ok" '.["subsonic-response"].status' "ok"
check "getLyricsByArtist unknown: empty list" '.["subsonic-response"].lyricsList.lyrics | if . == null then 0 else length end' "0"

R=$(api getLyrics)
check "getLyrics missing artist -> error 10" '.["subsonic-response"].error.code' "10"

# =====================================================================
# Phase 3 — provider chain (mocked LRCLIB + lrc.red)
# =====================================================================
echo ""
echo "== phase 3: providers — LRCLIB hit / lrc.red fall-through =="

# Track B: no stored lyrics -> LRCLIB synced hit. (Sleep: Track A's
# phase-1 enhanced probe may still be inside the provider min-gap.)
sleep 1.1
R=$(api getLyricsBySongId -d "id=$TBID")
SL='.["subsonic-response"].lyricsList.structuredLyrics[0]'
check "B: provider synced hit" "$SL.synced" "true"
check "B: displayTitle from track" "$SL.displayTitle" "Track B"
check "B: line 0 start=3250" "$SL.line[0].start" "3250"
check "B: line 0 value" "$SL.line[0].value" "provider synced line"
check "B: line 1 start=4500" "$SL.line[1].start" "4500"
check "B: line 1 value" "$SL.line[1].value" "another line"
check "B: no provenance (v1 stays pure)" "$SL.source" "null"
if grep -q '^lrc Track B dur=2$' "$WORK/hits.txt"; then
	pass "B: duration=2 sent to LRCLIB (matching rule)"
else
	fail "B: duration param" "no 'lrc Track B dur=2' line in hits.txt"
fi
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 2 )) ]; then
	pass "B: exactly one LRCLIB hit"
else
	fail "B: LRCLIB hits" "got $LRC_HITS want $(( LRC_PREFLIGHT + 2 ))"
fi

# --- v2 word-sync: enhanced=true uses the lyricsfile word timings ---
R=$(api getLyricsBySongId -d "id=$TBID" -d "enhanced=true")
SL='.["subsonic-response"].lyricsList.structuredLyrics[0]'
check "B v2: synced" "$SL.synced" "true"
check "B v2: 2 cueLines" "$SL.cueLine | length" "2"
check "B v2: cueLine 0 bounds 3250-4500" "$SL.cueLine[0] | \"\(.start)-\(.end)\"" "3250-4500"
check "B v2: cueLine 0 value" "$SL.cueLine[0].value" "provider synced line"
check "B v2: 3 word cues (no space cues)" "$SL.cueLine[0].cue | length" "3"
check "B v2: cue 0 3250-3550 bytes 0-8" "$SL.cueLine[0].cue[0] | \"\(.start)-\(.end):\(.byteStart)-\(.byteEnd):\(.value)\"" "3250-3550:0-8:provider "
check "B v2: cue 1 3550-3850 bytes 9-15" "$SL.cueLine[0].cue[1] | \"\(.start)-\(.end):\(.byteStart)-\(.byteEnd):\(.value)\"" "3550-3850:9-15:synced "
check "B v2: cue 2 3850-4500 bytes 16-19" "$SL.cueLine[0].cue[2] | \"\(.start)-\(.end):\(.byteStart)-\(.byteEnd):\(.value)\"" "3850-4500:16-19:line"
check "B v2: cueLine 1 bounds 4500-5000" "$SL.cueLine[1] | \"\(.start)-\(.end)\"" "4500-5000"
check "B v2: cueLine 1 last cue to line end" "$SL.cueLine[1].cue[1] | \"\(.end):\(.value)\"" "5000:line"
check "B v2: provenance source" "$SL.source" "lrclib"
check "B v2: provenance timing" "$SL.timing" "word"
check "B v2: no instrumental flag" "$SL.instrumental" "null"

# Repeat: disk cache must serve it (no second provider hit).
R=$(api getLyricsBySongId -d "id=$TBID")
check "B repeat: cached, same first line" "$SL.line[0].value" "provider synced line"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 2 )) ]; then
	pass "B repeat: disk cache served (no provider hit)"
else
	fail "B repeat: LRCLIB hits" "got $LRC_HITS want $(( LRC_PREFLIGHT + 2 ))"
fi

# Repeat enhanced: the cached envelope must still carry the word-synced
# lyricsfile (a refetch would miss the cache) and the provenance
# (source/timing replay, delta v1.21).
R=$(api getLyricsBySongId -d "id=$TBID" -d "enhanced=true")
check "B repeat v2: word-sync survived cache" "$SL.cueLine[0].cue[1].start" "3550"
check "B repeat v2: provenance survived cache" "$SL.source" "lrclib"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 2 )) ]; then
	pass "B repeat v2: no provider hit (lyricsfile cached)"
else
	fail "B repeat v2: LRCLIB hits" "got $LRC_HITS want $(( LRC_PREFLIGHT + 2 ))"
fi

# Track C: LRCLIB miss -> lrc.red miss -> QQ miss -> empty, no error.
sleep 1.1
R=$(api getLyricsBySongId -d "id=$TCID")
check "C: status ok on triple miss" '.["subsonic-response"].status' "ok"
check "C: no structured lyrics" '.["subsonic-response"].lyricsList.structuredLyrics' "null"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
RED_HITS=$(grep -c '^red ' "$WORK/hits.txt" || true)
QQ_HITS=$(grep -c '^qq ' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 3 )) ] && [ "$RED_HITS" -eq 4 ] && [ "$QQ_HITS" -eq 2 ]; then
	pass "C: fell through to lrc.red then QQ (red 4 incl. 3 from Track A probe; qq 2: the A probe's held-fallback walk + C's search, both missed)"
else
	fail "C: provider hits" "lrc=$LRC_HITS red=$RED_HITS qq=$QQ_HITS"
fi

# Legacy endpoint on the same track: empty plain list, no error.
R=$(api getLyrics -d "artist=Test%20Artist" -d "title=Track%20C")
check "C legacy: status ok" '.["subsonic-response"].status' "ok"
check "C legacy: empty list" '.["subsonic-response"].lyricsList.lyrics | if . == null then 0 else length end' "0"

# Track D: LRCLIB miss -> lrc.red line-synced hit (LRC, no word
# entries) held as the fallback -> the v1.24 walk keeps looking for
# word sync (QQ misses) -> the fallback stands: a synced payload
# WITHOUT cueLine (line-level sources never get invented word
# positions, delta v1.13).
sleep 1.1
R=$(api getLyricsBySongId -d "id=$TDID" -d "enhanced=true")
SL='.["subsonic-response"].lyricsList.structuredLyrics[0]'
check "D: lrc.red hit, kind=main (enhanced)" "$SL.kind" "main"
check "D: synced (LRC)" "$SL.synced" "true"
check "D: 2 lines" "$SL.line | length" "2"
check "D: line 0 start=1000" "$SL.line[0].start" "1000"
check "D: line 0 value" "$SL.line[0].value" "lrc red line1"
check "D: line 1 start=2500" "$SL.line[1].start" "2500"
check "D: line 1 value" "$SL.line[1].value" "lrc red line2"
check "D: no cueLine (line-level source)" "$SL.cueLine" "null"
check "D: provenance source" "$SL.source" "lrc.red"
check "D: provenance timing" "$SL.timing" "line"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
RED_HITS=$(grep -c '^red ' "$WORK/hits.txt" || true)
QQ_HITS=$(grep -c '^qq ' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 4 )) ] && [ "$RED_HITS" -eq 8 ] && [ "$QQ_HITS" -eq 3 ]; then
	pass "D: red line held as fallback, walk kept looking (red 8 total; +4 here: search + track + byModel + lrc; qq 3: A probe + C + D searches all missed)"
else
	fail "D: provider hits" "lrc=$LRC_HITS red=$RED_HITS qq=$QQ_HITS"
fi

# Repeat classic: the disk cache serves the held-fallback line entry
# (classic takes the first real hit; a cached entry is that hit).
R=$(api getLyricsBySongId -d "id=$TDID")
check "D repeat: cached, line 1 value" "$SL.line[1].value" "lrc red line2"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
RED_HITS=$(grep -c '^red ' "$WORK/hits.txt" || true)
QQ_HITS=$(grep -c '^qq ' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 4 )) ] && [ "$RED_HITS" -eq 8 ] && [ "$QQ_HITS" -eq 3 ]; then
	pass "D repeat: disk cache served (hit cached, not just miss)"
else
	fail "D repeat: provider hits" "lrc=$LRC_HITS red=$RED_HITS qq=$QQ_HITS"
fi

# Track E: the v1.24 word-priority walk. The classic request's LRCLIB
# line hit wins and stops the walk (lrc.red's word-synced record is
# never consulted). The enhanced request re-checks the live chain:
# the LRCLIB line hit is held as the fallback, the walk keeps looking
# for word sync — lrc.red's word-synced record (LRCRED0000002) wins,
# a word result from a lower-ranked source beating a line result from
# a higher-ranked one. Its word-timed TTML declares two voices ->
# agents[] + per-cueLine agentId (delta v1.18/v1.20).
sleep 1.1
R=$(api getLyricsBySongId -d "id=$TEID")
SL='.["subsonic-response"].lyricsList.structuredLyrics[0]'
check "E: LRCLIB line-level (classic)" "$SL.synced" "true"
check "E: line 0 start=500" "$SL.line[0].start" "500"
check "E: line 0 value" "$SL.line[0].value" "e line one"
check "E: no cueLine (line-level source)" "$SL.cueLine" "null"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
RED_HITS=$(grep -c '^red ' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 5 )) ] && [ "$RED_HITS" -eq 8 ]; then
	pass "E classic: first hit wins (line-level LRCLIB cached, lrc.red not asked)"
else
	fail "E classic: provider hits" "lrc=$LRC_HITS red=$RED_HITS"
fi

# Enhanced: the line-level cache entry is provisional — the v1.24
# walk re-checks the live chain, holds the LRCLIB line hit as the
# fallback and keeps looking: lrc.red's word-synced record wins
# (search + record + byModel + lrc + lyricsfile + ttml) and the entry
# upgrades.
sleep 1.1
R=$(api getLyricsBySongId -d "id=$TEID" -d "enhanced=true")
SL='.["subsonic-response"].lyricsList.structuredLyrics[0]'
check "E v2: kind=main (enhanced)" "$SL.kind" "main"
check "E v2: 2 cueLines (lrc.red word sync)" "$SL.cueLine | length" "2"
check "E v2: cueLine 0 bounds 500-1200" "$SL.cueLine[0] | \"\(.start)-\(.end)\"" "500-1200"
check "E v2: cue 0 500-750 bytes 0-1" "$SL.cueLine[0].cue[0] | \"\(.start)-\(.end):\(.byteStart)-\(.byteEnd):\(.value)\"" "500-750:0-1:e "
check "E v2: cue 1 750-1000 bytes 2-5" "$SL.cueLine[0].cue[1] | \"\(.start)-\(.end):\(.byteStart)-\(.byteEnd):\(.value)\"" "750-1000:2-5:line"
check "E v2: cue 2 1000-1200 bytes 6-9" "$SL.cueLine[0].cue[2] | \"\(.start)-\(.end):\(.byteStart)-\(.byteEnd):\(.value)\"" "1000-1200:6-9: one"
check "E v2: cueLine 1 bounds 1200-1900" "$SL.cueLine[1] | \"\(.start)-\(.end)\"" "1200-1900"
check "E v2: cueLine 1 last cue to line end" "$SL.cueLine[1].cue[2] | \"\(.end):\(.value)\"" "1900: two"
check "E v2: line 0 value" "$SL.line[0].value" "e line one"
check "E v2: line 1 value" "$SL.line[1].value" "e line two"
check "E v2: 2 agents (TTML voices, declaration order)" "$SL.agents | length" "2"
check "E v2: agent 0 v1 main" "$SL.agents[0] | \"\(.id)|\(.role)\"" "v1|main"
check "E v2: agent 1 v2 voice" "$SL.agents[1] | \"\(.id)|\(.role)\"" "v2|voice"
check "E v2: cueLine 0 agentId v1" "$SL.cueLine[0].agentId" "v1"
check "E v2: cueLine 1 agentId v2" "$SL.cueLine[1].agentId" "v2"
check "E v2: provenance source" "$SL.source" "lrc.red"
check "E v2: provenance timing" "$SL.timing" "word"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
RED_HITS=$(grep -c '^red ' "$WORK/hits.txt" || true)
QQ_HITS=$(grep -c '^qq ' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 6 )) ] && [ "$RED_HITS" -eq 14 ] && [ "$QQ_HITS" -eq 3 ]; then
	pass "E v2: word sync prioritized (red +6: search + record + byModel + lrc + lyricsfile + ttml; QQ never reached)"
else
	fail "E v2: provider hits" "lrc=$LRC_HITS red=$RED_HITS qq=$QQ_HITS"
fi

# Enhanced repeat: the word-synced entry is final — served from the
# disk cache, no live re-check, provenance and agents replayed.
sleep 1.1
R=$(api getLyricsBySongId -d "id=$TEID" -d "enhanced=true")
check "E repeat v2: word-sync survived cache" "$SL.cueLine[0].cue[1] | \"\(.start):\(.value)\"" "750:line"
check "E repeat v2: agent survived cache" "$SL.cueLine[1].agentId" "v2"
check "E repeat v2: provenance survived cache" "$SL.source" "lrc.red"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
RED_HITS=$(grep -c '^red ' "$WORK/hits.txt" || true)
QQ_HITS=$(grep -c '^qq ' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 6 )) ] && [ "$RED_HITS" -eq 14 ] && [ "$QQ_HITS" -eq 3 ]; then
	pass "E repeat v2: word entry final (no live re-check, no provider hit)"
else
	fail "E repeat v2: provider hits" "lrc=$LRC_HITS red=$RED_HITS qq=$QQ_HITS"
fi

# Track F: line-level from every source. The classic request's first
# hit (LRCLIB line) wins and stops the walk. The enhanced request's
# v1.24 walk consults all three: the LRCLIB line hit is held as the
# fallback, lrc.red's line record and QQ's line record are noted, no
# word sync anywhere — the first line hit in walk order (LRCLIB) is
# the fallback and stays the result.
sleep 1.1
TFID=$(dbq "select id from media_file where path='$LIB/album1/track-f.wav'")
R=$(api getLyricsBySongId -d "id=$TFID")
SL='.["subsonic-response"].lyricsList.structuredLyrics[0]'
check "F: LRCLIB line-level (classic)" "$SL.line[0].value" "f lrclib line one"
check "F: synced" "$SL.synced" "true"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
RED_HITS=$(grep -c '^red ' "$WORK/hits.txt" || true)
QQ_HITS=$(grep -c '^qq ' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 7 )) ] && [ "$RED_HITS" -eq 14 ] && [ "$QQ_HITS" -eq 3 ]; then
	pass "F classic: first hit wins (lrc +1; lrc.red and QQ never reached)"
else
	fail "F classic: provider hits" "lrc=$LRC_HITS red=$RED_HITS qq=$QQ_HITS"
fi

# Enhanced: the line-level entry is provisional — the v1.24 walk
# re-checks the live chain, consults all three (every source is
# line-level here) and the LRCLIB line hit stays the result.
sleep 1.1
R=$(api getLyricsBySongId -d "id=$TFID" -d "enhanced=true")
check "F v2: LRCLIB line winner (first line hit in walk order)" "$SL.line[0].value" "f lrclib line one"
check "F v2: synced (line-level)" "$SL.synced" "true"
check "F v2: no cueLine (line-level source)" "$SL.cueLine" "null"
check "F v2: provenance source" "$SL.source" "lrclib"
check "F v2: provenance timing" "$SL.timing" "line"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
RED_HITS=$(grep -c '^red ' "$WORK/hits.txt" || true)
QQ_HITS=$(grep -c '^qq ' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 8 )) ] && [ "$RED_HITS" -eq 18 ] && [ "$QQ_HITS" -eq 5 ]; then
	pass "F v2: all line-level — walk consulted all three, first line hit is the fallback and the result (lrc +1, red +4, qq +2)"
else
	fail "F v2: provider hits" "lrc=$LRC_HITS red=$RED_HITS qq=$QQ_HITS"
fi

# Enhanced repeat: the line-level entry is provisional — one more
# live re-check, all three consulted again, same winner.
sleep 1.1
R=$(api getLyricsBySongId -d "id=$TFID" -d "enhanced=true")
check "F repeat v2: LRCLIB line still wins" "$SL.line[0].value" "f lrclib line one"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
RED_HITS=$(grep -c '^red ' "$WORK/hits.txt" || true)
QQ_HITS=$(grep -c '^qq ' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 9 )) ] && [ "$RED_HITS" -eq 22 ] && [ "$QQ_HITS" -eq 7 ]; then
	pass "F repeat v2: line entry provisional (live re-check, same winner)"
else
	fail "F repeat v2: provider hits" "lrc=$LRC_HITS red=$RED_HITS qq=$QQ_HITS"
fi

# Track G: the delta v1.21 byModel skip. lrc.red serves a word-synced
# record for Track G whose .song.json says byModel=true — the record
# must be skipped (model-generated, not a real transcription) before
# any file fetch, so the walk falls through to QQ (and misses there
# too). The .json (timed check) and .song.json (byModel) are both
# fetched; the .lrc never is.
sleep 1.1
TGID=$(dbq "select id from media_file where path='$LIB/album1/track-g.aiff'")
[ -n "$TGID" ] || { fail "G" "track id missing"; exit 1; }
R=$(api getLyricsBySongId -d "id=$TGID")
check "G: status ok on byModel skip" '.["subsonic-response"].status' "ok"
check "G: no structured lyrics (record skipped)" '.["subsonic-response"].lyricsList.structuredLyrics' "null"
if grep -q '^red /s/LRCRED0000004.json$' "$WORK/hits.txt" &&
   grep -q '^red /s/LRCRED0000004.song.json$' "$WORK/hits.txt" &&
   ! grep -q '^red /s/LRCRED0000004.lrc$' "$WORK/hits.txt"; then
	pass "G: byModel=true skipped before any file fetch (no .lrc)"
else
	fail "G: byModel skip" "want red .json + .song.json fetched, .lrc never fetched"
fi
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
RED_HITS=$(grep -c '^red ' "$WORK/hits.txt" || true)
QQ_HITS=$(grep -c '^qq ' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 10 )) ] && [ "$RED_HITS" -eq 25 ] && [ "$QQ_HITS" -eq 8 ]; then
	pass "G: provider hits (red +3: search + track + byModel, no .lrc; walk falls through to QQ, +1 empty search)"
else
	fail "G: provider hits" "lrc=$LRC_HITS red=$RED_HITS qq=$QQ_HITS"
fi

# Track H: the v1.24 walk under the default chain. LRCLIB misses;
# lrc.red's line-synced record (LRCRED0000005) is held as the
# fallback; the walk keeps looking and QQ's word-synced QRC wins —
# a word result from a lower-ranked source beating a line result
# from a higher-ranked one. QRC word markers follow the token they
# time; whitespace is timed as its own token (cue bytes index the
# exact line text).
sleep 1.1
THID=$(dbq "select id from media_file where path='$LIB/album1/track-h.ape'")
[ -n "$THID" ] || { fail "H" "track id missing"; exit 1; }
R=$(api getLyricsBySongId -d "id=$THID" -d "enhanced=true")
SL='.["subsonic-response"].lyricsList.structuredLyrics[0]'
check "H: QQ word-synced (lrc.red line held, walk kept looking)" "$SL.synced" "true"
check "H: kind=main (enhanced)" "$SL.kind" "main"
check "H: 2 cueLines" "$SL.cueLine | length" "2"
check "H: cueLine 0 bounds 1000-1800" "$SL.cueLine[0] | \"\(.start)-\(.end)\"" "1000-1800"
check "H: cueLine 0 value (CJK)" "$SL.cueLine[0].value" "晴天"
check "H: cue 0 CJK char 1000-1300 bytes 0-2" "$SL.cueLine[0].cue[0] | \"\(.start)-\(.end):\(.byteStart)-\(.byteEnd):\(.value)\"" "1000-1300:0-2:晴"
check "H: cue 1 CJK char 1300-1800 bytes 3-5" "$SL.cueLine[0].cue[1] | \"\(.start)-\(.end):\(.byteStart)-\(.byteEnd):\(.value)\"" "1300-1800:3-5:天"
check "H: cueLine 1 bounds 2000-3200" "$SL.cueLine[1] | \"\(.start)-\(.end)\"" "2000-3200"
check "H: cueLine 1 value (whitespace token kept)" "$SL.cueLine[1].value" "go home"
check "H: cue 0 word 2000-2400 bytes 0-1" "$SL.cueLine[1].cue[0] | \"\(.start)-\(.end):\(.byteStart)-\(.byteEnd):\(.value)\"" "2000-2400:0-1:go"
check "H: cue 1 whitespace token 2400-2500 byte 2" "$SL.cueLine[1].cue[1] | \"\(.start)-\(.end):\(.byteStart)-\(.byteEnd):\(.value)\"" "2400-2500:2-2: "
check "H: cue 2 word to line end" "$SL.cueLine[1].cue[2] | \"\(.start)-\(.end):\(.byteStart)-\(.byteEnd):\(.value)\"" "2500-3200:3-6:home"
check "H: line 0 value (word concatenation)" "$SL.line[0].value" "晴天"
check "H: line 1 value (word concatenation)" "$SL.line[1].value" "go home"
check "H: lang zh (CJK content)" "$SL.lang" "zh"
check "H: no agents (solo track, TTML-less source)" "$SL.agents" "null"
check "H: provenance source" "$SL.source" "qq"
check "H: provenance timing" "$SL.timing" "word"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
RED_HITS=$(grep -c '^red ' "$WORK/hits.txt" || true)
QQ_HITS=$(grep -c '^qq ' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 11 )) ] && [ "$RED_HITS" -eq 29 ] && [ "$QQ_HITS" -eq 10 ]; then
	pass "H: word sync prioritized (red +4: search + track + byModel + lrc held as fallback; qq +2: search + lyric won the walk)"
else
	fail "H: provider hits" "lrc=$LRC_HITS red=$RED_HITS qq=$QQ_HITS"
fi

# User preference: QQ first, both other sources disabled — the
# preference only steers the live walk; the word-synced QQ entry is
# final and serves from the cache untouched.
R=$(api setLyricProviders -d "providers=qq,off:lrclib,off:lrc.red")
PP='.["subsonic-response"].onzokuLyricProviders.provider'
check "H v2: set status ok" '.["subsonic-response"].status' "ok"
check "H v2: set walk order" "$PP | map(.provider) | join(\",\")" "qq,lrclib,lrc.red"
check "H v2: disabled rows" "$PP | map(.enabled) | join(\",\")" "true,false,false"
check "H v2: order renumbered 0-based" "$PP | map(.order) | join(\",\")" "0,1,2"

# Final entry: served from the disk cache under the new preference,
# provenance replayed, no provider hit.
sleep 1.1
R=$(api getLyricsBySongId -d "id=$THID" -d "enhanced=true")
SL='.["subsonic-response"].lyricsList.structuredLyrics[0]'
check "H v2: QQ word entry served from cache" "$SL.cueLine[0].value" "晴天"
check "H v2: cue 0 word survived cache" "$SL.cueLine[1].cue[0] | \"\(.start):\(.value)\"" "2000:go"
check "H v2: provenance survived cache" "$SL.source" "qq"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
RED_HITS=$(grep -c '^red ' "$WORK/hits.txt" || true)
QQ_HITS=$(grep -c '^qq ' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 11 )) ] && [ "$RED_HITS" -eq 29 ] && [ "$QQ_HITS" -eq 10 ]; then
	pass "H v2: final word entry served under the new preference (no provider hit)"
else
	fail "H v2: provider hits" "lrc=$LRC_HITS red=$RED_HITS qq=$QQ_HITS"
fi

# Reset to the default chain (the rest of the gate walks the default).
R=$(api setLyricProviders -d "providers=lrclib,lrc.red,qq")
check "H reset: walk order restored" "$PP | map(.provider) | join(\",\")" "lrclib,lrc.red,qq"
check "H reset: all enabled" "$PP | map(.enabled) | join(\",\")" "true,true,true"

# Enhanced repeat: the word-synced QQ entry is final — cache, no
# provider hit, provenance replayed.
R=$(api getLyricsBySongId -d "id=$THID" -d "enhanced=true")
check "H repeat v2: word-sync survived cache" "$SL.cueLine[0].cue[0] | \"\(.start):\(.value)\"" "1000:晴"
check "H repeat v2: provenance survived cache" "$SL.source" "qq"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
RED_HITS=$(grep -c '^red ' "$WORK/hits.txt" || true)
QQ_HITS=$(grep -c '^qq ' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 11 )) ] && [ "$RED_HITS" -eq 29 ] && [ "$QQ_HITS" -eq 10 ]; then
	pass "H repeat v2: QQ entry final (no provider hit)"
else
	fail "H repeat v2: provider hits" "lrc=$LRC_HITS red=$RED_HITS qq=$QQ_HITS"
fi

# Track I: the delta v1.21 instrumental flag. LRCLIB serves
# line-level with the real instrumental=true flag — provenance must
# carry it (timing=line, instrumental=true). The v1.24 walk holds
# the line hit as the fallback and keeps looking for word sync:
# lrc.red and QQ both miss, the fallback stands.
sleep 1.1
TIID=$(dbq "select id from media_file where path='$LIB/album1/track-i.wv'")
[ -n "$TIID" ] || { fail "I" "track id missing"; exit 1; }
R=$(api getLyricsBySongId -d "id=$TIID" -d "enhanced=true")
SL='.["subsonic-response"].lyricsList.structuredLyrics[0]'
check "I: synced (LRCLIB line-level)" "$SL.synced" "true"
check "I: line 0 value" "$SL.line[0].value" "i line one"
check "I: no cueLine (line-level source)" "$SL.cueLine" "null"
check "I: provenance source" "$SL.source" "lrclib"
check "I: provenance timing" "$SL.timing" "line"
check "I: instrumental flag replayed from the LRCLIB record" "$SL.instrumental" "true"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
RED_HITS=$(grep -c '^red ' "$WORK/hits.txt" || true)
QQ_HITS=$(grep -c '^qq ' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 12 )) ] && [ "$RED_HITS" -eq 30 ] && [ "$QQ_HITS" -eq 11 ]; then
	pass "I: line hit held as fallback, red and QQ consulted (both miss), fallback stands (lrc +1, red +1, qq +1)"
else
	fail "I: provider hits" "lrc=$LRC_HITS red=$RED_HITS qq=$QQ_HITS"
fi

# The mock verified its sign: no badsign line may have been logged.
if ! grep -q '^qq badsign$' "$WORK/hits.txt"; then
	pass "QQ: every request carried a valid sign"
else
	fail "QQ: sign verification" "qq badsign logged in hits.txt"
fi

# ── delta v1.23: per-user source preference (getLyricProviders /
#    setLyricProviders) ───────────────────────────────────────────────
# The walk list is a per-user setting: which sources exist, in what
# order, and which are switched off. Stored lyrics stay first (the
# user's files are ground truth). Classic requests walk the list
# first-hit-wins; enhanced requests prioritize word sync (delta
# v1.24). Track K: LRCLIB serves line-level, lrc.red serves a
# word-synced record — the classic default chain stops at LRCLIB; a
# preference that puts lrc.red first and disables LRCLIB serves the
# word record.

# The default preference (no setting stored): the chain order, all
# enabled, quality badges are server constants.
R=$(api getLyricProviders)
PP='.["subsonic-response"].onzokuLyricProviders.provider'
check "v1.23: default status ok" '.["subsonic-response"].status' "ok"
check "v1.23: default 3 rows" "$PP | length" "3"
check "v1.23: default walk order" "$PP | map(.provider) | join(\",\")" "lrclib,lrc.red,qq"
check "v1.23: default all enabled" "$PP | map(.enabled) | join(\",\")" "true,true,true"
check "v1.23: default order 0-based" "$PP | map(.order) | join(\",\")" "0,1,2"
check "v1.23: quality badges (server constants)" "$PP | map(.quality) | join(\",\")" "word,word,word"

# Track K under the default chain: LRCLIB's line hit stops the walk.
sleep 1.1
R=$(api getLyricsBySongId -d "id=$TKID")
SL='.["subsonic-response"].lyricsList.structuredLyrics[0]'
check "K: LRCLIB line-level (default chain)" "$SL.line[0].value" "k lrclib line one"
check "K: synced" "$SL.synced" "true"
check "K: no cueLine (line-level source)" "$SL.cueLine" "null"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
RED_HITS=$(grep -c '^red ' "$WORK/hits.txt" || true)
QQ_HITS=$(grep -c '^qq ' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 13 )) ] && [ "$RED_HITS" -eq 30 ] && [ "$QQ_HITS" -eq 11 ]; then
	pass "K: classic first hit wins — the default walk stops at LRCLIB (lrc +1; lrc.red and QQ never reached)"
else
	fail "K: provider hits" "lrc=$LRC_HITS red=$RED_HITS qq=$QQ_HITS"
fi

# User preference: lrc.red first, LRCLIB disabled, QQ enabled last.
# Set replaces the whole list; order is renumbered 0-based.
R=$(api setLyricProviders -d "providers=lrc.red,off:lrclib,qq")
check "v1.23 set: status ok" '.["subsonic-response"].status' "ok"
check "v1.23 set: walk order" "$PP | map(.provider) | join(\",\")" "lrc.red,lrclib,qq"
check "v1.23 set: disabled row" "$PP[1] | \"\(.provider)|\(.enabled)\"" "lrclib|false"
check "v1.23 set: order renumbered" "$PP | map(.order) | join(\",\")" "0,1,2"

# The walk now follows the user's order: the disabled LRCLIB row is
# skipped (no lrc hit) and lrc.red's word-synced record wins — the
# provisional line entry upgrades.
sleep 1.1
R=$(api getLyricsBySongId -d "id=$TKID" -d "enhanced=true")
SL='.["subsonic-response"].lyricsList.structuredLyrics[0]'
check "K v2: 2 cueLines (user order: lrc.red first)" "$SL.cueLine | length" "2"
check "K v2: cueLine 0 bounds 1000-1500" "$SL.cueLine[0] | \"\(.start)-\(.end)\"" "1000-1500"
check "K v2: 3 word cues" "$SL.cueLine[0].cue | length" "3"
check "K v2: cue 0 1000-1150 bytes 0-1" "$SL.cueLine[0].cue[0] | \"\(.start)-\(.end):\(.byteStart)-\(.byteEnd):\(.value)\"" "1000-1150:0-1:k "
check "K v2: cue 1 1150-1350 bytes 2-5" "$SL.cueLine[0].cue[1] | \"\(.start)-\(.end):\(.byteStart)-\(.byteEnd):\(.value)\"" "1150-1350:2-5:word"
check "K v2: cue 2 1350-1500 bytes 6-9" "$SL.cueLine[0].cue[2] | \"\(.start)-\(.end):\(.byteStart)-\(.byteEnd):\(.value)\"" "1350-1500:6-9: one"
check "K v2: line 0 value (word concatenation)" "$SL.line[0].value" "k word one"
check "K v2: provenance source" "$SL.source" "lrc.red"
check "K v2: provenance timing" "$SL.timing" "word"
check "K v2: no agents (solo track, TTML-less source)" "$SL.agents" "null"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
RED_HITS=$(grep -c '^red ' "$WORK/hits.txt" || true)
QQ_HITS=$(grep -c '^qq ' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 13 )) ] && [ "$RED_HITS" -eq 35 ] && [ "$QQ_HITS" -eq 11 ]; then
	pass "K v2: user-order walk served lrc.red's word record at the first rung (red +5: search + track + byModel + lrc + lyricsfile; disabled lrclib not asked, qq never reached)"
else
	fail "K v2: provider hits" "lrc=$LRC_HITS red=$RED_HITS qq=$QQ_HITS"
fi

# Repeat: the word-synced entry is final — cache, no provider hit.
R=$(api getLyricsBySongId -d "id=$TKID" -d "enhanced=true")
check "K repeat v2: word-sync survived cache" "$SL.cueLine[0].cue[1].start" "1150"
check "K repeat v2: provenance survived cache" "$SL.source" "lrc.red"
LRC_HITS=$(grep -c '^lrc' "$WORK/hits.txt" || true)
RED_HITS=$(grep -c '^red ' "$WORK/hits.txt" || true)
QQ_HITS=$(grep -c '^qq ' "$WORK/hits.txt" || true)
if [ "$LRC_HITS" -eq $(( LRC_PREFLIGHT + 13 )) ] && [ "$RED_HITS" -eq 35 ] && [ "$QQ_HITS" -eq 11 ]; then
	pass "K repeat v2: upgraded entry final (no provider hit)"
else
	fail "K repeat v2: provider hits" "lrc=$LRC_HITS red=$RED_HITS qq=$QQ_HITS"
fi

# Error paths: missing parameter, unknown source, duplicate source.
R=$(api setLyricProviders)
check "v1.23 set: missing param -> 10" '.["subsonic-response"].error.code' "10"
R=$(api setLyricProviders -d "providers=bogus,lrclib")
check "v1.23 set: unknown source -> 0" '.["subsonic-response"].error.code' "0"
R=$(api setLyricProviders -d "providers=lrclib,lrclib")
check "v1.23 set: duplicate source -> 0" '.["subsonic-response"].error.code' "0"

# Reset to the default chain (the trace section walks the default).
R=$(api setLyricProviders -d "providers=lrclib,lrc.red,qq")
check "v1.23 reset: walk order" "$PP | map(.provider) | join(\",\")" "lrclib,lrc.red,qq"
check "v1.23 reset: all enabled" "$PP | map(.enabled) | join(\",\")" "true,true,true"

# ── delta v1.22: provider trace (onzoku/lyricsTrace) ──────────────────
# The admin endpoint re-runs the §7 resolution for one track and reports
# the chain it actually walked. The C and E calls hit the on-disk state
# as it stands (fresh miss marker / final word entry) and re-consult no
# provider; the final F trace re-runs a live walk of a provisional
# line entry and demonstrates the v1.24 held-fallback details.

# Track C: all providers missed → the fresh miss marker is on disk. The
# trace must report that real state (stored rung + marker), not a fresh
# live walk.
R=$(curl -sS --get "$URL/rest/onzoku/lyricsTrace" \
  -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" \
  -d "id=$TCID" -d "enhanced=true")
T='.["subsonic-response"].onzokuLyricsTrace'
check "trace C: status ok" '.["subsonic-response"].status' "ok"
check "trace C: winner none" "$T.winner" "none"
check "trace C: 2 rungs walked" "$T.step | length" "2"
check "trace C: stored rung" "$T.step[0].provider" "stored"
check "trace C: stored consulted + miss" "$T.step[0] | \"\(.consulted)|\(.outcome)\"" "true|miss"
check "trace C: stored reason" "$T.step[0].detail" "no non-blank stored lyric"
check "trace C: cache rung is the fresh miss marker" "$T.step[1] | \"\(.provider)|\(.detail)\"" "cache|recent miss (short-TTL marker)"

# Provider-only flag: the stored rung is recorded as skipped, not
# silently omitted.
R=$(curl -sS --get "$URL/rest/onzoku/lyricsTrace" \
  -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" \
  -d "id=$TCID" -d "enhanced=true" -d "enhancedSource=provider")
check "trace C provider-only: stored skipped" "$T.step[0].consulted" "false"
check "trace C provider-only: reason" "$T.step[0].detail" "skipped (provider-only request)"

# Track E: the on-disk entry is lrc.red's word-synced record (the
# v1.24 enhanced walk upgraded it) — a final word entry serves from
# the disk cache for a classic request too, winner and timing
# replayed from disk.
R=$(curl -sS --get "$URL/rest/onzoku/lyricsTrace" \
  -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" \
  -d "id=$TEID")
check "trace E: header" "$T | \"\(.title)|\(.artist)\"" "Track E|Test Artist"
check "trace E: winner lrc.red" "$T.winner" "lrc.red"
check "trace E: timing word" "$T.timing" "word"
check "trace E: served from disk cache" "$T.cached" "true"
check "trace E: cache rung" "$T.step[1] | \"\(.provider)|\(.outcome)|\(.rank)\"" "cache|hit|word"
check "trace E: cache rung reason" "$T.step[1].detail" "served from disk cache"

# Enhanced: the word-synced entry is final — the trace re-runs the
# resolution, the cache rung answers, and no live walk happens.
sleep 1.1
R=$(curl -sS --get "$URL/rest/onzoku/lyricsTrace" \
  -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" \
  -d "id=$TEID" -d "enhanced=true")
check "trace E v2: winner lrc.red" "$T.winner" "lrc.red"
check "trace E v2: served from cache (final entry)" "$T.cached" "true"
check "trace E v2: 2 rungs (stored + cache)" "$T.step | length" "2"
check "trace E v2: cache rung" "$T.step[1] | \"\(.provider)|\(.outcome)|\(.rank)\"" "cache|hit|word"
check "trace E v2: cache rung reason" "$T.step[1].detail" "served from disk cache"

# Track F: the on-disk entry is LRCLIB's line record (provisional) —
# the enhanced trace re-runs the live walk and reports the real
# v1.24 held-fallback details rung by rung: the first line hit is
# held, the later line hits are noted, no word sync anywhere, the
# fallback stands.
sleep 1.1
R=$(curl -sS --get "$URL/rest/onzoku/lyricsTrace" \
  -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" \
  -d "id=$TFID" -d "enhanced=true")
check "trace F: winner lrclib (held fallback)" "$T.winner" "lrclib"
check "trace F: timing line" "$T.timing" "line"
check "trace F: not served from cache" "$T.cached" "false"
check "trace F: 5 rungs walked" "$T.step | length" "5"
check "trace F: cache rung ignored non-word" "$T.step[1] | \"\(.provider)|\(.outcome)|\(.detail)\"" "cache|miss|ignored non-word cache (enhanced request)"
check "trace F: lrclib line held" "$T.step[2] | \"\(.provider)|\(.consulted)|\(.outcome)|\(.rank)\"" "lrclib|true|hit|line"
check "trace F: lrclib held-fallback detail" "$T.step[2].detail" "matched record; held as fallback, walk continues for word sync"
check "trace F: lrc.red noted (fallback held)" "$T.step[3] | \"\(.provider)|\(.consulted)|\(.outcome)|\(.rank)\"" "lrc.red|true|hit|line"
check "trace F: lrc.red walk-continues detail" "$T.step[3].detail" "title+artist search match LRCRED0000003 (line sync); walk continues for word sync (fallback held: lrclib)"
check "trace F: qq noted (fallback held)" "$T.step[4] | \"\(.provider)|\(.consulted)|\(.outcome)|\(.rank)\"" "qq|true|hit|line"
check "trace F: qq walk-continues detail" "$T.step[4].detail" "matched 'Track F' on QQ Music; walk continues for word sync (fallback held: lrclib)"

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
echo "m4-pass: $PASS_COUNT passed, $FAIL_COUNT failed"
if [ "$FAIL_COUNT" -eq 0 ]; then
	echo "m4-pass: PASS"
	exit 0
fi
echo "m4-pass: FAIL"
exit 1
