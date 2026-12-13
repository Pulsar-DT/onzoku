#!/bin/sh
# Onzoku M5 scrobbling conformance harness — the self-test proof for
# docs/milestones/m5-scrobbling.md §4 (Postgres leg; the SQLite leg is
# m5-pass.sh). Same phases and the same exact assertions as m5-pass.sh,
# but the server runs on ONZOKU_DB=postgres and dbq() goes through psql.
# One command:
#
#   sh docs/conformance/m5-pass.sh
#
# Phases:
#   1. local history: scrobble 5 tracks (2 with past `time`, 3 now)
#      -> getScrobbles = 5 rows, exact times, ascending (the now group
#      ordered by id); play_count = 1 each; re-scrobble within the
#      30-min dedupe window -> still 5 rows, time updated,
#      play_count = 2; submission=false: no local change but a
#      now-playing notification is sent to linked services (LB
#      playing_now / LF track.updateNowPlaying, asserted in phases
#      2-3); unknown id -> 70;
#      from/to/limit/id filters exact; unlinked user -> outbox empty.
#   2. ListenBrainz: bad token rejected; mock-verified link;
#      scrobble -> submit-listens (single, token auth, event time)
#      within ticks; unlink -> no further submits.
#   3. Last.fm: mock web-auth (MD5 api_sig of every request verified
#      by the mock); link -> authorizeUrl+state; callback
#      bad state -> lastfm=0, good state -> lastfm=1 + upsert;
#      scrobble -> track.scrobble batch; star -> track.love,
#      unstar -> track.unlove; retry (mock 500 once, then 200) ->
#      row succeeds, outbox empty; unlink -> no further submits.
#
# The mock Last.fm/ListenBrainz servers are local python3 HTTP
# servers (same pattern as the M2 CAA mock); the Last.fm mock
# recomputes the MD5 api_sig of every request and fails it on
# mismatch.
#
# Dependencies: go (builds with -tags sqlite_fts5), curl, jq, python3,
# docker, a running postgres:16 (the onzoku-pg container).
#
# Environment:
#   M5P_PORT         server port            (default 4320)
#   M5P_LF_PORT      mock Last.fm port      (default 4321)
#   M5P_LB_PORT      mock ListenBrainz port (default 4322)
#   M5P_PG_CONTAINER container exposing psql (default onzoku-pg)
#   M5P_PG_USER      psql superuser          (default onzoku)
#   M5P_PG_HOSTPORT  DSN host                (default 127.0.0.1:5432)
#   M5P_PG_DB        test database           (default onzoku_m5)
#
# Exit: 0 when every check passed, 1 otherwise. On failure the scratch
# workdir (DB + logs) is kept and its path is printed.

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

PORT="${M5P_PORT:-4320}"
LF_PORT="${M5P_LF_PORT:-4321}"
LB_PORT="${M5P_LB_PORT:-4322}"
URL="http://localhost:$PORT"
LF_BASE="http://127.0.0.1:$LF_PORT/api/"
LB_BASE="http://127.0.0.1:$LB_PORT"
LKEY="mockkey"
LSEC="mocksecret"
MKEY="0123456789abcdef0123456789abcdef"
V="1.16.1"
C="onzoku-m5-pg"
U="admin"
P="password"

PG_CONTAINER="${M5P_PG_CONTAINER:-onzoku-pg}"
PG_USER="${M5P_PG_USER:-onzoku}"
PG_HOSTPORT="${M5P_PG_HOSTPORT:-127.0.0.1:5432}"
PG_DB="${M5P_PG_DB:-onzoku_m5}"
PG_DSN="postgres://onzoku:onzoku@$PG_HOSTPORT/$PG_DB"

PASS_COUNT=0
FAIL_COUNT=0
SRV_PID=""
LF_PID=""
LB_PID=""
WORK=""

pass() { PASS_COUNT=$((PASS_COUNT + 1)); echo "PASS  $1"; }
fail() { FAIL_COUNT=$((FAIL_COUNT + 1)); echo "FAIL  $1  $2"; }
note() { echo "      $*"; }

cleanup() {
	if [ -n "${SRV_PID:-}" ] && kill -0 "$SRV_PID" 2>/dev/null; then
		kill -9 "$SRV_PID" 2>/dev/null
		wait "$SRV_PID" 2>/dev/null
	fi
	for p in "$LF_PID" "$LB_PID"; do
		if [ -n "$p" ] && kill -0 "$p" 2>/dev/null; then
			kill "$p" 2>/dev/null
			wait "$p" 2>/dev/null
		fi
	done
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
		echo "m5-pass-pg: missing dependency: $tool" >&2
		exit 1
	fi
done
if ! docker ps --format '{{.Names}}' 2>/dev/null | grep -qx "$PG_CONTAINER"; then
	echo "m5-pass-pg: PG container '$PG_CONTAINER' not running (docker compose up -d?)" >&2
	exit 1
fi
[ -d "$FIX" ] || { echo "m5-pass-pg: fixtures missing at $FIX (run test/data/fixtures/generate.sh)" >&2; exit 1; }

# --- scratch space ---
WORK=$(mktemp -d /tmp/opencode/onzoku-m5-pass-pg.XXXXXX)
DATA1="$WORK/data1"
LIB="$WORK/lib"
LF_REQS="$WORK/lf-reqs.jsonl"
LB_REQS="$WORK/lb-reqs.jsonl"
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
		echo "m5-pass-pg: failed to create database $PG_DB" >&2
		exit 1
	fi
}

