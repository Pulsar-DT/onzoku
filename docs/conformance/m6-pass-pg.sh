#!/bin/sh
# Onzoku M6 library-features conformance harness — the self-test proof for
# docs/milestones/m6-library-features.md §4 (Postgres leg; the SQLite
# leg is m6-pass.sh). Same phases and the same exact assertions as
# m6-pass.sh, but the server runs on ONZOKU_DB=postgres and dbq() goes
# through psql. One command:
#
#   sh docs/conformance/m6-pass-pg.sh
#
# Phases:
#   1. multi-user: admin creates user bob -> bob sees both libraries;
#      updateUser restricts bob to lib1 -> bob's getMusicDirectory /
#      getSong / stream / search2 reflect only that subset, admin
#      unaffected; stats isolation: bob's scrobble + star invisible to
#      admin, visible to bob.
#   2. shares: create share (2 tracks) -> getShares url + entries;
#      logged-out getShare + shareStream (bytes match the file);
#      wrong password -> 10; expired -> 70 (still listed); password
#      set / cleared via updateShare; deleteShare -> 70; visit_count
#      increments once per 60 s.
#   3. radio: CRUD happy path; empty name/streamUrl -> 10; unknown
#      update/delete -> 70; stream.view?id=<station> proxies the mock
#      HTTP audio server (bytes + content-type).
#   4. uploads (v1.28 per-user targets): upload into the ROOT of a
#      shared library -> per-user subfolder <lib>/Uploads/<user>/;
#      upload without sid -> caller's private "<user>'s uploads"
#      library (data/users/<user>, invisible to other users);
#      collision -> "name (1).ext"; bad extension -> 10 + no file;
#      over-cap -> 10 + no file (1 MB cap via ONZOKU_UPLOAD_MAX_MB);
#      file browseable, searchable, streamable; tags parsed.
#      v1.29 archives: zip unpacked in place (structure preserved),
#      audio ingested per file (upload.upload[]), non-audio skipped
#      and reported (upload.skipped[]), archive removed only on full
#      success; zip-slip ../ entry -> 10 + no escape + archive kept.
#      v1.31 global visibility: an upload library is private by
#      default (getMusicFolders/getSong/stream all 70 for others);
#      the OWNER flips it with onzoku/uploadLibrary action=share -> it
#      behaves like a normal library for every user (folders,
#      getSong, stream); action=unshare reverts to owner-only (owner
#      keeps access, other users' cached tracks go 70 immediately);
#      the same share/unshare exist admin-side on onzoku/library;
#      status reports the real accessCount/userCount; share before
#      ever uploading -> 70.
#   5. podcasts: mock RSS + enclosure servers -> create channel ->
#      episodes visible (getPodcasts includeEpisodes); download ->
#      file on disk, status=completed, streams; refresh picks up a 3rd
#      episode; duplicate feed URL -> 10; dead feed URL -> channel
#      status=error + message; Podcasts library granted to all users.
#
# The mock feed/enclosure/radio server is a local python3 HTTP server
# (same pattern as the M2 CAA / M5 integration mocks).
#
# Dependencies: go (builds with -tags sqlite_fts5), curl, jq, python3
# (sqlite3 module), coreutils.
#
# Environment:
#   M6_PORT      server port               (default 4330)
#   M6_MOCK_PORT mock feed/radio port      (default 4331)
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

PORT="${M6P_PORT:-4340}"
MOCK_PORT="${M6P_MOCK_PORT:-4341}"
URL="http://localhost:$PORT"
MOCK_BASE="http://127.0.0.1:$MOCK_PORT"
MKEY="0123456789abcdef0123456789abcdef"
V="1.16.1"
C="onzoku-m6-pg"
U="admin"
P="password"

PG_CONTAINER="${M6P_PG_CONTAINER:-onzoku-pg}"
PG_USER="${M6P_PG_USER:-onzoku}"
PG_HOSTPORT="${M6P_PG_HOSTPORT:-127.0.0.1:5432}"
PG_DB="${M6P_PG_DB:-onzoku_m6}"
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
		echo "m6-pass-pg: missing dependency: $tool" >&2
		exit 1
	fi
done
if ! docker ps --format '{{.Names}}' 2>/dev/null | grep -qx "$PG_CONTAINER"; then
	echo "m6-pass-pg: PG container '$PG_CONTAINER' not running (docker compose up -d?)" >&2
	exit 1
fi
[ -d "$FIX" ] || { echo "m6-pass-pg: fixtures missing at $FIX (run test/data/fixtures/generate.sh)" >&2; exit 1; }

# --- scratch space ---
WORK=$(mktemp -d /tmp/opencode/onzoku-m6-pass-pg.XXXXXX)
DATA1="$WORK/data1"
LIB1="$WORK/lib1"
LIB2="$WORK/lib2"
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
		echo "m6-pass-pg: failed to create database $PG_DB" >&2
		exit 1
	fi
}

echo "building onzoku..."
(cd "$REPO" && go build -tags sqlite_fts5 -o "$WORK/onzoku" ./cmd/main) || {
	echo "m6-pass-pg: build failed" >&2
	exit 1
}

# --- preflight: ports free ---
for pr in "$PORT" "$MOCK_PORT"; do
	if curl -s --max-time 1 "http://localhost:$pr/" >/dev/null 2>&1; then
		echo "m6-pass-pg: port $pr already serving; set M6P_PORT / M6P_MOCK_PORT" >&2
		exit 1
	fi
done

# =====================================================================
# Mock podcast feed + enclosures + radio stream server. The feed body
# is read from $WORK/feed.xml on every request so the harness can
# rewrite it (refresh test); enclosures and the radio stream are fixed
# bytes ($WORK/enc.bin, written by the harness for byte comparison).
# =====================================================================
python3 -c 'open("'"$WORK"'/enc.bin", "wb").write(b"MOCKENC0" * 112)'
cat > "$WORK/mock.py" <<'PY'
import http.server, os, sys

port = int(sys.argv[1])
work = sys.argv[2]

def read_enc():
    with open(os.path.join(work, "enc.bin"), "rb") as f:
        return f.read()

class H(http.server.BaseHTTPRequestHandler):
    def _send(self, code, data, ct):
        self.send_response(code)
        self.send_header("Content-Type", ct)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def do_GET(self):
        p = self.path
        if p == "/feed.xml":
            with open(os.path.join(work, "feed.xml"), "rb") as f:
                self._send(200, f.read(), "application/rss+xml")
        elif p in ("/enc1.mp3", "/enc2.mp3", "/enc3.mp3", "/radio.mp3"):
            self._send(200, read_enc(), "audio/mpeg")
        else:
            self._send(404, b"not found", "text/plain")

    def log_message(self, *a):
        pass

http.server.HTTPServer(("127.0.0.1", port), H).serve_forever()
PY

