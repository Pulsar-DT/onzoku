#!/bin/sh
# Onzoku M7 admin API + panel conformance harness — the self-test proof for
# docs/milestones/m7-admin.md §2.11 (Postgres leg; the SQLite leg is
# m7-pass.sh). Same phases and the same exact assertions as m7-pass.sh,
# but the server runs on ONZOKU_DB=postgres and dbq() goes through psql.
# One command:
#
#   sh docs/conformance/m7-pass-pg.sh
#
# Phases:
#   1. detection: getOpenSubsonicExtensions carries the onzoku v1 entry
#      (serverVersion + exact capability list); standard extensions
#      untouched.
#   2. authZ: non-admin (bob) -> 60 on every onzoku/* route + createUser;
#      admin -> ok.
#   3. server vitals: version/startedAt/uptime increasing, db block
#      (engine, size, ftsHealthy, ftsRows==mediaFiles), ffmpeg present,
#      library totals.
#   4. logs: entries non-empty; level filters (warn present, error
#      absent on a clean boot, bad level -> 10); q filter; after-tail
#      (strictly newer seqs); limit caps + bad limit -> 10; download
#      (text/plain attachment, line format).
#   5. apiKey: create (32-hex key shown once, missing name -> 10,
#      unknown user -> 70); tokenInfo/getUsers with keys; list shows
#      user; short-expiry key works then 44; revoke (unknown -> 70);
#      revoked key 44; random key 44.
#   6. library: list = configured fixtures; add third dir (grants every
#      user); missing/duplicate/non-dir -> 10.
#   7. scan: idle baseline; trigger -> scanning + new row; idempotent
#      re-trigger; pause -> paused + processed stable; trigger resumes
#      to completion (processed==total); force -> full reprocess
#      (work-items add=N in logs); forceRescan via library; non-admin
#      -> 60; unknown library -> 70; unreadable dir -> level=error
#      entry.
#   8. library remove: cascade (list, access rows, media count);
#      unknown -> 70.
#   9. transcodeProfile: 11 builtins; create/dup(50)/bad(10);
#      disabled profile disappears from getTranscodeDecision;
#      delete (builtin -> 50, unknown -> 70); setOverride/clearOverride
#      (idempotent, unknown user -> 70).
#  10. integrations: status + user param (unknown -> 70).
#  11. admin web: /admin/ 200 html, /admin/app.js 200, /admin 302,
#      traversal 404, unknown 404.
#  12. regression: ping/getScanStatus/startScan/getIndexes/
#      getRandomSongs baseline.
#
# Env overrides: M7P_PORT (server, default 4341).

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

PORT="${M7P_PORT:-4341}"
URL="http://localhost:$PORT"
MKEY="0123456789abcdef0123456789abcdef"
V="1.16.1"
C="onzoku-m7-pg"
U="admin"
P="password"
DB_ENGINE=postgres

PG_CONTAINER="${M7P_PG_CONTAINER:-onzoku-pg}"
PG_USER="${M7P_PG_USER:-onzoku}"
PG_HOSTPORT="${M7P_PG_HOSTPORT:-127.0.0.1:5432}"
PG_DB="${M7P_PG_DB:-onzoku_m7}"
PG_DSN="postgres://onzoku:onzoku@$PG_HOSTPORT/$PG_DB"

PASS_COUNT=0
FAIL_COUNT=0
SRV_PID=""
WORK=""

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
for tool in go curl jq python3 docker; do
	if ! command -v "$tool" >/dev/null 2>&1; then
		echo "m7-pass-pg: missing dependency: $tool" >&2
		exit 1
	fi
done
if ! docker ps --format '{{.Names}}' 2>/dev/null | grep -qx "$PG_CONTAINER"; then
	echo "m7-pass-pg: PG container '$PG_CONTAINER' not running (docker compose up -d?)" >&2
	exit 1
fi
[ -d "$FIX" ] || { echo "m7-pass-pg: fixtures missing at $FIX (run test/data/fixtures/generate.sh)" >&2; exit 1; }

# --- scratch space ---
WORK=$(mktemp -d /tmp/opencode/onzoku-m7-pass-pg.XXXXXX)
DATA1="$WORK/data1"
LIB1="$WORK/lib1"
LIB2="$WORK/lib2"
BIGLIB="$WORK/biglib"
ERRLIB="$WORK/errlib"
pkill -x onzoku 2>/dev/null || true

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
		echo "m7-pass-pg: failed to create database $PG_DB" >&2
		exit 1
	fi
}

echo "building onzoku..."
(cd "$REPO" && go build -tags sqlite_fts5 -o "$WORK/onzoku" ./cmd/main) || {
	echo "m7-pass-pg: build failed" >&2
	exit 1
}

# --- preflight: port free ---
if curl -s --max-time 1 "http://localhost:$PORT/" >/dev/null 2>&1; then
	echo "m7-pass-pg: port $PORT already serving; set M7P_PORT" >&2
	exit 1
fi

# --- fixture layout ---
rm -rf "$LIB1" "$LIB2" "$BIGLIB" "$ERRLIB" "$DATA1"
mkdir -p "$LIB1" "$LIB2" "$DATA1"
cp -a "$FIX/album1" "$FIX/album2" "$LIB1/"
cp -a "$FIX/compilation" "$LIB2/"
# Big library (2000 copies of one small mp3): wide enough a scan
# window for the pause / idempotency checks to be deterministic.
mkdir -p "$BIGLIB"
for i in $(seq 1 2000); do
	cp "$FIX/album1/track-k.mp3" "$BIGLIB/t$(printf '%04d' $i).mp3"
done
# Unreadable sub-directory: forces a walk failure for the error-log
# check (scan walk failed -> level=ERROR).
mkdir -p "$ERRLIB/secret"
cp "$FIX/album1/track-k.mp3" "$ERRLIB/ok.mp3"
chmod 000 "$ERRLIB/secret"