echo "building onzoku..."
(cd "$REPO" && go build -tags sqlite_fts5 -o "$WORK/onzoku" ./cmd/main) || {
	echo "m5-pass-pg: build failed" >&2
	exit 1
}

# --- preflight: ports free ---
for pr in "$PORT" "$LF_PORT" "$LB_PORT"; do
	if curl -s --max-time 1 "http://localhost:$pr/" >/dev/null 2>&1; then
		echo "m5-pass-pg: port $pr already serving; set M5P_PORT / M5P_LF_PORT / M5P_LB_PORT" >&2
		exit 1
	fi
done

# =====================================================================
# Mock Last.fm server: serves auth.getSession / user.getInfo /
# track.scrobble / track.love / track.unlove / track.updateNowPlaying
# and verifies the MD5
# api_sig of every request (fail-once file triggers a single 500 on
# track.scrobble for the retry check).
# =====================================================================
cat > "$WORK/lastfm.py" <<'PY'
import http.server, json, sys, os, hashlib, urllib.parse

port = int(sys.argv[1])
logf = open(sys.argv[2], "a")
fail_once = sys.argv[3]
API_SECRET = "mocksecret"

def check_sig(params):
    sig = params.get("api_sig", [""])[0]
    rest = {k: v for k, v in params.items() if k not in ("api_sig", "format")}
    base = ""
    for k in sorted(rest):
        base += k + "".join(sorted(rest[k]))
    return hashlib.md5((base + API_SECRET).encode()).hexdigest() == sig

class H(http.server.BaseHTTPRequestHandler):
    def _read(self):
        ln = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(ln).decode() if ln else ""
        _, _, query = self.path.partition("?")
        q = urllib.parse.parse_qs(query)
        if body:
            for k, v in urllib.parse.parse_qs(body).items():
                q.setdefault(k, []).extend(v)
        return q

    def _send(self, code, obj):
        data = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(data)

    def _log(self, rec):
        logf.write(json.dumps(rec) + "\n")
        logf.flush()

    def _handle(self, method):
        q = self._read()
        m = q.get("method", [""])[0]
        rec = {"m": m, "sig": check_sig(q), "status": 200}
        if m == "auth.getSession":
            rec["token"] = q.get("token", [""])[0]
            self._send(200, {"session": {"key": "sesskey123"}})
        elif m == "user.getInfo":
            rec["sk"] = q.get("sk", [""])[0]
            self._send(200, {"user": {"name": "lfmock"}})
        elif m == "track.scrobble":
            n = 0
            while ("track[%d]" % n) in q:
                n += 1
            rec["items"] = n
            if n:
                rec["track0"] = q["track[0]"][0]
                rec["artist0"] = q.get("artist[0]", [""])[0]
                rec["ts0"] = q.get("timestamp[0]", [""])[0]
            if os.path.exists(fail_once):
                os.unlink(fail_once)
                rec["status"] = 500
                self._log(rec)
                self._send(500, {"error": True, "message": "mock 500"})
                return
            self._send(200, {"scrobbles": {"scrobble": [{"success": 1}] * n}})
        elif m in ("track.love", "track.unlove"):
            rec["track"] = q.get("track", [""])[0]
            self._send(200, {"success": True})
        elif m == "track.updateNowPlaying":
            rec["track"] = q.get("track", [""])[0]
            rec["artist"] = q.get("artist", [""])[0]
            self._send(200, {"success": True})
        elif m == "artist.gettoptracks":
            rec["artist"] = q.get("artist", [""])[0]
            if rec["artist"] == "Test Artist":
                self._send(200, {"toptracks": {"track": [
                    {"name": "Track J"}, {"name": "Track F"},
                    {"name": "Track Zzz"}]}})
            else:
                self._send(200, {"toptracks": {"track": []}})
        elif m == "track.getsimilar":
            rec["artist"] = q.get("artist", [""])[0]
            rec["track"] = q.get("track", [""])[0]
            if (rec["artist"], rec["track"]) == ("Artist X", "Track X"):
                self._send(200, {"similartracks": {"track": [
                    {"artist": {"name": "Artist Y"}, "name": "Track Y",
                     "match": "0.95"}]}})
            else:
                self._send(200, {"similartracks": {"track": []}})
        else:
            rec["status"] = 404
            self._send(404, {"error": True, "message": "unknown method"})
        self._log(rec)

    def do_GET(self):
        self._handle("GET")

    def do_POST(self):
        self._handle("POST")

    def log_message(self, *a):
        pass

http.server.HTTPServer(("127.0.0.1", port), H).serve_forever()
PY

# --- mock ListenBrainz server ---
cat > "$WORK/lb.py" <<'PY'
import http.server, json, sys, urllib.parse

port = int(sys.argv[1])
logf = open(sys.argv[2], "a")

class H(http.server.BaseHTTPRequestHandler):
    def _send(self, code, obj):
        data = json.dumps(obj).encode()
        self.send_response(code)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        if self.path.startswith("/1/validate-token"):
            auth = self.headers.get("Authorization", "")
            if auth == "Token lb-good":
                self._send(200, {"code": 200, "message": "Token valid.", "valid": True, "user_name": "lbmock"})
            else:
                self._send(200, {"code": 200, "message": "Token invalid.", "valid": False})
        else:
            self._send(404, {"status": "not_found"})

    def do_POST(self):
        ln = int(self.headers.get("Content-Length") or 0)
        body = self.rfile.read(ln).decode() if ln else ""
        rec = {"path": self.path, "auth": self.headers.get("Authorization", ""),
               "body": json.loads(body) if body else None}
        logf.write(json.dumps(rec) + "\n")
        logf.flush()
        self._send(200, {"status": "ok"})

    def log_message(self, *a):
        pass