# Initial feed: channel + 2 episodes, real itunes namespace.
write_feed() { # $1 = number of episodes (2 or 3)
	cat > "$WORK/feed.xml" <<XML
<?xml version="1.0" encoding="UTF-8"?>
<rss version="2.0" xmlns:itunes="http://www.itunes.com/dtds/podcast-1.0.dtd">
  <channel>
    <title>Mock Pod</title>
    <itunes:title>Mock Pod Itunes</itunes:title>
    <itunes:author>Mock Author</itunes:author>
    <itunes:image href="$MOCK_BASE/enc1.mp3"/>
    <description>mock feed</description>
    <item>
      <title>Ep Two</title>
      <pubDate>Tue, 03 Jun 2025 10:00:00 +0000</pubDate>
      <description>second</description>
      <itunes:duration>01:02</itunes:duration>
      <enclosure url="$MOCK_BASE/enc2.mp3" length="896" type="audio/mpeg"/>
    </item>
    <item>
      <title>Ep One</title>
      <pubDate>Mon, 02 Jun 2025 10:00:00 +0000</pubDate>
      <description>first</description>
      <enclosure url="$MOCK_BASE/enc1.mp3" length="896" type="audio/mpeg"/>
    </item>
XML
	if [ "$1" -ge 3 ]; then
		cat >> "$WORK/feed.xml" <<XML
    <item>
      <title>Ep Three</title>
      <pubDate>Wed, 04 Jun 2025 10:00:00 +0000</pubDate>
      <enclosure url="$MOCK_BASE/enc3.mp3" length="896" type="audio/mpeg"/>
    </item>
XML
	fi
	echo "  </channel>" >> "$WORK/feed.xml"
	echo "</rss>" >> "$WORK/feed.xml"
}
write_feed 2

python3 "$WORK/mock.py" "$MOCK_PORT" "$WORK" &
MOCK_PID=$!
i=0
while ! curl -s --max-time 1 "$MOCK_BASE/feed.xml" >/dev/null 2>&1; do
	i=$((i + 1))
	[ $i -ge 100 ] && { fail "mock" "port not listening"; exit 1; }
	sleep 0.1
done

# --- server ---
rm -rf "$LIB1" "$LIB2" "$DATA1"
mkdir -p "$LIB1" "$LIB2"
cp -a "$FIX/album1" "$FIX/album2" "$LIB1/"
cp -a "$FIX/compilation" "$LIB2/"
mkdir -p "$DATA1"
freshdb
env ONZOKU_DB=postgres ONZOKU_DB_DSN="$PG_DSN" ONZOKU_PORT="$PORT" \
	ONZOKU_MASTER_KEY="$MKEY" ONZOKU_DATA="$DATA1" \
	ONZOKU_LIBRARIES="$LIB1,$LIB2" \
	ONZOKU_PUBLIC_URL="http://localhost:$PORT" ONZOKU_UPLOAD_MAX_MB=1 \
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

# pub <path> <query> -> body of an unauthenticated public route
pub() {
	curl -sS "$URL/rest/$1?f=json&$2"
}

# up <filename> <localfile> [extra -F ...] -> multipart upload response
up() {
	fn=$1; lf=$2; extra=${3:-}
	if [ -n "$extra" ]; then
		curl -sS -X POST "$URL/rest/upload.view" \
			-F "c=$C" -F "v=$V" -F "u=$U" -F "p=$P" -F "f=json" \
			-F "file=@$lf;filename=$fn" -F "$extra"
	else
		curl -sS -X POST "$URL/rest/upload.view" \
			-F "c=$C" -F "v=$V" -F "u=$U" -F "p=$P" -F "f=json" \
			-F "file=@$lf;filename=$fn"
	fi
}

# stream <username> <password> <trackId> <outfile>
stream() {
	u=$1; p=$2; id=$3; out=$4
	# f=json so an error envelope is parseable (the success body is the
	# raw stream bytes regardless).
	curl -sS --get "$URL/rest/stream.view" \
		-d "c=$C" -d "v=$V" -d "u=$u" -d "p=$p" -d "f=json" -d "id=$id" -o "$out"
}

# dbq <sql> — one statement via psql (docker exec into the PG
# container); tab-separated output, like the SQLite leg
dbq() {
	pgo "$PG_DB" "$1"
}

# stableid <key> -> sha256 hex (mirrors scanner.StableID)
stableid() {
	python3 -c 'import hashlib,sys;print(hashlib.sha256(sys.argv[1].encode()).hexdigest())' "$1"
}

# enc <text> -> URL-encoded (curl --get does not encode spaces in -d data)
enc() {
	python3 -c 'import sys,urllib.parse;print(urllib.parse.quote(sys.argv[1], safe=""))' "$1"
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
# It is not a configured library in this harness, so drop it: it must
# not leak into the users' full-access sets (m6 spec: a new user is
# granted every existing library).
dbq "delete from library where id=1 and name='Music Library' and path='/music'"
nlibs=$(dbq "select count(*) from library")
[ "$nlibs" = "2" ] && pass "phantom /music seed row dropped" \
	|| fail "phantom /music drop" "library count=$nlibs (want 2)"

TA=$(dbq "select id from media_file where path='$LIB1/album1/track-a.flac'")
TB=$(dbq "select id from media_file where path='$LIB1/album1/track-b.ogg'")
T_LIB2=$(dbq "select id from media_file where path like '$LIB2/%' order by path limit 1")
LIB2_TITLE=$(dbq "select title from media_file where path like '$LIB2/%' order by path limit 1")
LIB2_ROOT=$(dbq "select id from folder where id='$LIB2'")
if [ -n "$TA" ] && [ -n "$TB" ] && [ -n "$T_LIB2" ] && [ -n "$LIB2_TITLE" ] && [ -n "$LIB2_ROOT" ]; then
	pass "fixture track + folder ids resolved"
else
	fail "ids" "TA=$TA TB=$TB T_LIB2=$T_LIB2 ROOT=$LIB2_ROOT"
	exit 1
fi

# =====================================================================
# Phase 1 — multi-user: create, grant-all, restrict, isolation
# =====================================================================
echo ""
echo "== phase 1: multi-user access control =="

out=$(api createUser -d "username=bob" -d "password=secret123" -d "email=bob@example.com")
case $out in *'"status":"ok"'*) pass "createUser bob ok" ;; *) fail "createUser" "$out" ;; esac

n=$(api_as bob secret123 getMusicFolders | jq -r '(.["subsonic-response"].musicFolders.musicFolder // []) | length')
[ "$n" = "2" ] && pass "bob (new user) sees both libraries" || fail "bob music folders" "$n (want 2)"

out=$(api updateUser -d "username=bob" -d "id=$LIB1_ID")
case $out in *'"status":"ok"'*) pass "updateUser bob restricted to lib1" ;; *) fail "updateUser" "$out" ;; esac

n=$(api_as bob secret123 getMusicFolders | jq -r '(.["subsonic-response"].musicFolders.musicFolder // []) | length')
[ "$n" = "1" ] && pass "bob now sees 1 library" || fail "bob after restrict" "$n (want 1)"