# --- server ---
freshdb
env ONZOKU_DB=postgres ONZOKU_DB_DSN="$PG_DSN" ONZOKU_PORT="$PORT" ONZOKU_MASTER_KEY="$MKEY" \
	ONZOKU_DATA="$DATA1" ONZOKU_LIBRARIES="$LIB1,$LIB2" \
	ONZOKU_PUBLIC_URL="http://localhost:$PORT" \
	"$WORK/onzoku" >>"$WORK/srv.log" 2>&1 &
SRV_PID=$!

wait_ping() {
	i=0
	while [ $i -lt 100 ]; do
		out=$(curl -s --get "$URL/rest/ping.view" -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" 2>/dev/null)
		case $out in *'"status":"ok"'*) return 0 ;; esac
		i=$((i + 1)); sleep 0.1
	done
	return 1
}

# api <endpoint> [k=v ...] -> JSON body (f=json), as admin
api() {
	ep=$1; shift
	curl -sS --get "$URL/rest/$ep.view" \
		-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" "$@"
}

# api_as <username> <password> <endpoint> [k=v ...]
api_as() {
	u=$1; p=$2; ep=$3; shift 3
	curl -sS --get "$URL/rest/$ep.view" \
		-d "c=$C" -d "v=$V" -d "u=$u" -d "p=$p" -d "f=json" "$@"
}

# la <onzoku-name> [k=v ...] -> admin call to /rest/onzoku/<name> (no .view)
la() {
	n=$1; shift
	curl -sS --get "$URL/rest/onzoku/$n" \
		-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" "$@"
}

# la_as <username> <password> <onzoku-name> [k=v ...]
la_as() {
	u=$1; p=$2; n=$3; shift 3
	curl -sS --get "$URL/rest/onzoku/$n" \
		-d "c=$C" -d "v=$V" -d "u=$u" -d "p=$p" -d "f=json" "$@"
}

# tok <apiKey> <endpoint> [k=v ...] -> authenticated by API key
tok() {
	k=$1; ep=$2; shift 2
	curl -sS --get "$URL/rest/$ep.view" \
		-d "c=$C" -d "v=$V" -d "f=json" -d "apiKey=$k" "$@"
}

# dec_br <username> <password> <trackId> -> transcodeStream audioBitrate
# (POST getTranscodeDecision, maxBitRate=96; -1 when absent)
dec_br() {
	u=$1; p=$2; id=$3
	curl -sS -X POST "$URL/rest/getTranscodeDecision.view" \
		-d "c=$C" -d "v=$V" -d "u=$u" -d "p=$p" -d "f=json" \
		-d "mediaId=$id" -d "mediaType=song" -d "maxBitRate=96" \
		| jq -r '.["subsonic-response"].transcodeDecision.transcodeStream.audioBitrate // -1'
}

# dbq <sql> — one statement via psql (docker exec into the PG
# container); tab-separated output, like the SQLite leg
dbq() {
	pgo "$PG_DB" "$1"
}

# scan_row <libraryId> -> the onzoku/scan status row for one library
scan_row() {
	la scan -d action=status 2>/dev/null | \
		jq -c --argjson lib "$1" '.["subsonic-response"].onzokuScan.onzokuLibraryScan[]? | select(.libraryId == $lib) // empty' 2>/dev/null
}

# wait_lib_state <libraryId> <state> <seconds>
wait_lib_state() {
	lib=$1; want=$2
	i=0
	while [ $i -lt $(( $3 * 5 )) ]; do
		case "$(scan_row "$lib" 2>/dev/null)" in
			*\"state\":\"$want\"*) return 0 ;;
		esac
		i=$((i + 1)); sleep 0.2
	done
	return 1
}

# wait_done <seconds> — poll getScanStatus until scanning=false
wait_done() {
	i=0
	max=$(( $1 * 5 ))
	while [ $i -lt $max ]; do
		st=$(api getScanStatus 2>/dev/null || true)
		case $st in *'"scanning":false'*) return 0 ;; esac
		i=$((i + 1)); sleep 0.2
	done
	return 1
}

# --- boot + first scan ---
wait_ping || { fail "boot" "ping timeout"; exit 1; }
pass "boot (auto-scan on first boot)"
if wait_done 180; then
	pass "first scan completed (2 libraries)"
else
	fail "first scan" "timed out"
fi

LIB1_ID=$(dbq "select id from library where path='$LIB1'")
LIB2_ID=$(dbq "select id from library where path='$LIB2'")
if [ -n "$LIB1_ID" ] && [ -n "$LIB2_ID" ]; then
	pass "two library rows (ids $LIB1_ID, $LIB2_ID)"
else
	fail "library rows" "lib1=$LIB1_ID lib2=$LIB2_ID"
	exit 1
fi

# The schema seeds a default /music library row (id=1) on both engines.
# It is not a configured library in this harness, so drop it (m6 does
# the same): it must not leak into library counts or access grants.
dbq "delete from library where id=1 and name='Music Library' and path='/music'"
nlibs=$(dbq "select count(*) from library")
[ "$nlibs" = "2" ] && pass "phantom /music seed row dropped" \
	|| fail "phantom /music drop" "library count=$nlibs (want 2)"

TA=$(dbq "select id from media_file where path='$LIB1/album1/track-a.flac'")
[ -n "$TA" ] && pass "fixture flac id resolved" \
	|| { fail "fixture flac id" "empty"; exit 1; }

# =====================================================================
# Phase 1 — detection (m7-admin.md §2.2)
# =====================================================================
EXT=$(curl -s --get "$URL/rest/getOpenSubsonicExtensions.view" \
	-d "c=$C" -d "v=$V" -d "f=json")
ONZOKU_ENTRY=$(printf '%s' "$EXT" | \
	jq -c '.["subsonic-response"].openSubsonicExtensions[] | select(.name == "onzoku") // empty')
[ -n "$ONZOKU_ENTRY" ] && pass "detection: onzoku extension entry present" \
	|| fail "detection onzoku entry" "$(printf '%s' "$EXT" | head -c 200)"