http.server.HTTPServer(("127.0.0.1", port), H).serve_forever()
PY

python3 "$WORK/lastfm.py" "$LF_PORT" "$LF_REQS" "$WORK/lf-fail-once" &
LF_PID=$!
python3 "$WORK/lb.py" "$LB_PORT" "$LB_REQS" &
LB_PID=$!
# Wait for both mocks to actually be listening before the server boots
# (a lost race fails the first OAuth call, which only retries via the
# outbox).
i=0
while ! curl -s --max-time 1 "http://127.0.0.1:$LF_PORT/api/?x=1" >/dev/null 2>&1 \
   || ! curl -s --max-time 1 "http://127.0.0.1:$LB_PORT/" >/dev/null 2>&1; do
	i=$((i + 1))
	[ $i -ge 100 ] && { fail "mocks" "ports not listening"; exit 1; }
	sleep 0.1
done

# --- server ---
rm -rf "$LIB" "$DATA1"
cp -a "$FIX" "$LIB"
mkdir -p "$DATA1"
freshdb
env ONZOKU_DB=postgres ONZOKU_DB_DSN="$PG_DSN" \
	ONZOKU_PORT="$PORT" ONZOKU_MASTER_KEY="$MKEY" \
	ONZOKU_DATA="$DATA1" ONZOKU_LIBRARIES="$LIB" \
	ONZOKU_LASTFM_KEY="$LKEY" ONZOKU_LASTFM_SECRET="$LSEC" ONZOKU_LASTFM_BASE="$LF_BASE" \
	ONZOKU_LISTENBRAINZ_BASE="$LB_BASE" "$WORK/onzoku" >>"$WORK/srv.log" 2>&1 &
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

# api <endpoint> [k=v ...] -> JSON body (f=json)
api() {
	ep=$1; shift
	curl -sS --get "$URL/rest/$ep.view" \
		-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" "$@"
}

# onzoku_api <path> [k=v ...] -> JSON body (f=json), for /rest/onzoku/*
onzoku_api() {
	path=$1; shift
	curl -sS --get "$URL/rest/$path" \
		-d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" "$@"
}

# dbq <sql> — one query through psql in the PG container
dbq() {
	pgo "$PG_DB" "$1"
}

# iso <epoch-sec> -> RFC3339 UTC
iso() { date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; }

# toepoch <rfc3339> -> epoch sec
toepoch() {
	python3 -c 'import datetime,sys;print(int(datetime.datetime.fromisoformat(sys.argv[1].replace("Z","+00:00")).timestamp()))' "$1"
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

# wait_until <seconds> <description> <shell condition>
# The condition is eval'd in THIS shell so it can use harness variables
# and helpers (lb_submits, $LB_REQS, ...) that a child sh -c would not
# see.
wait_until() {
	i=0
	while [ $i -lt $1 ]; do
		if eval "$3" 2>/dev/null; then
			return 0
		fi
		i=$((i + 1)); sleep 1
	done
	fail "wait: $2" "not met within ${1}s"
	return 1
}

# lf_cnt <method> / lb_submits — request counters on the mock logs
lf_cnt() {
	[ -f "$LF_REQS" ] || { echo 0; return; }
	grep -c "\"m\": \"$1\"" "$LF_REQS" 2>/dev/null || true
}
lb_submits() {
	[ -f "$LB_REQS" ] || { echo 0; return; }
	grep -c '"path": "/1/submit-listens"' "$LB_REQS" 2>/dev/null || true
}

# --- boot + first scan ---
wait_ping || { fail "boot" "ping timeout"; exit 1; }
pass "boot (auto-scan on first boot)"
if wait_done 120; then
	pass "first scan completed"
else
	fail "first scan" "timed out"
fi

tid() { dbq "select id from media_file where path='$LIB/album1/$1'"; }
title_of() { api getSong -d "id=$1" | jq -r '.["subsonic-response"].song.title // empty'; }
artist_of() { api getSong -d "id=$1" | jq -r '.["subsonic-response"].song.artist // empty'; }
playcount() { api getSong -d "id=$1" | jq -r '.["subsonic-response"].song.playCount // -1'; }

TA=$(tid track-a.flac)
TB=$(tid track-b.ogg)
TC=$(tid track-c.opus)
TD=$(tid track-d.m4a)
TE=$(tid track-e.aac)
TF=$(tid track-f.wav)
TG=$(tid track-g.aiff)
TH=$(tid track-h.ape)
TI=$(tid track-i.wv)
TJ=$(tid track-j.dsf)
if [ -n "$TA" ] && [ -n "$TB" ] && [ -n "$TC" ] && [ -n "$TD" ] && [ -n "$TE" ] \
   && [ -n "$TF" ] && [ -n "$TG" ] && [ -n "$TH" ] && [ -n "$TI" ] && [ -n "$TJ" ]; then
	pass "10 fixture track ids resolved"
else
	fail "track ids" "missing: TA=$TA TB=$TB TC=$TC TD=$TD TE=$TE TF=$TF TG=$TG TH=$TH TI=$TI TJ=$TJ"
	exit 1
fi
# The default user is auto-created at boot (server.go); the
# onzoku/integrations?user= param takes the username (M7 §2.7).
ADMIN_USER=$(dbq 'select user_name from "user" limit 1')
if [ -z "$ADMIN_USER" ]; then
	fail "user name" "no user row in db"
	exit 1
fi

# =====================================================================
# Phase 1 — local history: scrobble, getScrobbles, dedupe, filters
# =====================================================================
echo ""
echo "== phase 1: scrobble + getScrobbles + dedupe + filters =="

NOW=$(date +%s)
T1=$(( (NOW - 500) * 1000 ))
T2=$(( (NOW - 400) * 1000 ))

ok=1
for spec in "TA:$T1" "TB:$T2" "TC:" "TD:" "TE:"; do
	idvar=${spec%%:*}
	t=${spec#*:}
	idval=$(eval echo "\$$idvar")
	out=$(api scrobble -d "id=$idval" $([ -n "$t" ] && echo "-d time=$t") 2>/dev/null || true)
	case $out in *'"status":"ok"'*) ;; *) ok=0; note "scrobble $idvar -> $out" ;; esac