code=$(api_as bob secret123 getSong -d "id=$T_LIB2" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "bob getSong(lib2 track) -> 70" || fail "bob getSong lib2" "code=$code"

code=$(api_as bob secret123 getMusicDirectory -d "id=$LIB2_ROOT" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "bob getMusicDirectory(lib2 root) -> 70" || fail "bob getMusicDirectory lib2" "code=$code"

n=$(api_as bob secret123 search2 -d "q=$(enc "$LIB2_TITLE")" | jq -r '(.["subsonic-response"].searchResult2.song // []) | length')
[ "$n" = "0" ] && pass "bob search2(lib2 title) -> 0 results" || fail "bob search2 lib2" "$n (want 0)"

n=$(api search2 -d "q=$(enc "$LIB2_TITLE")" | jq -r '(.["subsonic-response"].searchResult2.song // []) | length')
[ "$n" -ge 1 ] && pass "admin search2(lib2 title) -> $n result(s) (unaffected)" || fail "admin search2 lib2" "$n (want >= 1)"

stream bob secret123 "$T_LIB2" "$WORK/b-stream.bin"
code=$(jq -r '.["subsonic-response"].error.code // -1' "$WORK/b-stream.bin")
[ "$code" = "70" ] && pass "bob stream(lib2 track) -> 70" || fail "bob stream lib2" "code=$code"

st=$(api_as bob secret123 getSong -d "id=$TA" | jq -r '.["subsonic-response"].status')
[ "$st" = "ok" ] && pass "bob getSong(lib1 track) still ok" || fail "bob getSong lib1" "$st"

n=$(api getMusicFolders | jq -r '(.["subsonic-response"].musicFolders.musicFolder // []) | length')
[ "$n" = "2" ] && pass "admin still sees 2 libraries" || fail "admin after restrict" "$n (want 2)"

# --- stats isolation ---
out=$(api_as bob secret123 scrobble -d "id=$TA")
case $out in *'"status":"ok"'*) ;; *) fail "bob scrobble" "$out" ;; esac
n=$(api_as bob secret123 getScrobbles | jq -r '(.["subsonic-response"].scrobbles.scrobble // []) | length')
[ "$n" = "1" ] && pass "bob scrobble visible to bob" || fail "bob scrobble visible" "$n (want 1)"
n=$(api getScrobbles | jq -r '(.["subsonic-response"].scrobbles.scrobble // []) | length')
[ "$n" = "0" ] && pass "bob scrobble invisible to admin" || fail "admin sees bob scrobble" "$n (want 0)"

out=$(api_as bob secret123 star -d "id=$TB")
case $out in *'"status":"ok"'*) ;; *) fail "bob star" "$out" ;; esac
inbob=$(api_as bob secret123 getStarred | jq -r --arg id "$TB" '[.["subsonic-response"].starred.song // [] | .[] | select(.id == $id)] | length')
inadm=$(api getStarred | jq -r --arg id "$TB" '[.["subsonic-response"].starred.song // [] | .[] | select(.id == $id)] | length')
[ "$inbob" = "1" ] && [ "$inadm" = "0" ] && pass "bob star: visible to bob, invisible to admin" \
	|| fail "star isolation" "bob=$inbob admin=$inadm"

# =====================================================================
# Phase 2 — shares: public endpoints, password, expiry, visits
# =====================================================================
echo ""
echo "== phase 2: shares =="

out=$(api createShare -d "id=$TA" -d "id=$TB" -d "description=m6%20test%20share")
case $out in *'"status":"ok"'*) pass "createShare (2 tracks) ok" ;; *) fail "createShare" "$out" ;; esac

SID=$(dbq "select id from share order by created_at desc, id desc limit 1")
[ -n "$SID" ] && pass "share row created ($SID)" || { fail "share row" "none"; exit 1; }

url=$(api getShares | jq -r --arg id "$SID" '.["subsonic-response"].shares.share[] | select(.id == $id) | .url')
[ "$url" = "$URL/share/$SID" ] && pass "getShares: public url = $URL/share/<id>" \
	|| fail "share url" "$url (want $URL/share/$SID)"
ent=$(api getShares | jq -r --arg id "$SID" '[.["subsonic-response"].shares.share[] | select(.id == $id) | .entry | length] | first')
[ "$ent" = "2" ] && pass "getShares: 2 entries" || fail "share entries" "$ent (want 2)"

out=$(pub "getShare.view" "shareId=$SID")
n=$(printf '%s' "$out" | jq -r '(.["subsonic-response"].share.entry // []) | length')
[ "$(printf '%s' "$out" | jq -r '.["subsonic-response"].status')" = "ok" ] && [ "$n" = "2" ] \
	&& pass "logged-out getShare: ok + 2 entries" || fail "public getShare" "$out"

pub "shareStream.view" "shareId=$SID&id=$TA" > "$WORK/share-stream.bin"
if cmp -s "$WORK/share-stream.bin" "$LIB1/album1/track-a.flac"; then
	pass "logged-out shareStream: bytes match the file"
else
	fail "public shareStream bytes" "differs from $LIB1/album1/track-a.flac"
fi

# visit_count: first visit records, the second (within 60 s) does not
v=$(dbq "select visit_count from share where id='$SID'")
[ "$v" = "1" ] && pass "visit_count = 1 after first public visit" || fail "visit count first" "$v (want 1)"
pub "getShare.view" "shareId=$SID" >/dev/null
v=$(dbq "select visit_count from share where id='$SID'")
[ "$v" = "1" ] && pass "visit_count stays 1 (60 s throttle)" || fail "visit count throttle" "$v (want 1)"

# password set / wrong / right / cleared
out=$(api updateShare -d "id=$SID" -d "password=shp4ss")
case $out in *'"status":"ok"'*) ;; *) fail "updateShare set pw" "$out" ;; esac
code=$(pub "getShare.view" "shareId=$SID" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "10" ] && pass "share with password, none given -> 10" || fail "pw none given" "code=$code"
code=$(pub "getShare.view" "shareId=$SID&pass=wrong" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "10" ] && pass "wrong password -> 10" || fail "pw wrong" "code=$code"
st=$(pub "getShare.view" "shareId=$SID&pass=shp4ss" | jq -r '.["subsonic-response"].status')
[ "$st" = "ok" ] && pass "correct password -> ok" || fail "pw correct" "$st"
hp=$(api getShares | jq -r --arg id "$SID" '.["subsonic-response"].shares.share[] | select(.id == $id) | .hasPassword')
[ "$hp" = "true" ] && pass "getShares: hasPassword=true" || fail "hasPassword" "$hp"
out=$(api updateShare -d "id=$SID" -d "password=")
case $out in *'"status":"ok"'*) ;; *) fail "updateShare clear pw" "$out" ;; esac
st=$(pub "getShare.view" "shareId=$SID" | jq -r '.["subsonic-response"].status')
[ "$st" = "ok" ] && pass "cleared password: public access restored" || fail "pw cleared" "$st"