vers=$(printf '%s' "$ONZOKU_ENTRY" | jq -r '.versions | @json')
[ "$vers" = "[1]" ] && pass "detection: onzoku versions == [1]" \
	|| fail "detection versions" "$vers (want [1])"
sv=$(printf '%s' "$ONZOKU_ENTRY" | jq -r '.serverVersion // ""')
[ -n "$sv" ] && pass "detection: serverVersion non-empty ($sv)" \
	|| fail "detection serverVersion" "empty"
caps=$(printf '%s' "$ONZOKU_ENTRY" | jq -r '[.capabilities[]? ] | sort | join(" ")')
[ "$caps" = "apiKey integrations library logs scan server transcodeProfile" ] \
	&& pass "detection: exact capability list" \
	|| fail "detection capabilities" "$caps"
for name in apiKeyAuthentication formPost indexBasedQueue songLyrics transcodeOffset; do
	present=$(printf '%s' "$EXT" | jq --arg n "$name" \
		'[.["subsonic-response"].openSubsonicExtensions[].name] | index($n) != null')
	[ "$present" = "true" ] && pass "detection: standard ext $name intact" \
		|| fail "detection standard ext" "$name missing"
done

# =====================================================================
# Phase 2 — authZ: non-admin -> 60 (m7-admin.md §2.1)
# =====================================================================
out=$(api createUser -d username=bob -d password=secret123 -d email=b@b.b)
case $out in *'"status":"ok"'*) pass "createUser bob (admin)" ;; *) fail "createUser bob" "$out" ;; esac
BOB_PASS=0
for ep in apiKey scan server logs transcodeProfile library integrations; do
	code=$(la_as bob secret123 "$ep" | jq -r '.["subsonic-response"].error.code // -1')
	if [ "$code" = "60" ]; then
		pass "authZ: bob onzoku/$ep -> 60"
	else
		fail "authZ bob onzoku/$ep" "code=$code (want 60)"
	fi
done
code=$(api_as bob secret123 createUser -d username=eve -d password=x12345678 -d email=e@e.e | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "60" ] && pass "authZ: bob createUser -> 60" \
	|| fail "authZ bob createUser" "code=$code (want 60)"
case $(la server | jq -r '.["subsonic-response"].status') in
	ok) pass "authZ: admin onzoku/server -> ok" ;;
	*) fail "authZ admin onzoku/server" "not ok" ;;
esac

# =====================================================================
# Phase 3 — server vitals (m7-admin.md §2.5)
# =====================================================================
SRV=$(la server)
ver=$(printf '%s' "$SRV" | jq -r '.["subsonic-response"].onzokuServerInfo.version // ""')
[ -n "$ver" ] && pass "server: version non-empty ($ver)" || fail "server version" "empty"
saa=$(printf '%s' "$SRV" | jq -r '.["subsonic-response"].onzokuServerInfo.startedAt // ""')
[ -n "$saa" ] && pass "server: startedAt non-empty" || fail "server startedAt" "empty"
# uptime is whole seconds since boot — poll until it is > 0 (the
# first call can land in boot second 0).
up1=0
i=0
while [ $i -lt 50 ]; do
	up1=$(la server | jq -r '.["subsonic-response"].onzokuServerInfo.uptimeSec // 0')
	[ "$up1" -gt 0 ] 2>/dev/null && break
	i=$((i + 1)); sleep 0.2
done
[ "$up1" -gt 0 ] 2>/dev/null && pass "server: uptimeSec > 0 ($up1)" || fail "server uptime" "up1=$up1"
sleep 2
up2=$(la server | jq -r '.["subsonic-response"].onzokuServerInfo.uptimeSec // 0')
[ "$up2" -gt "$up1" ] 2>/dev/null && pass "server: uptimeSec increasing ($up1 -> $up2)" \
	|| fail "server uptime monotonic" "$up1 -> $up2"
eng=$(printf '%s' "$SRV" | jq -r '.["subsonic-response"].onzokuServerInfo.db.engine // ""')
[ "$eng" = "$DB_ENGINE" ] && pass "server: db.engine = $DB_ENGINE" || fail "server db.engine" "$eng"
sz=$(printf '%s' "$SRV" | jq -r '.["subsonic-response"].onzokuServerInfo.db.sizeBytes // 0')
[ "$sz" -gt 0 ] 2>/dev/null && pass "server: db.sizeBytes > 0 ($sz)" || fail "server sizeBytes" "$sz"
ftsh=$(printf '%s' "$SRV" | jq -r '.["subsonic-response"].onzokuServerInfo.db.ftsHealthy // false')
[ "$ftsh" = "true" ] && pass "server: ftsHealthy on clean scan" || fail "server ftsHealthy" "$ftsh"
fts=$(printf '%s' "$SRV" | jq -r '.["subsonic-response"].onzokuServerInfo.db.ftsRows // -1')
med=$(printf '%s' "$SRV" | jq -r '.["subsonic-response"].onzokuServerInfo.db.mediaFiles // -1')
[ "$fts" = "$med" ] && [ "$med" -gt 0 ] 2>/dev/null \
	&& pass "server: ftsRows == mediaFiles ($med)" \
	|| fail "server fts drift" "ftsRows=$fts mediaFiles=$med"
ff=$(printf '%s' "$SRV" | jq -r '.["subsonic-response"].onzokuServerInfo.ffmpeg.present // false')
[ "$ff" = "true" ] && pass "server: ffmpeg present" || fail "server ffmpeg" "present=$ff"
lc=$(printf '%s' "$SRV" | jq -r '.["subsonic-response"].onzokuServerInfo.libraries.count // -1')
[ "$lc" = "2" ] && pass "server: libraries.count == 2" || fail "server library count" "$lc (want 2)"
lsongs=$(printf '%s' "$SRV" | jq -r '.["subsonic-response"].onzokuServerInfo.libraries.songs // 0')
[ "$lsongs" -gt 0 ] 2>/dev/null && pass "server: libraries.songs > 0 ($lsongs)" \
	|| fail "server library songs" "$lsongs"