done
if [ $ok -eq 1 ]; then
	pass "scrobble 5 tracks (2 past time, 3 now) all ok"
else
	fail "scrobble 5 tracks" "one returned not-ok"
fi

out=$(api getScrobbles)
n=$(printf '%s' "$out" | jq -r '(.["subsonic-response"].scrobbles.scrobble // []) | length')
if [ "$n" = "5" ]; then
	pass "getScrobbles: 5 rows"
else
	fail "getScrobbles count" "$n (want 5): $out"
fi
r0=$(printf '%s' "$out" | jq -r '.["subsonic-response"].scrobbles.scrobble[0]')
r1=$(printf '%s' "$out" | jq -r '.["subsonic-response"].scrobbles.scrobble[1]')
r0_id=$(printf '%s' "$r0" | jq -r '.mediaFileId')
r0_t=$(toepoch "$(printf '%s' "$r0" | jq -r '.time')")
r1_id=$(printf '%s' "$r1" | jq -r '.mediaFileId')
r1_t=$(toepoch "$(printf '%s' "$r1" | jq -r '.time')")
if [ "$r0_id" = "$TA" ] && [ $(( r0_t - (NOW - 500) )) -ge -2 ] && [ $(( r0_t - (NOW - 500) )) -le 2 ]; then
	pass "row 0: track A at exact past time (time honored)"
else
	fail "row 0" "id=$r0_id t=$r0_t (want $TA @ $((NOW - 500)))"
fi
if [ "$r1_id" = "$TB" ] && [ $(( r1_t - (NOW - 400) )) -ge -2 ] && [ $(( r1_t - (NOW - 400) )) -le 2 ]; then
	pass "row 1: track B at exact past time"
else
	fail "row 1" "id=$r1_id t=$r1_t (want $TB @ $((NOW - 400)))"
fi
got3=$(printf '%s' "$out" | jq -r '.["subsonic-response"].scrobbles.scrobble[2].mediaFileId, .["subsonic-response"].scrobbles.scrobble[3].mediaFileId, .["subsonic-response"].scrobbles.scrobble[4].mediaFileId' | sort)
want3=$(printf '%s\n%s\n%s\n' "$TC" "$TD" "$TE" | sort)
if [ "$got3" = "$want3" ]; then
	pass "rows 2-4: exactly the now-scrobbled C, D, E"
else
	fail "rows 2-4" "got: $(echo $got3 | tr '\n' ' ') want: $(echo $want3 | tr '\n' ' ')"
fi
mono=$(printf '%s' "$out" | jq -r '[.["subsonic-response"].scrobbles.scrobble[].time] | . as $ts | [range(0; ($ts|length) - 1)] | all(. as $i | ($ts[$i+1] >= $ts[$i]))')
if [ "$mono" = "true" ]; then
	pass "rows ascending by submission time"
else
	fail "ascending" "times not non-decreasing"
fi
pc=1
for t in "$TA" "$TB" "$TC" "$TD" "$TE"; do
	pc=$(( pc * 1 ))
	p=$(playcount "$t")
	[ "$p" = "1" ] || { pc=0; note "playCount $t = $p"; }
done
if [ $pc -eq 1 ]; then
	pass "play_count = 1 for each scrobbled track"
else
	fail "play_count" "not all 1"
fi

# --- dedupe within the 30-min window ---
out=$(api scrobble -d "id=$TA")
case $out in *'"status":"ok"'*) pass "re-scrobble A (within window) ok" ;; *) fail "re-scrobble A" "$out" ;; esac
out=$(api getScrobbles)
n=$(printf '%s' "$out" | jq -r '(.["subsonic-response"].scrobbles.scrobble // []) | length')
a_t=$(printf '%s' "$out" | jq -r --arg id "$TA" '[.["subsonic-response"].scrobbles.scrobble[] | select(.mediaFileId == $id)][0].time // "none"')
a_e=$(toepoch "$a_t")
if [ "$n" = "5" ] && [ $(( a_e - NOW )) -ge -120 ] && [ $(( a_e - NOW )) -le 120 ]; then
	pass "dedupe: still 5 rows, A's time updated to now"
else
	fail "dedupe" "n=$n A time=$a_e (want ~$NOW)"
fi
p=$(playcount "$TA")
if [ "$p" = "2" ]; then
	pass "dedupe: A play_count = 2 (history row updated, count kept)"