# expiry: expired share -> 70 on get/stream, still listed
PASTMS=$(( ( $(date +%s) - 3600 ) * 1000 ))
out=$(api createShare -d "id=$TB" -d "expires=$PASTMS")
case $out in *'"status":"ok"'*) ;; *) fail "createShare expired" "$out" ;; esac
SID2=$(dbq "select id from share order by created_at desc, id desc limit 1")
n=$(api getShares | jq -r '(.["subsonic-response"].shares.share // []) | length')
[ "$n" = "2" ] && pass "expired share still listed in getShares" || fail "expired listed" "$n (want 2)"
code=$(pub "getShare.view" "shareId=$SID2" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "expired getShare -> 70" || fail "expired get" "code=$code"
code=$(pub "shareStream.view" "shareId=$SID2&id=$TB" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "expired shareStream -> 70" || fail "expired stream" "code=$code"

out=$(api deleteShare -d "id=$SID")
case $out in *'"status":"ok"'*) ;; *) fail "deleteShare" "$out" ;; esac
code=$(pub "getShare.view" "shareId=$SID" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "deleted share -> 70" || fail "deleted share" "code=$code"

# =====================================================================
# Phase 3 — internet radio: CRUD + stream proxy
# =====================================================================
echo ""
echo "== phase 3: internet radio =="

code=$(api createInternetRadioStation -d "streamUrl=$MOCK_BASE/radio.mp3" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "10" ] && pass "create with empty name -> 10" || fail "radio empty name" "code=$code"
code=$(api createInternetRadioStation -d "name=NoStream" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "10" ] && pass "create with empty streamUrl -> 10" || fail "radio empty url" "code=$code"

out=$(api createInternetRadioStation -d "name=$(enc 'Mock Radio')" -d "streamUrl=$MOCK_BASE/radio.mp3" -d "homepageUrl=http://mock.example")
case $out in *'"status":"ok"'*) ;; *) fail "create radio" "$out" ;; esac
STID=$(api getInternetRadioStations | jq -r '.["subsonic-response"].internetRadioStations.internetRadioStation[0].id')
name=$(api getInternetRadioStations | jq -r '.["subsonic-response"].internetRadioStations.internetRadioStation[0].name')
[ -n "$STID" ] && [ "$name" = "Mock Radio" ] && pass "getInternetRadioStations lists Mock Radio" \
	|| fail "radio list" "id=$STID name=$name"

curl -sS --get "$URL/rest/stream.view" -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" \
	-d "id=$STID" -D "$WORK/radio-hdr.txt" -o "$WORK/radio-stream.bin"
ct=$(tr -d '\r' < "$WORK/radio-hdr.txt" | grep -i '^content-type:' | awk '{print $2}' | tr -d ' ')
if cmp -s "$WORK/radio-stream.bin" "$WORK/enc.bin" && [ "$ct" = "audio/mpeg" ]; then
	pass "stream.view(id=station): proxy bytes + content-type audio/mpeg"
else
	fail "radio proxy" "ct=$ct bytes=$(cmp -s "$WORK/radio-stream.bin" "$WORK/enc.bin" && echo match || echo differ)"
fi

out=$(api updateInternetRadioStation -d "id=$STID" -d "name=$(enc 'Renamed Radio')" -d "streamUrl=$MOCK_BASE/radio.mp3")
case $out in *'"status":"ok"'*) pass "update radio ok" ;; *) fail "radio update" "$out" ;; esac
name=$(api getInternetRadioStations | jq -r '.["subsonic-response"].internetRadioStations.internetRadioStation[0].name')
[ "$name" = "Renamed Radio" ] && pass "radio renamed" || fail "radio rename" "$name"

code=$(api updateInternetRadioStation -d "id=unknown" -d "name=X" -d "streamUrl=$MOCK_BASE/radio.mp3" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "update unknown radio -> 70" || fail "radio update unknown" "code=$code"

out=$(api deleteInternetRadioStation -d "id=$STID")
case $out in *'"status":"ok"'*) ;; *) fail "delete radio" "$out" ;; esac
code=$(api deleteInternetRadioStation -d "id=$STID" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "delete unknown radio -> 70" || fail "radio delete unknown" "code=$code"

# =====================================================================
# Phase 4 — uploads
# =====================================================================
echo ""
echo "== phase 4: uploads =="

# musicFolders lists the caller's accessible libraries (numeric ids);
# the upload/browse APIs take the scanner's folder id, which is the
# absolute path (m6 §2.4).
MF1=$(api getMusicFolders | jq -r '.["subsonic-response"].musicFolders.musicFolder[] | select(.name == "lib1") | .id')
FOLDER1="$LIB1"
[ -n "$MF1" ] && [ "$MF1" = "$LIB1_ID" ] && pass "lib1 in musicFolders (id=$MF1)" \
	|| { fail "music folder id" "got=$MF1 want=$LIB1_ID"; exit 1; }

# v1.27 baseline: the boot scan indexed album1 (all fixture tracks).
# The upload below is a byte copy of track-a.flac -> same album.
BASE_ALB=$(api getSong -d "id=$TA" | jq -r '.["subsonic-response"].song.albumId // empty')
BASE_SC=$(api getAlbum -d "id=$BASE_ALB" | jq -r '.["subsonic-response"].album.songCount // -1')

# v1.28: a sid upload into the ROOT of a shared library lands in the
# per-user subfolder <lib>/Uploads/<user>/ (uploaders into one shared
# library never collide), never at the root.
UPSUB="$LIB1/Uploads/$U"
out=$(up "upload-a.flac" "$LIB1/album1/track-a.flac" "sid=$FOLDER1")
case $out in *'"status":"ok"'*) ;; *) fail "upload into shared lib root" "$out" ;; esac
UPID=$(printf '%s' "$out" | jq -r '.["subsonic-response"].upload.upload[0].id // empty')
if [ -n "$UPID" ] && cmp -s "$UPSUB/upload-a.flac" "$LIB1/album1/track-a.flac"; then
	pass "v1.28: upload into shared lib root -> per-user subfolder (bytes match)"
else
	fail "upload into shared root" "id=$UPID file=$(ls "$UPSUB" 2>/dev/null)"
fi

title=$(api getSong -d "id=$UPID" | jq -r '.["subsonic-response"].song.title // "none"')
[ "$title" = "Track A" ] && pass "uploaded file tags parsed (title Track A)" || fail "upload tags" "title=$title"

in=$(api getMusicDirectory -d "id=$UPSUB" | jq -r --arg id "$UPID" '[.["subsonic-response"].directory.child // [] | .[] | select(.id == $id)] | length')
[ "$in" = "1" ] && pass "upload browseable in getMusicDirectory (per-user subfolder)" || fail "upload browse" "$in (want 1)"
in=$(api search2 -d "q=$(enc 'Track A')" | jq -r --arg id "$UPID" '[.["subsonic-response"].searchResult2.song // [] | .[] | select(.id == $id)] | length')
[ "$in" = "1" ] && pass "upload searchable via search2" || fail "upload search" "$in (want 1)"
stream "$U" "$P" "$UPID" "$WORK/up-stream.bin"
if cmp -s "$WORK/up-stream.bin" "$LIB1/album1/track-a.flac"; then
	pass "upload streamable (bytes match)"