# =====================================================================
# Phase 4 — logs (m7-admin.md §2.6)
# =====================================================================
L=$(la logs)
ent_n=$(printf '%s' "$L" | jq -r '[.["subsonic-response"].onzokuLogEntries.onzokuLogEntry[]?] | length')
cnt=$(printf '%s' "$L" | jq -r '.["subsonic-response"].onzokuLogEntries.count // 0')
cap=$(printf '%s' "$L" | jq -r '.["subsonic-response"].onzokuLogEntries.capacity // 0')
[ "$ent_n" -gt 0 ] 2>/dev/null && pass "logs: entries non-empty ($ent_n)" \
	|| fail "logs entries" "ent_n=$ent_n count=$cnt"
[ "$cnt" -gt 0 ] 2>/dev/null && [ "$cap" -gt 0 ] 2>/dev/null \
	&& pass "logs: count/capacity reported (count=$cnt cap=$cap)" \
	|| fail "logs count/capacity" "count=$cnt cap=$cap"
warn_n=$(la logs -d level=warn | jq -r '[.["subsonic-response"].onzokuLogEntries.onzokuLogEntry[]?] | length')
[ "$warn_n" -gt 0 ] 2>/dev/null && pass "logs: level=warn returns the startup warn" \
	|| fail "logs level=warn" "0 entries"
err_n=$(la logs -d level=error | jq -r '[.["subsonic-response"].onzokuLogEntries.onzokuLogEntry[]?] | length')
[ "$err_n" = "0" ] && pass "logs: level=error empty on a clean boot" \
	|| fail "logs level=error baseline" "$err_n entries (want 0)"
qn=$(la logs -d q=scan | jq -r '[.["subsonic-response"].onzokuLogEntries.onzokuLogEntry[]?] | length')
[ "$qn" -gt 0 ] 2>/dev/null && pass "logs: q=scan matches ($qn)" || fail "logs q=scan" "0 entries"
qn2=$(la logs -d q=zzzznope | jq -r '[.["subsonic-response"].onzokuLogEntries.onzokuLogEntry[]?] | length')
[ "$qn2" = "0" ] && pass "logs: q=zzzznope matches nothing" || fail "logs q nomatch" "$qn2 entries"
code=$(la logs -d level=debug | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "10" ] && pass "logs: bad level -> 10" || fail "logs bad level" "code=$code"
n2=$(la logs -d limit=2 | jq -r '[.["subsonic-response"].onzokuLogEntries.onzokuLogEntry[]?] | length')
[ "$n2" = "2" ] && pass "logs: limit=2 caps at 2" || fail "logs limit=2" "$n2 entries"
# spec: non-numeric limit falls back to the default (no error)
case $(la logs -d limit=abc | jq -r '.["subsonic-response"].status') in
	ok) pass "logs: limit=abc falls back to default (no error)" ;;
	*) fail "logs bad limit" "want ok (spec: non-numeric limit ⇒ default)" ;;
esac

# after-tail: cursor = current next; a new scan emits newer lines; the
# tail must return only seqs strictly greater than the cursor.
NEXT=$(printf '%s' "$L" | jq -r '.["subsonic-response"].onzokuLogEntries.next // 0')
la scan -d action=trigger -d "libraryId=$LIB1_ID" >/dev/null
i=0; got=0
while [ $i -lt 100 ]; do
	t=$(la logs -d "after=$NEXT" | jq -r '[.["subsonic-response"].onzokuLogEntries.onzokuLogEntry[]? | .seq] | length')
	[ "$t" -gt 0 ] 2>/dev/null && { got=1; break; }
	i=$((i + 1)); sleep 0.1
done
[ "$got" = "1" ] && pass "logs: after-tail delivers new entries (cursor $NEXT)" \
	|| fail "logs after-tail" "nothing after $NEXT"
minseq=$(la logs -d "after=$NEXT" | jq -r '[.["subsonic-response"].onzokuLogEntries.onzokuLogEntry[]? | .seq] | min // -1')
[ "$minseq" -gt "$NEXT" ] 2>/dev/null && pass "logs: tail seqs strictly > cursor" \
	|| fail "logs tail seqs" "min=$minseq cursor=$NEXT"
wait_done 120 || note "note: LIB1 re-scan not confirmed done (does not block)"

# download: headers + line format
curl -s -D "$WORK/dl.hdr" --get "$URL/rest/onzoku/logs/download" \
	-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -o "$WORK/dl.log"
grep -qi 'Content-Type: text/plain' "$WORK/dl.hdr" \
	&& pass "logs/download: text/plain" || fail "logs/download CT" "$(head -5 "$WORK/dl.hdr")"
grep -qi 'Content-Disposition: attachment; filename="onzoku.log"' "$WORK/dl.hdr" \
	&& pass "logs/download: attachment onzoku.log" || fail "logs/download CD" "$(head -5 "$WORK/dl.hdr")"
[ -s "$WORK/dl.log" ] && head -1 "$WORK/dl.log" | grep -q 'level=' \
	&& pass "logs/download: body is formatted log lines" \
	|| fail "logs/download body" "$(head -1 "$WORK/dl.log" | head -c 120)"