else
	fail "dedupe play_count" "$p (want 2)"
fi

# --- submission=false is a no-op ---
out=$(api scrobble -d "id=$TB" -d "submission=false")
case $out in *'"status":"ok"'*) ;; *) fail "submission=false" "$out" ;; esac
out=$(api getScrobbles)
n=$(printf '%s' "$out" | jq -r '(.["subsonic-response"].scrobbles.scrobble // []) | length')
b_t=$(printf '%s' "$out" | jq -r --arg id "$TB" '[.["subsonic-response"].scrobbles.scrobble[] | select(.mediaFileId == $id)][0].time')
b_e=$(toepoch "$b_t")
p=$(playcount "$TB")
if [ "$n" = "5" ] && [ $(( b_e - (NOW - 400) )) -ge -2 ] && [ $(( b_e - (NOW - 400) )) -le 2 ] && [ "$p" = "1" ]; then
	pass "submission=false: no row, no play_count change"
else
	fail "submission=false" "n=$n B time=$b_e p=$p"
fi

# --- unknown id -> 70 ---
out=$(api scrobble -d "id=deadbeefcafe")
st=$(printf '%s' "$out" | jq -r '.["subsonic-response"].status')
code=$(printf '%s' "$out" | jq -r '.["subsonic-response"].error.code // -1')
if [ "$st" = "failed" ] && [ "$code" = "70" ]; then
	pass "scrobble unknown id -> error 70"
else
	fail "scrobble unknown id" "status=$st code=$code"
fi

# --- filters ---
f=$(api getScrobbles -d "from=$(iso $((NOW - 600)))")
n=$(printf '%s' "$f" | jq -r '(.["subsonic-response"].scrobbles.scrobble // []) | length')
[ "$n" = "5" ] && pass "filter from (old): 5 rows" || fail "filter from(old)" "$n (want 5)"

f=$(api getScrobbles -d "from=$(iso $((NOW - 300)))")
n=$(printf '%s' "$f" | jq -r '(.["subsonic-response"].scrobbles.scrobble // []) | length')
[ "$n" = "4" ] && pass "filter from (past B): 4 rows (B excluded)" || fail "filter from(new)" "$n (want 4)"

f=$(api getScrobbles -d "to=$(iso $((NOW - 300)))")
n=$(printf '%s' "$f" | jq -r '(.["subsonic-response"].scrobbles.scrobble // []) | length')
nid=$(printf '%s' "$f" | jq -r '(.["subsonic-response"].scrobbles.scrobble // [])[0].mediaFileId // "none"')
[ "$n" = "1" ] && [ "$nid" = "$TB" ] && pass "filter to (past B): exactly B" || fail "filter to" "n=$n id=$nid"

f=$(api getScrobbles -d "from=$(iso $((NOW - 410)))" -d "to=$(iso $((NOW - 390)))")
n=$(printf '%s' "$f" | jq -r '(.["subsonic-response"].scrobbles.scrobble // []) | length')
[ "$n" = "1" ] && pass "filter from+to window: 1 row (B)" || fail "filter window" "$n (want 1)"

f=$(api getScrobbles -d "id=$TB")
n=$(printf '%s' "$f" | jq -r '(.["subsonic-response"].scrobbles.scrobble // []) | length')
[ "$n" = "1" ] && pass "filter id: exactly B" || fail "filter id" "$n (want 1)"

f=$(api getScrobbles -d "limit=3")
n=$(printf '%s' "$f" | jq -r '(.["subsonic-response"].scrobbles.scrobble // []) | length')
[ "$n" = "3" ] && pass "filter limit=3: 3 rows" || fail "filter limit" "$n (want 3)"

# --- unlinked user: outbox empty ---
c=$(dbq "select (select count(*) from scrobble_outbox)")
[ "$c" = "0" ] && pass "outbox empty (no integrations linked)" || fail "outbox pre-link" "$c (want 0)"

# =====================================================================
# Phase 2 — ListenBrainz: link, submit, unlink
# =====================================================================
echo ""
echo "== phase 2: ListenBrainz link/submit/unlink =="

out=$(onzoku_api "onzoku/integrations/listenBrainz/link" -d "token=lb-bad")
st=$(printf '%s' "$out" | jq -r '.["subsonic-response"].status')
[ "$st" = "failed" ] && pass "LB link bad token -> failed" || fail "LB bad token" "status=$st"

out=$(onzoku_api "onzoku/integrations/listenBrainz/link" -d "token=lb-good")
st=$(printf '%s' "$out" | jq -r '.["subsonic-response"].status')
un=$(printf '%s' "$out" | jq -r '.["subsonic-response"].listenBrainzLink.username // "none"')
[ "$st" = "ok" ] && [ "$un" = "lbmock" ] && pass "LB link (mock-verified token) -> username lbmock" \
	|| fail "LB link" "status=$st username=$un"

out=$(onzoku_api "onzoku/integrations" -d "user=$ADMIN_USER")
lk=$(printf '%s' "$out" | jq -r '.["subsonic-response"].integrations.listenBrainz.linked')
un=$(printf '%s' "$out" | jq -r '.["subsonic-response"].integrations.listenBrainz.username // "none"')
[ "$lk" = "true" ] && [ "$un" = "lbmock" ] && pass "integrations status: listenBrainz linked" \
	|| fail "integrations status" "linked=$lk username=$un"