else
	fail "upload stream" "bytes differ"
fi

# --- v1.27: the upload ran the scanner's post-scan passes ---
# The boot scan indexed the whole fixture album1 ($BASE_SC songs).
# upload-a.flac is a byte copy of the same track -> same album: the
# per-album finalize at ingest must bump songCount by exactly one,
# with no rescan (a stale album row would still show $BASE_SC).
ALB=$(api getSong -d "id=$UPID" | jq -r '.["subsonic-response"].song.albumId // empty')
alb=$(api getAlbum -d "id=$ALB")
sc=$(printf '%s' "$alb" | jq -r '.["subsonic-response"].album.songCount // -1')
dur=$(printf '%s' "$alb" | jq -r '.["subsonic-response"].album.duration // -1')
if [ "$ALB" = "$BASE_ALB" ] && [ "$sc" = "$((BASE_SC + 1))" ] && [ "$dur" -gt 0 ]; then
	pass "v1.27: album finalized at upload (songCount $BASE_SC -> $sc, duration>0, no rescan)"
else
	fail "v1.27 album finalize" "album=$ALB want=$BASE_ALB songCount=$sc want=$((BASE_SC + 1)) duration=$dur"
fi
cov=$(curl -s -o /dev/null -w '%{http_code} %{content_type}' \
	"$URL/rest/getCoverArt.view?c=$C&v=$V&u=$U&p=$P&f=json&id=al-$ALB&size=large")