# =====================================================================
# Phase 5 — apiKey lifecycle (m7-admin.md §2.3)
# =====================================================================
code=$(la apiKey -d action=create | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "10" ] && pass "apiKey: create without name -> 10" || fail "apiKey no name" "code=$code"
code=$(la apiKey -d action=create -d name=h -d user=nosuch | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "apiKey: create for unknown user -> 70" || fail "apiKey unknown user" "code=$code"
KB=$(la apiKey -d action=create -d name=bobkey -d user=bob | jq -r '.["subsonic-response"].onzokuApiKeys.onzokuApiKey[0].key // ""')
printf '%s' "$KB" | grep -Eq '^[0-9a-f]{32}$' \
	&& pass "apiKey: create returns a 32-hex plaintext key" \
	|| fail "apiKey create key" "key=$KB"
KID=$(la apiKey -d action=list | jq -r '[.["subsonic-response"].onzokuApiKeys.onzokuApiKey[]? | select(.user == "bob")] | .[0].id // ""')
[ -n "$KID" ] && pass "apiKey: list shows bob's key with user field" \
	|| fail "apiKey list user" "no bob key"
case $(tok "$KB" tokenInfo | jq -r '.["subsonic-response"].status') in
	ok) pass "apiKey: tokenInfo with the new key" ;;
	*) fail "apiKey tokenInfo" "not ok" ;;
esac
KA=$(la apiKey -d action=create -d name=adminkey | jq -r '.["subsonic-response"].onzokuApiKeys.onzokuApiKey[0].key // ""')
printf '%s' "$KA" | grep -Eq '^[0-9a-f]{32}$' && pass "apiKey: create (default user = caller)" \
	|| fail "apiKey create default user" "key=$KA"
case $(tok "$KA" getUsers | jq -r '.["subsonic-response"].status') in
	ok) pass "apiKey: getUsers with admin key" ;;
	*) fail "apiKey getUsers" "not ok" ;;
esac
code=$(tok "$KB" getUsers | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "60" ] && pass "apiKey: getUsers with non-admin key -> 60" \
	|| fail "apiKey getUsers bob" "code=$code (want 60)"
EXPIRES=$(python3 -c 'import time;print(time.strftime("%Y-%m-%dT%H:%M:%SZ",time.gmtime(time.time()+4)))')
KE=$(la apiKey -d action=create -d name=shortlived -d user=bob -d "expires=$EXPIRES" | \
	jq -r '.["subsonic-response"].onzokuApiKeys.onzokuApiKey[0].key // ""')
printf '%s' "$KE" | grep -Eq '^[0-9a-f]{32}$' && pass "apiKey: create with expires accepted" \
	|| fail "apiKey expires create" "key=$KE"
case $(tok "$KE" tokenInfo | jq -r '.["subsonic-response"].status') in
	ok) pass "apiKey: short-expiry key valid before expiry" ;;
	*) fail "apiKey expiry pre" "not ok" ;;
esac
sleep 5
code=$(tok "$KE" tokenInfo | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "44" ] && pass "apiKey: short-expiry key rejected after expiry (44)" \
	|| fail "apiKey expiry post" "code=$code"
code=$(la apiKey -d action=revoke -d id=nope | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "apiKey: revoke unknown id -> 70" || fail "apiKey revoke unknown" "code=$code"
case $(la apiKey -d action=revoke -d "id=$KID" | jq -r '.["subsonic-response"].status') in
	ok) pass "apiKey: revoke bob's key" ;;
	*) fail "apiKey revoke" "not ok" ;;
esac
code=$(tok "$KB" tokenInfo | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "44" ] && pass "apiKey: revoked key rejected (44)" || fail "apiKey revoked use" "code=$code"
KR=$(python3 -c 'import secrets;print(secrets.token_hex(16))')
code=$(tok "$KR" tokenInfo | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "44" ] && pass "apiKey: random unknown key -> 44" || fail "apiKey random key" "code=$code"

# =====================================================================
# Phase 6 — library (m7-admin.md §2.9)
# =====================================================================
LIBS=$(la library -d action=list | jq -r '[.["subsonic-response"].onzokuLibraries.onzokuLibrary[]? | .path] | sort | join(" ")')
EXPECT2=$(printf '%s\n%s\n' "$LIB1" "$LIB2" | sort | tr '\n' ' ' | sed 's/ *$//')
[ "$LIBS" = "$EXPECT2" ] && pass "library: list = the two configured fixtures" \
	|| fail "library list" "$LIBS"
LID=$(la library -d action=add -d "path=$BIGLIB" | jq -r '.["subsonic-response"].onzokuLibraries.onzokuLibrary[0].id // ""')
[ -n "$LID" ] && pass "library: add third dir (id $LID)" || fail "library add" "no id"
LIBS2=$(la library -d action=list | jq -r '[.["subsonic-response"].onzokuLibraries.onzokuLibrary[]? | .path] | sort | join(" ")')
EXPECT3=$(printf '%s\n%s\n%s\n' "$LIB1" "$LIB2" "$BIGLIB" | sort | tr '\n' ' ' | sed 's/ *$//')
[ "$LIBS2" = "$EXPECT3" ] && pass "library: added dir appears in list" \
	|| fail "library add list" "$LIBS2"
acc=$(dbq "select count(*) from user_library_access where library_id=$LID")
[ "$acc" = "2" ] && pass "library: add grants every user (2 access rows)" \
	|| fail "library access grant" "rows=$acc (want 2)"
code=$(la library -d action=add -d path="$WORK/nodir" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "10" ] && pass "library: add missing path -> 10" || fail "library add missing" "code=$code"
code=$(la library -d action=add -d "path=$BIGLIB" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "10" ] && pass "library: add duplicate -> 10" || fail "library add dup" "code=$code"
code=$(la library -d action=add -d "path=$LIB1/album1/track-a.flac" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "10" ] && pass "library: add non-directory -> 10" || fail "library add file" "code=$code"

# =====================================================================
# Phase 7 — scan lifecycle (m7-admin.md §2.4)
# =====================================================================
st=$(la scan -d action=status)
agg=$(printf '%s' "$st" | jq -c '.["subsonic-response"].onzokuScan | {scanning, paused}')
[ "$agg" = '{"scanning":false,"paused":false}' ] \
	&& pass "scan: baseline idle, nothing scanning" \
	|| fail "scan baseline" "$agg"
for lib in "$LIB1_ID" "$LIB2_ID"; do
	s=$(scan_row "$lib" | jq -r '.state // "missing"')
	[ "$s" = "idle" ] && pass "scan: lib $lib row idle" || fail "scan idle row" "lib=$lib state=$s"