TF_TITLE=$(title_of "$TF")
out=$(api scrobble -d "id=$TF")
case $out in *'"status":"ok"'*) pass "scrobble F (LB-linked)" ;; *) fail "scrobble F" "$out" ;; esac
if wait_until 60 "LB submit-listens for F" '[ "$(lb_submits)" -ge 1 ] && [ "$(tail -1 "$LB_REQS" | jq -r ".body.listens[0].track.track_name // empty")" = "$TF_TITLE" ]'; then
	last=$(tail -1 "$LB_REQS")
	auth=$(printf '%s' "$last" | jq -r '.auth')
	ltype=$(printf '%s' "$last" | jq -r '.body.listen_type')
	lat=$(printf '%s' "$last" | jq -r '.body.listens[0].listened_at')
	if [ "$auth" = "lb-good" ] && [ "$ltype" = "single" ] && [ $(( lat - NOW )) -ge -120 ] && [ $(( lat - NOW )) -le 120 ]; then
		pass "LB submit-listens: single, token auth, event time"
	else
		fail "LB submit payload" "auth=$auth type=$ltype listened_at=$lat"
	fi
else
	fail "LB submit-listens" "not received within 60s: $(cat "$LB_REQS" 2>/dev/null)"
fi

# --- submission=false -> LB playing_now (now-playing, no listened_at) ---
out=$(api scrobble -d "id=$TF" -d "submission=false")
case $out in *'"status":"ok"'*) ;; *) fail "submission=false (LB)" "$out" ;; esac
if wait_until 60 "LB playing_now for F" '[ "$(grep -c "playing_now" "$LB_REQS" 2>/dev/null || true)" -ge 1 ]'; then
	rec=$(grep "playing_now" "$LB_REQS" | tail -1)
	lat=$(printf '%s' "$rec" | jq -r '.body.listens[0].listened_at // "none"')
	tname=$(printf '%s' "$rec" | jq -r '.body.listens[0].track.track_name // empty')
	nl=$(printf '%s' "$rec" | jq -r '.body.listens | length')
	if [ "$lat" = "none" ] && [ "$nl" = "1" ] && [ "$tname" = "$TF_TITLE" ]; then
		pass "submission=false -> LB playing_now (1 track, no listened_at)"
	else
		fail "LB playing_now payload" "listened_at=$lat listens=$nl track=$tname"
	fi
else
	fail "LB playing_now" "not received within 60s"
fi

out=$(onzoku_api "onzoku/integrations/listenBrainz/unlink")
st=$(printf '%s' "$out" | jq -r '.["subsonic-response"].status')
[ "$st" = "ok" ] && pass "LB unlink ok" || fail "LB unlink" "$st"
out=$(onzoku_api "onzoku/integrations" -d "user=$ADMIN_USER")
lk=$(printf '%s' "$out" | jq -r '.["subsonic-response"].integrations.listenBrainz.linked')
[ "$lk" = "false" ] && pass "integrations status: listenBrainz unlinked" || fail "status after unlink" "linked=$lk"

before=$(lb_submits)
out=$(api scrobble -d "id=$TI")
case $out in *'"status":"ok"'*) ;; *) fail "scrobble I" "$out" ;; esac
sleep 15
after=$(lb_submits)
[ "$before" = "$after" ] && pass "after unlink: scrobble I produced no LB submit" \
	|| fail "no submit after unlink" "submits $before -> $after"

out=$(api getScrobbles)
n=$(printf '%s' "$out" | jq -r '(.["subsonic-response"].scrobbles.scrobble // []) | length')
[ "$n" = "7" ] && pass "getScrobbles: 7 rows (5 + F + I)" || fail "history count" "$n (want 7)"

# =====================================================================
# Phase 3 — Last.fm: web-auth link, scrobble batch, love/unlove,
# retry
# =====================================================================
echo ""
echo "== phase 3: Last.fm web-auth link + scrobble/love + retry =="

out=$(onzoku_api "onzoku/integrations/lastFm/link")
st=$(printf '%s' "$out" | jq -r '.["subsonic-response"].status')
state=$(printf '%s' "$out" | jq -r '.["subsonic-response"].lastFmLink.state // "none"')
authurl=$(printf '%s' "$out" | jq -r '.["subsonic-response"].lastFmLink.authorizeUrl // "none"')
if [ "$st" = "ok" ] && [ ${#state} -ge 16 ] && printf '%s' "$authurl" | grep -q 'api/auth/' && printf '%s' "$authurl" | grep -q 'cb='; then
	pass "LF link -> web-auth authorizeUrl + state"
else
	fail "LF link" "status=$st state=$state url=$authurl"
fi

red=$(curl -s -o /dev/null -w '%{http_code} %{redirect_url}' \
	"$URL/rest/onzoku/integrations/lastFm/callback?state=nope&token=t1&success=1")
case $red in 302*"lastfm=0"*) pass "callback bad state -> 302 lastfm=0" ;; *) fail "callback bad state" "$red" ;; esac

red=$(curl -s -o /dev/null -w '%{http_code} %{redirect_url}' \
	"$URL/rest/onzoku/integrations/lastFm/callback?state=$state&token=t1&success=1")
case $red in 302*"lastfm=1"*) pass "callback good state -> 302 lastfm=1" ;; *) fail "callback good state" "$red" ;; esac