case $cov in 200\ image/*) pass "v1.27: cover served for freshly uploaded album" ;; *) fail "v1.27 cover" "$cov" ;; esac

# v1.28: a sid-less upload lands in the CALLER's private upload
# library — created lazily on first use: path <data>/users/<user>,
# named "<user>'s uploads", owned by the caller (library.user_id),
# invisible to every other user until explicitly shared.
out=$(up "upload-b.flac" "$LIB1/album1/track-a.flac")
case $out in *'"status":"ok"'*) ;; *) fail "upload without sid" "$out" ;; esac
MYLIB="$DATA1/users/$U"
BTRACK=$(printf '%s' "$out" | jq -r '.["subsonic-response"].upload.upload[0].id // empty')
LIBOWN=$(dbq "select id from library where path='$MYLIB'")
LIBNAME=$(dbq "select name from library where path='$MYLIB'")
ADMINID=$(dbq "select id from \"user\" where user_name='$U'")
LIBOWNER=$(dbq "select user_id from library where path='$MYLIB'")
if [ -n "$LIBOWN" ] && [ "$LIBNAME" = "$U's uploads" ] && [ "$LIBOWNER" = "$ADMINID" ]; then
	pass "v1.28: sid-less upload -> private library created (\"$U's uploads\", owned by $U)"
else
	fail "v1.28 private lib" "id=$LIBOWN name=$LIBNAME owner=$LIBOWNER want-owner=$ADMINID"
fi
if [ -f "$MYLIB/upload-b.flac" ]; then
	pass "v1.28: file at the private library root"
else
	fail "upload no sid" "missing $MYLIB/upload-b.flac"
fi
n=$(api_as bob secret123 getMusicFolders | jq -r '(.["subsonic-response"].musicFolders.musicFolder // []) | length')
[ "$n" = "1" ] && pass "v1.28: bob (lib1 only) does not see the private upload library" \
	|| fail "bob sees private lib" "$n (want 1)"
code=$(api_as bob secret123 getSong -d "id=$BTRACK" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "v1.28: bob getSong(private lib track) -> 70" || fail "bob private track" "code=$code"
out=$(curl -sS --get "$URL/rest/onzoku/library" -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" -d "action=list")
owner=$(printf '%s' "$out" | jq -r --argjson id "$LIBOWN" '.["subsonic-response"].onzokuLibraries.onzokuLibrary[] | select(.id == $id) | .owner // "none"')
[ "$owner" = "$U" ] && pass "v1.28: onzoku/library list carries owner=$U on the private lib" \
	|| fail "owner field" "owner=$owner"

out=$(up "upload-a.flac" "$LIB1/album1/track-a.flac" "sid=$FOLDER1")
case $out in *'"status":"ok"'*) ;; *) fail "upload collision" "$out" ;; esac
if [ -f "$UPSUB/upload-a (1).flac" ]; then
	pass "collision -> upload-a (1).flac (never overwrite)"
else
	fail "upload dedupe" "missing '$UPSUB/upload-a (1).flac': $(ls "$UPSUB" 2>/dev/null)"
fi

cp "$FIX/album1/README.txt" "$WORK/notes.txt"
out=$(up "notes.txt" "$WORK/notes.txt" "sid=$FOLDER1")
code=$(printf '%s' "$out" | jq -r '.["subsonic-response"].error.code // -1')
if [ "$code" = "10" ] && [ ! -f "$UPSUB/notes.txt" ] && [ ! -f "$MYLIB/notes.txt" ]; then
	pass "bad extension -> 10 + no file"
else
	fail "bad extension" "code=$code files=$(ls "$UPSUB"/*.txt "$MYLIB"/*.txt 2>/dev/null)"
fi

python3 -c 'open("'"$WORK"'/big.mp3", "wb").write(b"x" * (1100 * 1024))'
out=$(up "big.mp3" "$WORK/big.mp3" "sid=$FOLDER1")
code=$(printf '%s' "$out" | jq -r '.["subsonic-response"].error.code // -1')
if [ "$code" = "10" ] && [ ! -f "$UPSUB/big.mp3" ] && [ ! -f "$UPSUB/big.mp3.part" ]; then
	pass "over-cap (1.1 MB > 1 MB) -> 10 + no file"
else
	fail "over-cap" "code=$code files=$(ls "$UPSUB"/big* 2>/dev/null)"
fi

# --- v1.30: pre-registered upload dir + force-scan reconcile ---
# An admin pre-registers the directory that would become bob's private
# upload library (the panel's add action). bob's first sid-less upload
# must REUSE that library — one row at the path, name/ownership
# untouched — not create a duplicate. Deletion cleanup is per-owning
# library by design, so the force scan of the OWNING library is what
# reconciles a file deleted from disk (the track disappears), and the
# library is removed again via onzoku/library (the panel's Remove
# action) to leave the later phases' counts untouched.
BOBLIB="$DATA1/users/bob"
mkdir -p "$BOBLIB"
out=$(curl -sS --get "$URL/rest/onzoku/library" -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" -d "action=add" -d "path=$BOBLIB")
PREID=$(printf '%s' "$out" | jq -r '.["subsonic-response"].onzokuLibraries.onzokuLibrary[0].id // empty')
[ -n "$PREID" ] && pass "v1.30: bob's future private upload dir pre-registered as a library" \
	|| fail "v1.30 pre-add" "$out"
out=$(curl -sS -X POST "$URL/rest/upload.view" \
	-F "c=$C" -F "v=$V" -F "u=bob" -F "p=secret123" -F "f=json" \
	-F "file=@$LIB1/album1/track-k.mp3;filename=track-k.mp3")
case $out in *'"status":"ok"'*) ;; *) fail "v1.30 bob upload" "$out" ;; esac
V30ID=$(printf '%s' "$out" | jq -r '.["subsonic-response"].upload.upload[0].id // empty')
n=$(dbq "select count(*) from library where path='$BOBLIB'")
[ "$n" = "1" ] && pass "v1.30: sid-less upload reuses the pre-registered library (1 row at the path)" \
	|| fail "v1.30 dedupe" "rows at path=$n (want 1)"
own=$(dbq "select user_id from library where path='$BOBLIB'")
[ -z "$own" ] && pass "v1.30: pre-registered library keeps its name/ownership (shared)" \
	|| fail "v1.30 ownership" "user_id=$own (want empty)"
[ -f "$BOBLIB/track-k.mp3" ] && pass "v1.30: uploaded file at the pre-registered library root" \
	|| fail "v1.30 file" "$(ls "$BOBLIB" 2>/dev/null)"
rm -f "$BOBLIB/track-k.mp3"
out=$(curl -sS --get "$URL/rest/onzoku/scan" -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" -d "action=force" -d "libraryId=$PREID")
case $out in *'"status":"ok"'*) pass "v1.30: force scan of the owning upload library" ;; *) fail "v1.30 force scan" "$out" ;; esac
if wait_done 120; then
	code=$(api_as bob secret123 getSong -d "id=$V30ID" | jq -r '.["subsonic-response"].error.code // -1')
	[ "$code" = "70" ] && pass "v1.30: file deleted from disk + force scan -> track gone (70)" \
		|| fail "v1.30 reconcile" "code=$code (want 70)"
else
	fail "v1.30 reconcile" "force scan did not finish within 120s"
fi
out=$(curl -sS --get "$URL/rest/onzoku/library" -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" -d "action=remove" -d "id=$PREID")
case $out in *'"status":"ok"'*) pass "v1.30: onzoku/library remove unregisters the upload library" ;; *) fail "v1.30 remove" "$out" ;; esac
n=$(api_as bob secret123 getMusicFolders | jq -r '(.["subsonic-response"].musicFolders.musicFolder // []) | length')
[ "$n" = "1" ] && pass "v1.30: after remove, bob is back to lib1 only" \
	|| fail "v1.30 folders after remove" "$n (want 1)"

# --- v1.31: owner-controlled global visibility of upload libraries ---
# bob's upload library (created by his sid-less upload below) is
# private by default: no other user sees it in getMusicFolders and
# cannot getSong/stream it. The OWNER (not the admin) flips it with
# onzoku/uploadLibrary action=share — it then behaves like a normal
# library for everyone (music folders, getSong, stream). action=
# unshare reverts to owner-only (the owner keeps access, and the
# per-user metadata cache is invalidated so the other users' getSong
# goes 70 immediately). The same two actions exist admin-side on
# onzoku/library for any library.
out=$(curl -sS -X POST "$URL/rest/upload.view" \
	-F "c=$C" -F "v=$V" -F "u=bob" -F "p=secret123" -F "f=json" \
	-F "file=@$LIB1/album1/track-k.mp3;filename=track-k.mp3")
case $out in *'"status":"ok"'*) ;; *) fail "v1.31 bob upload" "$out" ;; esac
V31ID=$(printf '%s' "$out" | jq -r '.["subsonic-response"].upload.upload[0].id // empty')
V31LIB=$(dbq "select id from library where path='$BOBLIB'")
BOBUID=$(dbq "select id from \"user\" where user_name='bob'")
V31OWN=$(dbq "select user_id from library where path='$BOBLIB'")
if [ -n "$V31LIB" ] && [ -n "$V31ID" ] && [ "$V31OWN" = "$BOBUID" ]; then
	pass "v1.31: the upload library row is owned by bob"
else
	fail "v1.31 ownership" "lib=$V31LIB track=$V31ID own=$V31OWN bob=$BOBUID"
fi

out=$(api createUser -d "username=erin" -d "password=secret123" -d "email=erin@example.com")
case $out in *'"status":"ok"'*) pass "v1.31: create erin (shared-only grants)" ;; *) fail "v1.31 createUser" "$out" ;; esac
n=$(api_as erin secret123 getMusicFolders | jq -r '(.["subsonic-response"].musicFolders.musicFolder // []) | length')
[ "$n" = "2" ] && pass "v1.31: erin sees the two shared libraries, not bob's private upload library" \
	|| fail "v1.31 erin folders" "$n (want 2)"
code=$(api_as erin secret123 getSong -d "id=$V31ID" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "v1.31: erin getSong(bob's upload) -> 70 (private by default)" \
	|| fail "v1.31 erin getsong" "code=$code (want 70)"
stream "erin" "secret123" "$V31ID" "$WORK/v31-denied.bin"
code=$(jq -r '.["subsonic-response"].error.code // -1' "$WORK/v31-denied.bin" 2>/dev/null)
[ "$code" = "70" ] && pass "v1.31: erin stream(bob's upload) -> 70 (private by default)" \
	|| fail "v1.31 erin stream" "code=$code (want 70)"

st=$(api_as bob secret123 onzoku/uploadLibrary)
# jq gotcha: `false // empty` yields empty, so test the boolean with tostring.
shared=$(printf '%s' "$st" | jq -r 'if (.["subsonic-response"].onzokuUploadLibrary // null) == null then "none" else (.["subsonic-response"].onzokuUploadLibrary.shared | tostring) end')
ac=$(printf '%s' "$st" | jq -r '.["subsonic-response"].onzokuUploadLibrary.accessCount // empty')
uc=$(printf '%s' "$st" | jq -r '.["subsonic-response"].onzokuUploadLibrary.userCount // empty')
ownr=$(printf '%s' "$st" | jq -r '.["subsonic-response"].onzokuUploadLibrary.owner // empty')
if [ "$shared" = "false" ] && [ "$ac" = "1" ] && [ "$uc" = "3" ] && [ "$ownr" = "bob" ]; then
	pass "v1.31: status reports the real state (private, access 1/3, owner bob)"
else
	fail "v1.31 status" "shared=$shared ac=$ac uc=$uc owner=$ownr"
fi

out=$(api_as bob secret123 onzoku/uploadLibrary -d "action=share")
case $out in *'"status":"ok"'*) pass "v1.31: owner (not admin) shares their upload library" ;; *) fail "v1.31 share" "$out" ;; esac
n=$(api_as erin secret123 getMusicFolders | jq -r '(.["subsonic-response"].musicFolders.musicFolder // []) | length')
[ "$n" = "3" ] && pass "v1.31: erin now sees bob's upload library (normal library semantics)" \
	|| fail "v1.31 erin folders share" "$n (want 3)"
code=$(api_as erin secret123 getSong -d "id=$V31ID" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "-1" ] && pass "v1.31: erin getSong after share -> ok" \
	|| fail "v1.31 erin getsong share" "code=$code (want ok)"
stream "erin" "secret123" "$V31ID" "$WORK/v31-stream.bin"
if cmp -s "$WORK/v31-stream.bin" "$LIB1/album1/track-k.mp3"; then
	pass "v1.31: erin streams bob's upload after share (bytes match)"
else
	fail "v1.31 erin stream share" "bytes differ"
fi
st=$(api_as bob secret123 onzoku/uploadLibrary)
shared=$(printf '%s' "$st" | jq -r '.["subsonic-response"].onzokuUploadLibrary.shared // empty')
ac=$(printf '%s' "$st" | jq -r '.["subsonic-response"].onzokuUploadLibrary.accessCount // empty')
if [ "$shared" = "true" ] && [ "$ac" = "3" ]; then
	pass "v1.31: status reports shared, accessCount=3 (every user)"
else
	fail "v1.31 status shared" "shared=$shared ac=$ac"
fi

out=$(api_as bob secret123 onzoku/uploadLibrary -d "action=unshare")
case $out in *'"status":"ok"'*) pass "v1.31: owner unshares" ;; *) fail "v1.31 unshare" "$out" ;; esac
n=$(api_as erin secret123 getMusicFolders | jq -r '(.["subsonic-response"].musicFolders.musicFolder // []) | length')
[ "$n" = "2" ] && pass "v1.31: erin's folders back to the two shared libraries" \
	|| fail "v1.31 erin folders unshare" "$n (want 2)"
code=$(api_as erin secret123 getSong -d "id=$V31ID" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "v1.31: erin getSong immediately 70 after unshare (metadata cache invalidated)" \
	|| fail "v1.31 erin getsong unshare" "code=$code (want 70)"
code=$(api_as bob secret123 getSong -d "id=$V31ID" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "-1" ] && pass "v1.31: the owner keeps access after unshare" \
	|| fail "v1.31 bob keeps" "code=$code (want ok)"

out=$(api onzoku/library -d "action=share" -d "id=$V31LIB")
case $out in *'"status":"ok"'*) pass "v1.31: admin-side onzoku/library share" ;; *) fail "v1.31 admin share" "$out" ;; esac
code=$(api_as erin secret123 getSong -d "id=$V31ID" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "-1" ] && pass "v1.31: erin has access again after the admin share" \
	|| fail "v1.31 erin after admin share" "code=$code (want ok)"
out=$(api onzoku/library -d "action=unshare" -d "id=$V31LIB")
case $out in *'"status":"ok"'*) pass "v1.31: admin-side onzoku/library unshare" ;; *) fail "v1.31 admin unshare" "$out" ;; esac
code=$(api_as erin secret123 getSong -d "id=$V31ID" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "v1.31: erin locked out again after the admin unshare" \
	|| fail "v1.31 erin after admin unshare" "code=$code (want 70)"
code=$(api onzoku/library -d "action=share" -d "id=999" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "v1.31: admin share of an unknown library id -> 70" \
	|| fail "v1.31 unknown id" "code=$code (want 70)"

st=$(api_as erin secret123 onzoku/uploadLibrary)
noup=$(printf '%s' "$st" | jq -r '.["subsonic-response"].onzokuUploadLibrary // empty')
case $st in *'"status":"ok"'*) [ -z "$noup" ] && pass "v1.31: user with no upload yet -> ok, no payload" \
	|| fail "v1.31 erin status" "$noup (want empty)" ;; *) fail "v1.31 erin status" "$st" ;; esac
code=$(api_as erin secret123 onzoku/uploadLibrary -d "action=share" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "70" ] && pass "v1.31: share before ever uploading -> 70" \
	|| fail "v1.31 erin share" "code=$code (want 70)"

# cleanup: unregister the upload library so the later phases' folder
# counts are untouched (files stay on disk; a future bob upload would
# re-register it).
out=$(api onzoku/library -d "action=remove" -d "id=$V31LIB")
case $out in *'"status":"ok"'*) pass "v1.31: cleanup — upload library unregistered" ;; *) fail "v1.31 cleanup remove" "$out" ;; esac
n=$(api_as bob secret123 getMusicFolders | jq -r '(.["subsonic-response"].musicFolders.musicFolder // []) | length')
[ "$n" = "1" ] && pass "v1.31: cleanup — bob back to lib1 only" \
	|| fail "v1.31 cleanup folders" "$n (want 1)"

# --- v1.29: archive uploads (zip, stdlib) ---
# A zip with an album subdirectory unpacks into the per-user
# subfolder with its structure preserved: audio ingested per file
# (two tracks -> two upload entries), art/lrc kept, README reported
# skipped (not kept), and the archive file itself removed on full
# success.
python3 - "$WORK" "$FIX" <<'PYEOF'
import sys, zipfile, shutil
work, fix = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(work + "/arch.zip", "w", zipfile.ZIP_DEFLATED) as z:
    z.writestr("Arch/", b"")
    z.write(fix + "/album1/track-a.flac", "Arch/track-a.flac")
    z.write(fix + "/album1/track-b.ogg", "Arch/track-b.ogg")
    z.writestr("Arch/README.txt", b"not audio")
PYEOF
out=$(up "arch.zip" "$WORK/arch.zip" "sid=$FOLDER1")
case $out in *'"status":"ok"'*) pass "v1.29: archive upload ok" ;; *) fail "archive upload" "$out" ;; esac
AUPN=$(printf '%s' "$out" | jq -r '.["subsonic-response"].upload.upload | length')
[ "$AUPN" = "2" ] && pass "v1.29: both archive audio files ingested (2 upload entries)" \
	|| fail "archive ingest" "$AUPN upload entries (want 2): $out"
if cmp -s "$UPSUB/Arch/track-a.flac" "$LIB1/album1/track-a.flac" && cmp -s "$UPSUB/Arch/track-b.ogg" "$LIB1/album1/track-b.ogg"; then
	pass "v1.29: archive unpacked with structure preserved (bytes match)"
else
	fail "archive unpack" "$(ls -R "$UPSUB/Arch" 2>/dev/null)"
fi
if [ ! -f "$UPSUB/Arch/README.txt" ] && [ ! -f "$UPSUB/arch.zip" ]; then
	pass "v1.29: non-audio skipped (not kept) + archive removed on full success"
else
	fail "archive cleanup" "readme=$(ls "$UPSUB/Arch/README.txt" 2>/dev/null) zip=$(ls "$UPSUB/arch.zip" 2>/dev/null)"
fi
ASKEW=$(printf '%s' "$out" | jq -r '.["subsonic-response"].upload.skipped[] | select(.name == "Arch/README.txt") | .reason // "missing"')
case $ASKEW in *not\ audio*) pass "v1.29: skipped[] reports the non-audio entry with a reason" ;; *) fail "archive skip report" "$ASKEW" ;; esac

# zip-slip: a ../ entry is rejected (code 10, named in the message),
# nothing escapes the per-user subfolder, and the archive is kept.
python3 - "$WORK" "$FIX" <<'PYEOF'
import sys, zipfile
work, fix = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(work + "/evil.zip", "w") as z:
    z.write(fix + "/album1/track-a.flac", "../evil.flac")
PYEOF
out=$(up "evil.zip" "$WORK/evil.zip" "sid=$FOLDER1")
code=$(printf '%s' "$out" | jq -r '.["subsonic-response"].error.code // -1')
msg=$(printf '%s' "$out" | jq -r '.["subsonic-response"].error.message // ""')
if [ "$code" = "10" ] && printf '%s' "$msg" | grep -q zip-slip && [ ! -f "$LIB1/Uploads/evil.flac" ] && [ -f "$UPSUB/evil.zip" ]; then
	pass "v1.29: zip-slip entry -> 10 + named + no escape + archive kept"
else
	fail "zip-slip" "code=$code msg=$msg escaped=$(ls "$LIB1/Uploads/evil.flac" 2>/dev/null) kept=$(ls "$UPSUB/evil.zip" 2>/dev/null)"
fi

# =====================================================================
# Phase 5 — podcasts: create, download, refresh, errors
# =====================================================================
echo ""
echo "== phase 5: podcasts =="

FEED_URL="$MOCK_BASE/feed.xml"
ENC1_URL="$MOCK_BASE/enc1.mp3"
CHID=$(stableid "podcastchannel|$(printf '%s' "$FEED_URL" | tr 'A-Z' 'a-z')")
EP1ID=$(stableid "podcastepisode|$(printf '%s' "$ENC1_URL" | tr 'A-Z' 'a-z')")

out=$(api createPodcastChannel -d "id=$FEED_URL")
case $out in *'"status":"ok"'*) pass "createPodcastChannel ok" ;; *) fail "podcast create" "$out" ;; esac

out=$(api getPodcasts -d "id=$CHID" -d "includeEpisodes=true")
n=$(printf '%s' "$out" | jq -r '.["subsonic-response"].podcasts.channel[0].episode | length')
[ "$n" = "2" ] && pass "getPodcasts: 2 episodes" || fail "podcast episodes" "$n (want 2): $out"
ct_=$(printf '%s' "$out" | jq -r '.["subsonic-response"].podcasts.channel[0].title // "none"')
[ "$ct_" = "Mock Pod Itunes" ] && pass "itunes namespace parsed (itunes:title wins)" || fail "itunes title" "$ct_"
st1=$(printf '%s' "$out" | jq -r --arg id "$EP1ID" '.["subsonic-response"].podcasts.channel[0].episode[] | select(.id == $id) | .status')
[ "$st1" = "new" ] && pass "episode status new" || fail "episode status" "$st1"

out=$(api downloadPodcastEpisode -d "id=$EP1ID")
case $out in *'"status":"ok"'*) pass "downloadPodcastEpisode ok (queued)" ;; *) fail "podcast download" "$out" ;; esac

ep_status() {
	api getPodcasts -d "id=$CHID" -d "includeEpisodes=true" 2>/dev/null | \
		jq -r --arg id "$EP1ID" '.["subsonic-response"].podcasts.channel[0].episode[] | select(.id == $id) | .status'
}
if wait_until 90 "episode download completes" '[ "$(ep_status)" = "completed" ]'; then
	pass "worker: episode status completed (5 s tick)"
else
	fail "podcast worker" "status=$(ep_status): $(tail -5 "$WORK/srv.log")"
fi

if [ -f "$DATA1/podcasts/$CHID/$EP1ID.mp3" ] && cmp -s "$DATA1/podcasts/$CHID/$EP1ID.mp3" "$WORK/enc.bin"; then
	pass "downloaded file on disk with correct extension + bytes"
else
	fail "podcast file" "missing/differs: $DATA1/podcasts/$CHID/$EP1ID.mp3"
fi

MFID=$(dbq "select id from media_file where path like '$DATA1/podcasts/$CHID/%' limit 1")
[ -n "$MFID" ] && pass "downloaded episode ingested as a media file" \
	|| fail "episode ingest" "no media_file row under $DATA1/podcasts/$CHID/"
stream "$U" "$P" "$MFID" "$WORK/ep-stream.bin"
if cmp -s "$WORK/ep-stream.bin" "$WORK/enc.bin"; then
	pass "completed episode streams (bytes match)"
else
	fail "episode stream" "bytes differ (mfid=$MFID)"
fi

out=$(api createPodcastChannel -d "id=$FEED_URL")
code=$(printf '%s' "$out" | jq -r '.["subsonic-response"].error.code // -1')
[ "$code" = "10" ] && pass "duplicate feed URL -> 10" || fail "duplicate feed" "code=$code"

# Podcasts library must be granted to every user (bob had been
# restricted to lib1 before the channel was created).
n=$(api_as bob secret123 getMusicFolders | jq -r '(.["subsonic-response"].musicFolders.musicFolder // []) | length')
[ "$n" = "2" ] && pass "bob granted the Podcasts library (lib1 + Podcasts)" || fail "bob podcasts lib" "$n (want 2)"

# refresh picks up the 3rd episode
write_feed 3
out=$(api refreshPodcasts)
case $out in *'"status":"ok"'*) pass "refreshPodcasts ok" ;; *) fail "podcast refresh" "$out" ;; esac
n=$(api getPodcasts -d "id=$CHID" -d "includeEpisodes=true" | jq -r '.["subsonic-response"].podcasts.channel[0].episode | length')
[ "$n" = "3" ] && pass "refresh picked up the 3rd episode" || fail "refresh episode" "$n (want 3)"
st3=$(api getPodcasts -d "id=$CHID" -d "includeEpisodes=true" | \
	jq -r '.["subsonic-response"].podcasts.channel[0].episode[] | select(.title == "Ep Three") | .status')
[ "$st3" = "new" ] && pass "new episode status new" || fail "new episode status" "$st3"

# dead feed URL -> channel status=error + message, response still ok
DEAD_URL="$MOCK_BASE/dead"
DEADCHID=$(stableid "podcastchannel|$(printf '%s' "$DEAD_URL" | tr 'A-Z' 'a-z')")
out=$(api createPodcastChannel -d "id=$DEAD_URL")
case $out in *'"status":"ok"'*) ;; *) fail "dead feed create" "$out" ;; esac
out=$(api getPodcasts -d "id=$DEADCHID")
st=$(printf '%s' "$out" | jq -r '.["subsonic-response"].podcasts.channel[0].status // "none"')
msg=$(printf '%s' "$out" | jq -r '.["subsonic-response"].podcasts.channel[0].errorMessage // ""')
if [ "$st" = "error" ] && [ -n "$msg" ]; then
	pass "dead feed: channel status=error + message"
else
	fail "dead feed" "status=$st msg=$msg"
fi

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
echo "m6-pass-pg: $PASS_COUNT passed, $FAIL_COUNT failed"
if [ "$FAIL_COUNT" -eq 0 ]; then
	echo "m6-pass-pg: PASS"
	exit 0
fi
echo "m6-pass-pg: FAIL"
exit 1