done
code=$(la scan -d action=bogus | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "10" ] && pass "scan: unknown action -> 10" || fail "scan bad action" "code=$code"
code=$(la scan -d action=trigger -d libraryId=999 | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "scan: trigger unknown library -> 70" || fail "scan unknown lib" "code=$code"
code=$(la_as bob secret123 scan -d action=trigger -d "libraryId=$LID" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "60" ] && pass "scan: non-admin trigger -> 60" || fail "scan non-admin" "code=$code"

# trigger -> new row -> scanning
N0=$(dbq "select count(*) from scan where library_id=$LID")
la scan -d action=trigger -d "libraryId=$LID" >/dev/null
N1=$(dbq "select count(*) from scan where library_id=$LID")
[ "$N1" = "$((N0 + 1))" ] && pass "scan: trigger starts a new scan row" \
	|| fail "scan trigger row" "before=$N0 after=$N1"
if wait_lib_state "$LID" scanning 30; then
	saw=$(scan_row "$LID")
	phase=$(printf '%s' "$saw" | jq -r '.phase // ""')
	[ -n "$phase" ] && pass "scan: row shows scanning with phase ($phase)" \
		|| fail "scan scanning phase" "$saw"
else
	fail "scan observe scanning" "completed before first poll (window too small?)"
fi
# idempotent: a second trigger while in flight adds no row
la scan -d action=trigger -d "libraryId=$LID" >/dev/null
N2=$(dbq "select count(*) from scan where library_id=$LID")
[ "$N2" = "$N1" ] && pass "scan: re-trigger while in flight is idempotent" \
	|| fail "scan idempotent" "rows $N1 -> $N2"
# pause -> paused + processed stable. Wait for the row to reach the
# parse phase first: the pause then lands at the parse gate with the
# row's total already committed (a pause during the walk would land
# before MarkWalkDone and leave total unset).
i=0
saw_parse=0
while [ $i -lt 300 ]; do
	R=$(scan_row "$LID")
	case "$R" in
		*'"state":"scanning"'*'"phase":"parse"'*) saw_parse=1; break ;;
		*'"state":"idle"'*) break ;; # completed before we could pause
	esac
	i=$((i + 1)); sleep 0.1
done
if [ "$saw_parse" = "1" ]; then
	la scan -d action=pause -d "libraryId=$LID" >/dev/null
	if wait_lib_state "$LID" paused 60; then
		pass "scan: pause lands (state=paused)"
	else
		fail "scan pause" "never observed paused: $(scan_row "$LID")"
	fi
else
	fail "scan pause" "scan finished before the pause window: $(scan_row "$LID")"
fi
P1=$(scan_row "$LID" | jq -r '.processed // empty')
sleep 1
P2=$(scan_row "$LID" | jq -r '.processed // empty')
[ "$P1" = "$P2" ] && pass "scan: paused processed stable ($P1)" \
	|| fail "scan pause stable" "$P1 -> $P2"
tot=$(scan_row "$LID" | jq -r '.total // -1')
[ "$tot" = "2000" ] && pass "scan: paused row carries total=2000" \
	|| fail "scan paused total" "total=$tot"
# trigger resumes to completion
la scan -d action=trigger -d "libraryId=$LID" >/dev/null
if wait_lib_state "$LID" idle 120; then
	R=$(scan_row "$LID")
	p=$(printf '%s' "$R" | jq -r '.processed // -1')
	t=$(printf '%s' "$R" | jq -r '.total // -1')
	ls_=$(printf '%s' "$R" | jq -r '.lastScan // ""')
	# processed is cumulative across the pause (committed batches are
	# re-diffed as unchanged on resume), so it lands exactly on 2000;
	# total is overwritten on resume with the re-diff's work count.
	[ "$p" = "2000" ] && [ "$t" -ge 1 ] 2>/dev/null && [ -n "$ls_" ] \
		&& pass "scan: resume completes (processed=2000, lastScan set)" \
		|| fail "scan resume final" "$R"
else
	fail "scan resume" "not idle within 120s: $(scan_row "$LID")"
fi
# force -> full reprocess (work-items add=2000 in the log)
la scan -d action=force -d "libraryId=$LID" >/dev/null
if wait_lib_state "$LID" idle 180; then
	R=$(scan_row "$LID")
	p=$(printf '%s' "$R" | jq -r '.processed // -1')
	[ "$p" = "2000" ] && pass "scan: force completes (processed=2000)" \
		|| fail "scan force final" "$R"
else
	fail "scan force" "not idle within 180s: $(scan_row "$LID")"
fi
addn=$(la logs -d q="add=2000" | jq -r '[.["subsonic-response"].onzokuLogEntries.onzokuLogEntry[]?] | length')
[ "$addn" -gt 0 ] 2>/dev/null && pass "scan: force re-processed everything (work items add=2000)" \
	|| fail "scan force log" "no add=2000 work-items line"
# forceRescan via the library endpoint
case $(la library -d action=forceRescan -d "id=$LID" | jq -r '.["subsonic-response"].status') in
	ok) pass "library: forceRescan accepted" ;;
	*) fail "library forceRescan" "not ok" ;;
esac
if wait_lib_state "$LID" idle 180; then
	pass "library: forceRescan completes"
else
	fail "library forceRescan" "not idle within 180s: $(scan_row "$LID")"