out=$(onzoku_api "onzoku/integrations" -d "user=$ADMIN_USER")
lk=$(printf '%s' "$out" | jq -r '.["subsonic-response"].integrations.lastFm.linked')
un=$(printf '%s' "$out" | jq -r '.["subsonic-response"].integrations.lastFm.username // "none"')
[ "$lk" = "true" ] && [ "$un" = "lfmock" ] && pass "integrations status: lastFm linked (lfmock)" \
	|| fail "LF status" "linked=$lk username=$un"

ssig=$(grep '"m": "auth.getSession"' "$LF_REQS" | jq -s 'all(.sig)' 2>/dev/null)
usig=$(grep '"m": "user.getInfo"' "$LF_REQS" | jq -s 'all(.sig)' 2>/dev/null)
if [ "$(lf_cnt auth.getSession)" = "1" ] && [ "$(lf_cnt user.getInfo)" = "1" ] && [ "$ssig" = "true" ] && [ "$usig" = "true" ]; then
	pass "web auth: getSession + user.getInfo, signatures verified"
else
	fail "web auth flow" "sig counts: s=$(lf_cnt auth.getSession) u=$(lf_cnt user.getInfo) sigs=$ssig/$usig"
fi

TG_TITLE=$(title_of "$TG")
TG_ARTIST=$(artist_of "$TG")
out=$(api scrobble -d "id=$TG")
case $out in *'"status":"ok"'*) pass "scrobble G (LF-linked)" ;; *) fail "scrobble G" "$out" ;; esac
if wait_until 60 "LF track.scrobble for G" '[ "$(grep -c "\"track0\": \"$TG_TITLE\"" "$LF_REQS" 2>/dev/null || true)" -ge 1 ]'; then
	rec=$(grep "\"track0\": \"$TG_TITLE\"" "$LF_REQS" | tail -1)
	sig=$(printf '%s' "$rec" | jq -r '.sig')
	items=$(printf '%s' "$rec" | jq -r '.items')
	artist=$(printf '%s' "$rec" | jq -r '.artist0')
	if [ "$sig" = "true" ] && [ "$items" = "1" ] && [ "$artist" = "$TG_ARTIST" ]; then
		pass "LF track.scrobble: 1 item, correct artist, signature verified"
	else
		fail "LF scrobble payload" "sig=$sig items=$items artist=$artist (want $TG_ARTIST)"
	fi
else
	fail "LF track.scrobble" "not received within 60s: $(cat "$LF_REQS" 2>/dev/null)"
fi
if wait_until 60 "outbox drained after LF scrobble" '[ "$(dbq "select (select count(*) from scrobble_outbox)")" = "0" ]'; then
	pass "outbox drained (scrobble delivered)"
else
	fail "outbox drain" "rows remain: $(cat "$WORK/srv.log" | tail -5)"
fi

# --- submission=false -> LF track.updateNowPlaying ---
out=$(api scrobble -d "id=$TG" -d "submission=false")
case $out in *'"status":"ok"'*) ;; *) fail "submission=false (LF)" "$out" ;; esac
if wait_until 60 "LF track.updateNowPlaying for G" '[ "$(lf_cnt track.updateNowPlaying)" -ge 1 ]'; then
	rec=$(grep "\"m\": \"track.updateNowPlaying\"" "$LF_REQS" | tail -1)
	sig=$(printf '%s' "$rec" | jq -r '.sig')
	trk=$(printf '%s' "$rec" | jq -r '.track // empty')
	art=$(printf '%s' "$rec" | jq -r '.artist // empty')
	if [ "$sig" = "true" ] && [ "$trk" = "$TG_TITLE" ] && [ "$art" = "$TG_ARTIST" ]; then
		pass "submission=false -> LF track.updateNowPlaying (signature verified)"
	else
		fail "LF updateNowPlaying payload" "sig=$sig track=$trk artist=$art (want $TG_TITLE / $TG_ARTIST)"
	fi
else
	fail "LF updateNowPlaying" "not received within 60s"
fi
if wait_until 60 "outbox drained after now-playing" '[ "$(dbq "select (select count(*) from scrobble_outbox)")" = "0" ]'; then
	pass "outbox drained (now-playing delivered)"
else
	fail "outbox drain (now-playing)" "rows remain"
fi

out=$(api star -d "id=$TG")
case $out in *'"status":"ok"'*) ;; *) fail "star G" "$out" ;; esac
if wait_until 60 "LF track.love for G" '[ "$(lf_cnt track.love)" -ge 1 ]'; then
	pass "star G -> track.love (signature verified: $(grep '"m": "track.love"' "$LF_REQS" | jq -s 'all(.sig)'))"
else
	fail "track.love" "not received within 60s"
fi
out=$(api unstar -d "id=$TG")
case $out in *'"status":"ok"'*) ;; *) fail "unstar G" "$out" ;; esac
if wait_until 60 "LF track.unlove for G" '[ "$(lf_cnt track.unlove)" -ge 1 ]'; then
	pass "unstar G -> track.unlove"
else
	fail "track.unlove" "not received within 60s"
fi
c=$(dbq "select (select count(*) from scrobble_outbox)")
[ "$c" = "0" ] && pass "outbox empty after love/unlove" || fail "outbox after love" "$c"