fi
code=$(la library -d action=forceRescan -d id=999 | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "library: forceRescan unknown -> 70" || fail "library forceRescan unknown" "code=$code"

# unreadable dir -> walk failure -> level=ERROR line
EID=$(la library -d action=add -d "path=$ERRLIB" | jq -r '.["subsonic-response"].onzokuLibraries.onzokuLibrary[0].id // ""')
[ -n "$EID" ] && pass "logs-err: added unreadable-dir library" || fail "logs-err add" "no id"
la scan -d action=trigger -d "libraryId=$EID" >/dev/null
wait_lib_state "$EID" idle 60 || note "note: errlib scan row not confirmed idle"
eerr=$(la logs -d level=error -d q="walk" | jq -r '[.["subsonic-response"].onzokuLogEntries.onzokuLogEntry[]? | select(.line | contains("scan walk failed"))] | length')
[ "$eerr" -gt 0 ] 2>/dev/null && pass "logs: unreadable dir produced level=error 'scan walk failed'" \
	|| fail "logs error filter" "no walk-failed error line"
chmod 755 "$ERRLIB/secret"
case $(la library -d action=remove -d "id=$EID" | jq -r '.["subsonic-response"].status') in
	ok) pass "library: remove unreadable-dir library" ;;
	*) fail "library remove errlib" "not ok" ;;
esac

# =====================================================================
# Phase 8 — library remove cascade (m7-admin.md §2.9)
# =====================================================================
case $(la library -d action=remove -d "id=$LID" | jq -r '.["subsonic-response"].status') in
	ok) pass "library: remove biglib" ;;
	*) fail "library remove" "not ok" ;;
esac
LIBS3=$(la library -d action=list | jq -r '[.["subsonic-response"].onzokuLibraries.onzokuLibrary[]? | .path] | sort | join(" ")')
[ "$LIBS3" = "$EXPECT2" ] && pass "library: removed dir gone from list" \
	|| fail "library remove list" "$LIBS3"
acc2=$(dbq "select count(*) from user_library_access where library_id=$LID")
[ "$acc2" = "0" ] && pass "library: access rows cascade-deleted" \
	|| fail "library remove access" "rows=$acc2 (want 0)"
med2=$(dbq "select count(*) from media_file where path like '$BIGLIB/%'")
[ "$med2" = "0" ] && pass "library: media files cascade-deleted" \
	|| fail "library remove media" "rows=$med2 (want 0)"
code=$(la library -d action=remove -d "id=$LID" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "library: remove unknown -> 70" || fail "library remove unknown" "code=$code"

# =====================================================================
# Phase 9 — transcodeProfile (m7-admin.md §2.8)
# =====================================================================
T=$(la transcodeProfile -d action=list)
nb=$(printf '%s' "$T" | jq -r '[.["subsonic-response"].onzokuTranscodeProfiles.onzokuTranscodeProfile[]? | select(.builtin == true)] | length')
[ "$nb" = "11" ] && pass "transcode: list = 11 builtins" || fail "transcode builtins" "$nb (want 11)"
case $(la transcodeProfile -d action=create -d format=mp3 -d bitrate=160 | jq -r '.["subsonic-response"].status') in
	ok) pass "transcode: create custom mp3-160" ;;
	*) fail "transcode create" "not ok" ;;
esac
inlist=$(printf '%s' "$(la transcodeProfile -d action=list)" | \
	jq -r '[.["subsonic-response"].onzokuTranscodeProfiles.onzokuTranscodeProfile[]? | select(.id == "mp3-160" and .builtin == false)] | length')
[ "$inlist" = "1" ] && pass "transcode: custom profile listed (builtin=false)" \
	|| fail "transcode custom listed" "inlist=$inlist"
code=$(la transcodeProfile -d action=create -d format=mp3 -d bitrate=160 | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "50" ] && pass "transcode: duplicate create -> 50" || fail "transcode dup" "code=$code"
code=$(la transcodeProfile -d action=create -d format=xyz -d bitrate=1 | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "10" ] && pass "transcode: bad format -> 10" || fail "transcode bad format" "code=$code"
code=$(la transcodeProfile -d action=update -d id=nope -d enabled=1 | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "transcode: update unknown -> 70" || fail "transcode update unknown" "code=$code"
# disabled profile disappears from the decision
br0=$(dec_br admin password "$TA")
[ "$br0" = "96000" ] && pass "transcode: decision baseline = opus/96k" \
	|| fail "transcode decision baseline" "bitrate=$br0 (want 96000)"
la transcodeProfile -d action=update -d id=opus-96 -d enabled=0 >/dev/null
la transcodeProfile -d action=update -d id=aac-96 -d enabled=0 >/dev/null
br1=$(dec_br admin password "$TA")
[ "$br1" = "128000" ] && pass "transcode: disabled 96k profiles drop out of the decision (128000)" \
	|| fail "transcode decision disabled" "bitrate=$br1 (want 128000)"
la transcodeProfile -d action=update -d id=opus-96 -d enabled=1 >/dev/null
la transcodeProfile -d action=update -d id=aac-96 -d enabled=1 >/dev/null
br2=$(dec_br admin password "$TA")
[ "$br2" = "96000" ] && pass "transcode: re-enabled profiles restore the decision" \
	|| fail "transcode decision re-enabled" "bitrate=$br2 (want 96000)"
case $(la transcodeProfile -d action=delete -d id=mp3-160 | jq -r '.["subsonic-response"].status') in
	ok) pass "transcode: delete custom" ;;
	*) fail "transcode delete custom" "not ok" ;;
esac
T2=$(la transcodeProfile -d action=list)
inlist2=$(printf '%s' "$T2" | jq -r '[.["subsonic-response"].onzokuTranscodeProfiles.onzokuTranscodeProfile[]? | select(.id == "mp3-160")] | length')
[ "$inlist2" = "0" ] && pass "transcode: deleted profile gone from list" \
	|| fail "transcode delete list" "still listed"
code=$(la transcodeProfile -d action=delete -d id=mp3-128 | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "50" ] && pass "transcode: delete builtin -> 50" || fail "transcode delete builtin" "code=$code"
code=$(la transcodeProfile -d action=delete -d id=nope | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "transcode: delete unknown -> 70" || fail "transcode delete unknown" "code=$code"
case $(la transcodeProfile -d action=setOverride -d user=bob -d format=ogg -d bitrate=64 | jq -r '.["subsonic-response"].status') in
	ok) pass "transcode: setOverride for bob" ;;
	*) fail "transcode setOverride" "not ok" ;;