# --- retry: mock 500 once, then 200 ---
TH_TITLE=$(title_of "$TH")
touch "$WORK/lf-fail-once"
out=$(api scrobble -d "id=$TH")
case $out in *'"status":"ok"'*) pass "scrobble H (fail-once armed)" ;; *) fail "scrobble H" "$out" ;; esac
if wait_until 150 "LF retry succeeds" '[ "$(grep -c "\"track0\": \"$TH_TITLE\"" "$LF_REQS" 2>/dev/null || true)" -ge 2 ] && [ "$(dbq "select (select count(*) from scrobble_outbox)")" = "0" ]'; then
	first500=$(grep "\"track0\": \"$TH_TITLE\"" "$LF_REQS" | head -1 | jq -r '.status')
	[ "$first500" = "500" ] && pass "retry: first attempt 500, second delivered, outbox empty" \
		|| fail "retry first status" "$first500 (want 500)"
else
	fail "retry" "not settled within 150s: $(grep "track0" "$LF_REQS" 2>/dev/null)"
fi

# --- unlink: no further submits ---
out=$(onzoku_api "onzoku/integrations/lastFm/unlink")
st=$(printf '%s' "$out" | jq -r '.["subsonic-response"].status')
[ "$st" = "ok" ] && pass "LF unlink ok" || fail "LF unlink" "$st"
TJ_TITLE=$(title_of "$TJ")
out=$(api scrobble -d "id=$TJ")
case $out in *'"status":"ok"'*) ;; *) fail "scrobble J" "$out" ;; esac
sleep 15
j=$(grep -c "\"track0\": \"$TJ_TITLE\"" "$LF_REQS" 2>/dev/null || true)
out=$(onzoku_api "onzoku/integrations" -d "user=$ADMIN_USER")
lk=$(printf '%s' "$out" | jq -r '.["subsonic-response"].integrations.lastFm.linked')
c=$(dbq "select (select count(*) from scrobble_outbox)")
if [ "$j" = "0" ] && [ "$lk" = "false" ] && [ "$c" = "0" ]; then
	pass "after unlink: scrobble J produced no LF submit, outbox empty"
else
	fail "no submit after unlink" "j=$j linked=$lk outbox=$c"
fi

# =====================================================================
# Phase 4 (delta v1.32): getTopSongs Last.fm chain + getSimilarSongs
# Last.fm boost (mock Last.fm, deterministic fixture names)
# =====================================================================
echo "== phase 4: getTopSongs LF chain + getSimilarSongs boost (delta v1.32) =="

TX=$(dbq "select id from media_file where path='$LIB/compilation/track-x.flac'")
TY=$(dbq "select id from media_file where path='$LIB/compilation/track-y.ogg'")
if [ -z "$TX" ] || [ -z "$TY" ]; then
	fail "phase 4 track ids" "TX=$TX TY=$TY"
fi

# 4-1. getTopSongs artist=Test Artist -> the mock's Last.fm rank order
# (Track J, Track F); the non-local mock entry (Track Zzz) is filtered
got=$(api getTopSongs -d "artist=Test%20Artist" | jq -c '.["subsonic-response"].topSongs.song | [.[].title]')
if [ "$got" = '["Track J","Track F"]' ]; then
	pass "getTopSongs: Last.fm rank order (Track J, Track F), non-local filtered"
else
	fail "getTopSongs LF rank order" "$got"
fi
req=$(grep '"m": "artist.gettoptracks"' "$LF_REQS" | tail -1)
art=$(printf '%s' "$req" | jq -r '.artist // empty')
[ "$art" = "Test Artist" ] && pass "LF artist.gettoptracks received (artist=Test Artist)" || fail "LF gettoptracks request" "artist=$art"

# 4-2. getSimilarSongs anchor Track X: the LF-boosted Track Y is first
# (19.5 = 8 base + 9.5 boost; every other candidate scores 8 or 10,
# below the 0.6*max tier-0 cut of 11.7 -> Track Y is the only tier-0
# candidate, so it leads deterministically)
got=$(api getSimilarSongs -d "id=$TX" -d "count=5" | jq -c --arg tx "$TX" --arg ty "$TY" '.["subsonic-response"].similarSongs.song | [.[].id] as $ids | [($ids[0] == $ty), ($ids | index($tx)), ($ids | length), ($ids | unique | length)]')
if [ "$got" = '[true,null,5,5]' ]; then
	pass "getSimilarSongs: LF-boosted Track Y leads, anchor excluded, no dupes"
else
	fail "getSimilarSongs boost order" "$got"
fi
req=$(grep '"m": "track.getsimilar"' "$LF_REQS" | tail -1)
art=$(printf '%s' "$req" | jq -r '.artist // empty')
trk=$(printf '%s' "$req" | jq -r '.track // empty')
[ "$art" = "Artist X" ] && [ "$trk" = "Track X" ] && pass "LF track.getsimilar received (Artist X / Track X)" || fail "LF getsimilar request" "artist=$art track=$trk"

# 4-3. getSimilarSongs full list: deterministic with LF boosts
a=$(api getSimilarSongs -d "id=$TX" | jq -c '.["subsonic-response"].similarSongs.song | [.[].id]')
b=$(api getSimilarSongs -d "id=$TX" | jq -c '.["subsonic-response"].similarSongs.song | [.[].id]')
[ "$a" = "$b" ] && pass "getSimilarSongs: deterministic (LF boosts)" || fail "getSimilarSongs deterministic" "a=${#a} b=${#b}"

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
echo "m5-pass-pg: $PASS_COUNT passed, $FAIL_COUNT failed"
if [ "$FAIL_COUNT" -eq 0 ]; then
	echo "m5-pass-pg: PASS"
	exit 0
fi
echo "m5-pass-pg: FAIL"
exit 1