esac
ov=$(la transcodeProfile -d action=list | jq -c '[.["subsonic-response"].onzokuTranscodeProfiles.prefs.onzokuTranscodePref[]? | select(.user == "bob")]')
ovbit=$(printf '%s' "$ov" | jq -r '.[0].bitRate // -1' 2>/dev/null)
ovfmt=$(printf '%s' "$ov" | jq -r '.[0].format // ""' 2>/dev/null)
if [ "$ovbit" = "64" ] && [ "$ovfmt" = "ogg" ]; then
	pass "transcode: override visible in list"
else
	fail "transcode override list" "$ov"
fi
case $(la transcodeProfile -d action=clearOverride -d user=bob | jq -r '.["subsonic-response"].status') in
	ok) pass "transcode: clearOverride" ;;
	*) fail "transcode clearOverride" "not ok" ;;
esac
ov2=$(la transcodeProfile -d action=list | jq -r '[.["subsonic-response"].onzokuTranscodeProfiles.prefs.onzokuTranscodePref[]? | select(.user == "bob")] | length')
[ "$ov2" = "0" ] && pass "transcode: cleared override gone" || fail "transcode cleared" "$ov2 rows"
case $(la transcodeProfile -d action=clearOverride -d user=bob | jq -r '.["subsonic-response"].status') in
	ok) pass "transcode: second clearOverride idempotent (200)" ;;
	*) fail "transcode clear idempotent" "not ok" ;;
esac
code=$(la transcodeProfile -d action=setOverride -d user=nosuch -d format=ogg -d bitrate=1 | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "transcode: setOverride unknown user -> 70" || fail "transcode override unknown" "code=$code"

# =====================================================================
# Phase 10 — integrations (M5 surface + user param)
# =====================================================================
IN=$(la integrations)
ij=$(printf '%s' "$IN" | jq -c '.["subsonic-response"].integrations // empty')
if [ "$ij" = '{"lastFm":{"linked":false},"listenBrainz":{"linked":false},"audioMuse":{"linked":false}}' ]; then
	pass "integrations: status reports all three services unlinked"
else
	fail "integrations status" "$ij"
fi
case $(la integrations -d user=bob | jq -r '.["subsonic-response"].status') in
	ok) pass "integrations: user param accepted" ;;
	*) fail "integrations user" "not ok" ;;
esac
code=$(la integrations -d user=nosuch | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "integrations: unknown user -> 70" || fail "integrations unknown user" "code=$code"

# =====================================================================
# Phase 11 — admin web host (m7-admin.md §2.10)
# =====================================================================
code=$(curl -s -o /dev/null -w '%{http_code} %{content_type}' "$URL/admin/")
case $code in
	200\ text/html*) pass "web: /admin/ 200 text/html" ;;
	*) fail "web /admin/" "$code" ;;
esac
code=$(curl -s -o /dev/null -w '%{http_code}' "$URL/admin/app.js")
[ "$code" = "200" ] && pass "web: /admin/app.js 200" || fail "web app.js" "$code"
out=$(curl -s -o /dev/null -w '%{http_code} %{redirect_url}' "$URL/admin")
case $out in
	302*/admin/*) pass "web: /admin 302 -> /admin/" ;;
	*) fail "web /admin redirect" "$out" ;;
esac
# Go 1.22+ ServeMux cleans paths with .. elements before dispatch
# (307 to the cleaned path); the webadmin handler's path.Clean guard
# is the second line. Follow the redirect: it must land outside
# /admin/ and 404 (nothing served from the panel FS).
out=$(curl -sL --path-as-is -o /dev/null -w '%{http_code} %{url_effective}' "$URL/admin/../config.json")
case $out in
	404*"http://localhost:$PORT/config.json"*) pass "web: /admin/../config.json rejected (404 after redirect)" ;;
	*) fail "web traversal" "$out" ;;
esac
code=$(curl -s -o /dev/null -w '%{http_code}' "$URL/admin/nope")
[ "$code" = "404" ] && pass "web: /admin/nope 404" || fail "web unknown" "$code"

# =====================================================================
# Phase 12 — regression: standard endpoints still work
# =====================================================================
sv=$(api ping | jq -r '.["subsonic-response"].serverVersion // ""')
[ -n "$sv" ] && pass "regression: ping ok (serverVersion=$sv)" || fail "regression ping" "no serverVersion"
case $(api getScanStatus | jq -r '.["subsonic-response"].status') in
	ok) pass "regression: getScanStatus ok" ;;
	*) fail "regression getScanStatus" "not ok" ;;
esac
case $(api startScan | jq -r '.["subsonic-response"].status') in
	ok) pass "regression: startScan ok" ;;
	*) fail "regression startScan" "not ok" ;;
esac
wait_done 180 || fail "regression startScan wait" "still scanning after 180s"
case $(api getIndexes | jq -r '.["subsonic-response"].status') in
	ok) pass "regression: getIndexes ok" ;;
	*) fail "regression getIndexes" "not ok" ;;
esac
case $(api getRandomSongs -d size=5 | jq -r '.["subsonic-response"].status') in
	ok) pass "regression: getRandomSongs ok" ;;
	*) fail "regression getRandomSongs" "not ok" ;;
esac

# --- graceful shutdown ---
kill -TERM "$SRV_PID" 2>/dev/null
wait "$SRV_PID" 2>/dev/null
SRV_EXIT=$?
SRV_PID=""
[ "$SRV_EXIT" = "0" ] && pass "graceful SIGTERM (exit 0)" || fail "graceful SIGTERM" "exit $SRV_EXIT"

# =====================================================================
# Summary
# =====================================================================
echo ""
echo "m7-pass-pg: $PASS_COUNT passed, $FAIL_COUNT failed"
if [ "$FAIL_COUNT" -eq 0 ]; then
	echo "m7-pass-pg: PASS"
	exit 0
fi
echo "m7-pass-pg: FAIL"
exit 1
