#!/bin/sh
# Onzoku M1 scanner conformance harness — Postgres leg (tech-spec delta
# v1.5). Same phases and the same exact assertions as m1-pass.sh, but
# the server runs on ONZOKU_DB=postgres and dbq() goes through psql.
#
#   sh docs/conformance/m1-pass-pg.sh
#
# Phases:
#   A. big library (300 copies of album1, 3300 tracks): boot -> auto-scan
#      -> getScanStatus mid-scan shows the REAL total (work items) with
#      processed<total -> kill -9 mid-scan -> reboot -> the orphan scan
#      row RESUMES (M2, m2-scanner.md §2.5: no 'interrupted' row, no new
#      row) and completes on its own -> a fresh startScan inserts a
#      second per-library row that completes with zero work.
#   B. committed fixture library (15 tracks, 20 files): scan -> manifest
#      + exact counts + exact tag values (jsonb-normalized) + feat. split
#      + compilation flag; all 8 browse endpoints with exact expected
#      JSON; stream Range 206 + exact bytes; download Content-Disposition
#      + Range 206; getCoverArt bytes == fixture art; rescan idempotency.
#   C. delete album2 -> rescan -> rows + FTS gone.
#
# Differences from m1-pass.sh (the SQLite leg):
#   - dbq() runs psql inside the PG container (docker exec ... psql),
#     so the host needs docker, not a psql client.
#   - The test database (M1_PG_DB) is dropped and recreated before
#     phases A and B; the server's own Migrate builds the schema.
#   - Exact JSON expectations use PG jsonb normalization: a space after
#     each colon/comma, and object keys sorted short-key-first
#     (jsonb canonical order), e.g. {"text": ..., "source": ...}.
#   - Booleans are compared via ::int so both legs expect 0/1.
#
# Dependencies: go (builds with -tags sqlite_fts5), curl, jq, cmp, dd,
# stat, docker, a running postgres:16 (docker-compose.yml or the onzoku-pg
# container), coreutils.
#
# Environment:
#   M1_PORT          server port               (default 4200)
#   M1_BIG_COPIES    album1 copies for phase A (default 300)
#   M1_PG_CONTAINER  container exposing psql   (default onzoku-pg)
#   M1_PG_USER       psql superuser            (default onzoku)
#   M1_PG_HOSTPORT   DSN host                  (default 127.0.0.1:5432)
#   M1_PG_DB         test database             (default onzoku_m1)
#
# Exit: 0 when every check passed, 1 otherwise. On failure the scratch
# workdir (logs) is kept and its path is printed.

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

PORT="${M1_PORT:-4200}"
URL="http://localhost:$PORT"
BIG_COPIES="${M1_BIG_COPIES:-300}"
BIG_TOTAL=$((BIG_COPIES * 11))
BIG_WORK=$((BIG_COPIES * 12)) # 11 audio adds + 1 lrc sidecar work item per album1 copy
MKEY="0123456789abcdef0123456789abcdef"
V="1.16.1"
C="onzoku-m1-pg"
U="admin"
P="password"

PG_CONTAINER="${M1_PG_CONTAINER:-onzoku-pg}"
PG_USER="${M1_PG_USER:-onzoku}"
PG_HOSTPORT="${M1_PG_HOSTPORT:-127.0.0.1:5432}"
PG_DB="${M1_PG_DB:-onzoku_m1}"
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
for tool in go curl jq cmp dd stat docker; do
	if ! command -v "$tool" >/dev/null 2>&1; then
		echo "m1-pass-pg: missing dependency: $tool" >&2
		exit 1
	fi
done
if ! docker ps --format '{{.Names}}' 2>/dev/null | grep -qx "$PG_CONTAINER"; then
	echo "m1-pass-pg: PG container '$PG_CONTAINER' not running (docker compose up -d?)" >&2
	exit 1
fi
[ -d "$FIX" ] || { echo "m1-pass-pg: fixtures missing at $FIX (run test/data/fixtures/generate.sh)" >&2; exit 1; }

# --- scratch space ---
WORK=$(mktemp -d /tmp/opencode/onzoku-m1-pass-pg.XXXXXX)
DA="$WORK/data-a"   # phase A data dir (art cache etc.)
DB="$WORK/data-b"   # phase B/C data dir

# --- psql access: docker exec into the PG container ---
pgo() { # $1 db $2 sql
	docker exec "$PG_CONTAINER" psql -U "$PG_USER" -d "$1" -At -c "$2"
}

freshdb() { # drop + recreate the test database
	pgo postgres "drop database if exists $PG_DB" >/dev/null 2>&1
	if ! pgo postgres "create database $PG_DB" >/dev/null 2>&1; then
		echo "m1-pass-pg: failed to create database $PG_DB" >&2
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
start_server() { # $1 data-dir $2 lib-dir $3 logfile
	ONZOKU_DB=postgres ONZOKU_DB_DSN="$PG_DSN" \
		ONZOKU_PORT="$PORT" ONZOKU_MASTER_KEY="$MKEY" ONZOKU_DATA="$1" ONZOKU_LIBRARIES="$2" \
		"$WORK/onzoku" >>"$3" 2>&1 &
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
		# jq gotcha: `false // "n/a"` yields "n/a" (false is "no value");
		# test for null explicitly instead.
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

ss_get() { # field of LAST_ST scanStatus (null/missing -> empty)
	printf '%s' "$LAST_ST" | jq -r ".[\"subsonic-response\"].scanStatus.$1 | if . == null then \"\" else tostring end"
}

# --- build ---
echo "building onzoku (sqlite_fts5)..."
(cd "$REPO" && go build -tags sqlite_fts5 -o "$WORK/onzoku" ./cmd/main) || {
	echo "m1-pass-pg: build failed" >&2
	exit 1
}

# --- preflight: port free + PG reachable ---
if curl -s --max-time 1 --get "$URL/rest/ping.view" -d "c=$C" -d "v=$V" -d "f=json" 2>/dev/null | grep -q 'subsonic-response'; then
	echo "m1-pass-pg: port $PORT already serving; set M1_PORT" >&2
	exit 1
fi
if ! pgo postgres "select 1" >/dev/null 2>&1; then
	echo "m1-pass-pg: cannot reach psql as $PG_USER in container $PG_CONTAINER" >&2
	exit 1
fi

# =====================================================================
# Phase A — kill -9 mid-scan on a big library
# =====================================================================
echo ""
echo "== phase A: kill -9 mid-scan (big library, $BIG_TOTAL tracks, $PG_DB) =="

BIGLIB="$WORK/biglib"
rm -rf "$BIGLIB"
mkdir -p "$BIGLIB"
i=1
while [ $i -le $BIG_COPIES ]; do
	cp -r "$FIX/album1" "$BIGLIB/album1.$i"
	i=$((i + 1))
done

rm -rf "$DA"
freshdb
start_server "$DA" "$BIGLIB" "$WORK/srv-a1.log"
wait_ping || { fail "phase A boot" "ping timeout"; exit 1; }
pass "phase A boot (auto-scan on first boot, postgres schema migrated)"
i=0
while [ $i -lt 100 ] && [ -z "$(dbq 'select id from scan limit 1')" ]; do
	i=$((i + 1)); sleep 0.1
done
ROW_ID=$(dbq "select id from scan order by id desc limit 1")
[ -n "$ROW_ID" ] || { fail "phase A" "no scan row after boot"; exit 1; }

# Poll for the mid-scan window: total already at the real (walked) value
# while processed is still behind. Kill -9 at the first such sample.
killed=0
i=0
while [ $i -lt 400 ]; do
	st=$(api getScanStatus 2>/dev/null || true)
	sc=$(printf '%s' "$st" | jq -r '.["subsonic-response"].scanStatus.scanning // "n/a"')
	if [ "$sc" = "true" ]; then
		tot=$(printf '%s' "$st" | jq -r '.["subsonic-response"].scanStatus.total // 0')
		pco=$(printf '%s' "$st" | jq -r '.["subsonic-response"].scanStatus.processed // 0')
		phs=$(printf '%s' "$st" | jq -r '.["subsonic-response"].scanStatus.phase // "??"')
		if [ "$tot" = "$BIG_WORK" ] && [ "$pco" -lt "$BIG_WORK" ] 2>/dev/null; then
			pass "mid-scan: real total=$tot work items (walk before parse), processed=$pco<$tot, phase=$phs"
			kill -9 "$SRV_PID" 2>/dev/null
			wait "$SRV_PID" 2>/dev/null
			SRV_EXIT=$?
			SRV_PID=""
			if [ "$SRV_EXIT" = "137" ]; then
				pass "kill -9 delivered (exit 137)"
				killed=1
			else
				fail "kill -9" "exit $SRV_EXIT"
			fi
			break
		fi
	fi
	i=$((i + 1)); sleep 0.05
done
if [ "$killed" != "1" ]; then
	fail "kill -9 mid-scan" "scan finished before the processed<total window was observed"
fi

# Reboot: the orphan scan row must RESUME (M2, m2-scanner.md §2.5) —
# no 'interrupted' row, no new row — and complete on its own.
start_server "$DA" "$BIGLIB" "$WORK/srv-a2.log"
wait_ping || fail "phase A reboot" "ping timeout"
if wait_done 180; then
	pass "reboot: orphan scan row resumed and completed on its own (no startScan)"
else
	fail "resume after reboot" "timed out: $LAST_ST"
fi
n=$(dbq "select count(*)::text from scan")
id=$(dbq "select id::text from scan order by id desc limit 1")
if [ "$n" = "1" ] && [ "$id" = "$ROW_ID" ]; then
	pass "resume reused the scan row (1 row, id=$ROW_ID unchanged)"
else
	fail "resume scan row" "rows=$n latest_id=$id want 1/$ROW_ID"
fi
row=$(dbq "select status || '/' || total::text || '/' || processed::text from scan order by id desc limit 1")
case $row in complete/*/*)
	pass "resumed scan row: $row (committed files re-diffed as skip)"
	;; *)
	fail "resumed scan row" "$row"
	;; esac
cnt=$(ss_get count)
if [ "$cnt" = "$BIG_TOTAL" ]; then
	pass "resumed scan: count=$cnt (no tracks lost to the kill)"
else
	fail "resumed scan count" "$cnt want=$BIG_TOTAL"
fi

# A fresh startScan inserts a second per-library row; everything
# skipped -> zero work items.
api startScan >/dev/null 2>&1
if wait_done 120; then
	row=$(dbq "select status || '/' || total::text || '/' || processed::text from scan order by id desc limit 1")
	if [ "$row" = "complete/0/0" ]; then
		pass "fresh startScan: new per-library row complete with zero work (all skipped)"
	else
		fail "fresh startScan row" "$row want=complete/0/0"
	fi
	n=$(dbq "select count(*)::text from scan")
	if [ "$n" = "2" ]; then
		pass "two per-library scan rows after resume + startScan"
	else
		fail "scan row count" "$n want=2"
	fi
	lsn=$(ss_get lastScan)
	if [ -n "$lsn" ]; then
		pass "lastScan set"
	else
		fail "lastScan" "empty"
	fi
else
	fail "fresh startScan" "timed out: $LAST_ST"
fi
stop_server
if [ "$SRV_EXIT" = "0" ]; then
	pass "graceful SIGTERM (exit 0)"
else
	fail "graceful SIGTERM" "exit $SRV_EXIT"
fi

# =====================================================================
# Phase B — committed fixture library: scan + exact assertions
# =====================================================================
echo ""
echo "== phase B: fixture library (15 tracks / 20 files, $PG_DB) =="

LIBB="$WORK/library"
rm -rf "$LIBB" "$DB"
cp -a "$FIX" "$LIBB"

freshdb
start_server "$DB" "$LIBB" "$WORK/srv-b1.log"
wait_ping || { fail "phase B boot" "ping timeout"; exit 1; }
if wait_done 60; then
	pass "fixture scan completed (auto-scan, first boot)"
else
	fail "fixture scan" "timed out: $LAST_ST"
fi

# --- scan row + manifest ---
row=$(dbq "select status || '/' || total::text || '/' || processed::text from scan order by id desc limit 1")
if [ "$row" = "complete/16/16" ]; then
	pass "scan row: complete, total=16, processed=16 (15 audio adds + 1 lrc work item)"
else
	fail "scan row" "$row"
fi
cnt=$(ss_get count)
lsn=$(ss_get lastScan)
if [ "$cnt" = "15" ] && [ -n "$lsn" ]; then
	pass "getScanStatus: count=15, lastScan set"
else
	fail "getScanStatus" "count=$cnt lastScan=$lsn"
fi
n=$(dbq "select count(*) from scan_file")
if [ "$n" = "20" ]; then
	pass "scan_file manifest: 20 rows == 20 non-hidden files on disk"
else
	fail "scan_file manifest" "rows=$n want=20"
fi
row=$(dbq "select type || ':' || count(*) from scan_file group by type order by type")
want="art:2
audio:15
lrc:1
other:2"
if [ "$row" = "$want" ]; then
	pass "scan_file types: art=2 audio=15 lrc=1 other=2"
else
	fail "scan_file types" "$row"
fi
n=$(dbq "select count(*) from scan_file where path like '%/.hidden/%'")
if [ "$n" = "0" ]; then
	pass "hidden dir skipped by scanner"
else
	fail "hidden dir" "$n files under .hidden in manifest"
fi

# --- entity counts ---
row=$(dbq "select (select count(*) from media_file)::text || '/' || (select count(*) from artist)::text || '/' || (select count(*) from album)::text")
if [ "$row" = "15/5/3" ]; then
	pass "counts: 15 tracks / 5 artists / 3 albums"
else
	fail "counts" "$row want=15/5/3"
fi

# --- exact tag values: the "full" file (track-a.flac) ---
# jsonb expectations: space after colon/comma, object keys short-first.
cat >"$WORK/tags.sql" <<SQL
with t as (select * from media_file where path = '$LIBB/album1/track-a.flac')
select coalesce(string_agg(m, ' | '), '') from (
  select (case when coalesce(title::text,'')            <> 'Track A'               then 'title='||title::text end) as m from t union all
  select (case when coalesce(artist::text,'')           <> 'Test Artist'           then 'artist='||artist::text end)           from t union all
  select (case when coalesce(album::text,'')            <> 'Album One'             then 'album='||album::text end)            from t union all
  select (case when coalesce(album_artist::text,'')     <> 'Test Artist'           then 'album_artist='||album_artist::text end) from t union all
  select (case when coalesce(genre::text,'')            <> 'Ambient'               then 'genre='||genre::text end)            from t union all
  select (case when coalesce(year::text,'')             <> '2020'                  then 'year='||year::text end)              from t union all
  select (case when coalesce(track_number::text,'')     <> '1'                     then 'track_number='||track_number::text end) from t union all
  select (case when coalesce(disc_number::text,'')      <> '1'                     then 'disc_number='||disc_number::text end) from t union all
  select (case when coalesce(sample_rate::text,'')      <> '44100'                 then 'sample_rate='||sample_rate::text end) from t union all
  select (case when coalesce(channels::text,'')         <> '1'                     then 'channels='||channels::text end)      from t union all
  select (case when coalesce(bit_depth::text,'')        <> '16'                    then 'bit_depth='||bit_depth::text end)    from t union all
  select (case when coalesce(bpm::text,'')              <> '120'                   then 'bpm='||bpm::text end)                from t union all
  select (case when coalesce(explicit_status::text,'')  <> 'explicit'              then 'explicit='||explicit_status::text end) from t union all
  select (case when coalesce(display_composer::text,'') <> 'Composer One & Composer Two' then 'composer='||display_composer::text end) from t union all
  select (case when coalesce(comment::text,'')          <> 'fixture comment'       then 'comment='||comment::text end)        from t union all
  select (case when coalesce(moods_json::text,'')       <> '["chill", "relaxed"]'  then 'moods='||moods_json::text end)       from t union all
  select (case when coalesce(genres_json::text,'')      <> '[{"name": "Ambient"}]' then 'genres='||genres_json::text end)     from t union all
  select (case when coalesce(isrc_json::text,'')        <> '["USX120000001"]'      then 'isrc='||isrc_json::text end)         from t union all
  select (case when coalesce(lyrics::text,'')           <> '[{"text": "[00:00.00] fixture sidecar lyrics\n[00:01.00] second line\n", "source": "sidecar:$LIBB/album1/track-a.flac.lrc"}, {"text": "hello from the fixture", "source": "embedded"}]'
                                                                                   then 'lyrics='||lyrics::text end)          from t union all
  select (case when coalesce(rg_track_gain::text,'')    <> '-8.5'                  then 'rg_track_gain='||rg_track_gain::text end) from t union all
  select (case when coalesce(rg_track_peak::text,'')    <> '0.95'                  then 'rg_track_peak='||rg_track_peak::text end) from t union all
  select (case when coalesce(rg_album_gain::text,'')    <> '-9.1'                  then 'rg_album_gain='||rg_album_gain::text end) from t union all
  select (case when coalesce(rg_album_peak::text,'')    <> '0.91'                  then 'rg_album_peak='||rg_album_peak::text end) from t union all
  select (case when duration < 1.9 or duration > 2.1    then 'duration='||duration::text end)                                  from t union all
  select (case when coalesce(embed_art_path::text,'') = '' then 'embed_art_path=empty' end)                                    from t union all
  select (case when not exists (select 1 from t) then 'row-missing' end)
) x where m is not null
SQL
mism=$(dbqf "$WORK/tags.sql")
if [ -s "${WORK}/dbq.err" ]; then
	fail "track-a exact values" "sql error: $(head -1 "$WORK/dbq.err")"
elif [ -z "$mism" ]; then
	pass "track-a exact values (23 fields: tags, TMOO moods, replay gain, lyrics, ISRC, explicit, BPM, composer)"
else
	fail "track-a exact values" "$mism"
fi

# --- feat. split: track-k.mp3 ---
row=$(dbq "select a.name || '<' || mfa.role || '>' from media_file m join media_file_artists mfa on mfa.media_file_id=m.id join artist a on a.id=mfa.artist_id where m.path='$LIBB/album1/track-k.mp3' order by a.name")
want="Guest One<feat>
Test Artist<>"
if [ "$row" = "$want" ]; then
	pass "feat. split: 'Test Artist feat. Guest One' -> main + feat roles"
else
	fail "feat. split" "$row"
fi
a=$(dbq "select artist from media_file where path='$LIBB/album1/track-k.mp3'")
if [ "$a" = "Test Artist" ]; then
	pass "track artist = main artist ('Test Artist', not the feat. string)"
else
	fail "track artist" "$a"
fi

# --- compilation heuristic ---
row=$(dbq "select name || '/' || compilation::int::text || '/' || song_count::text from album order by name")
want="Album One/0/11
Album Two/0/2
Best Of/1/2"
if [ "$row" = "$want" ]; then
	pass "compilation: Best Of flagged (2 distinct track artists), others not"
else
	fail "compilation" "$row"
fi

# --- browse endpoints: exact expected JSON ---
LIBID=$(dbq "select id from library where path='$LIBB'")
TAID=$(dbq "select id from media_file where path='$LIBB/album1/track-a.flac'")
A1ID=$(dbq "select id from album where name='Album One'")
BOID=$(dbq "select id from album where name='Best Of'")
TAIDART=$(dbq "select id from artist where name='Test Artist'")

# 1. getMusicDirectory id="" -> library roots
got=$(api getMusicDirectory -d "id=" | jq -c '[.["subsonic-response"].directory.child[] | {id, title, isDir}]')
want="[{\"id\":\"$LIBB\",\"title\":\"library\",\"isDir\":true}]"
if [ "$got" = "$want" ]; then
	pass "getMusicDirectory roots (empty id = library roots)"
else
	fail "getMusicDirectory roots" "$got"
fi

# 2. getMusicDirectory at root -> 3 visible dirs (hidden skipped)
got=$(api getMusicDirectory -d "id=$LIBB" | jq -c '[.["subsonic-response"].directory.child[].title] | sort')
if [ "$got" = '["album1","album2","compilation"]' ]; then
	pass "getMusicDirectory root children (3 dirs, .hidden hidden)"
else
	fail "getMusicDirectory root children" "$got"
fi

# 3. getMusicDirectory album1 -> 11 tracks with exact values
b=$(api getMusicDirectory -d "id=$LIBB/album1")
n=$(printf '%s' "$b" | jq '.["subsonic-response"].directory.child | length')
if [ "$n" = "11" ]; then
	pass "getMusicDirectory album1: 11 children"
else
	fail "getMusicDirectory album1" "children=$n"
fi
got=$(printf '%s' "$b" | jq -c '.["subsonic-response"].directory.child[] | select(.title=="Track A") | {track, artist, album, year, genre, duration, samplingRate, channelCount, bitDepth, bpm, suffix, coverArt}')
want="{\"track\":1,\"artist\":\"Test Artist\",\"album\":\"Album One\",\"year\":2020,\"genre\":\"Ambient\",\"duration\":2,\"samplingRate\":44100,\"channelCount\":1,\"bitDepth\":16,\"bpm\":120,\"suffix\":\"flac\",\"coverArt\":\"mf-$TAID\"}"
if [ "$got" = "$want" ]; then
	pass "getMusicDirectory track-a: exact child fields"
else
	fail "getMusicDirectory track-a" "$got"
fi
got=$(printf '%s' "$b" | jq -r '.["subsonic-response"].directory.child[] | select(.title=="Track K") | .artist')
if [ "$got" = "Test Artist" ]; then
	pass "getMusicDirectory track-k: artist shows main artist"
else
	fail "getMusicDirectory track-k" "$got"
fi

# 4. getArtists -> exact index
got=$(api getArtists | jq -c '[.["subsonic-response"].artists.index[] | {n: .name, a: [.artist[].name]}]')
want='[{"n":"A","a":["Artist X","Artist Y"]},{"n":"G","a":["Guest One"]},{"n":"T","a":["Test Artist"]},{"n":"V","a":["Various Artists"]}]'
if [ "$got" = "$want" ]; then
	pass "getArtists: exact A/G/T/V index (incl. feat artist + VA)"
else
	fail "getArtists" "$got"
fi

# 5. getAlbum -> Album One + Best Of
got=$(api getAlbum -d "id=$A1ID" | jq -c '.["subsonic-response"].album | {name, artist, songCount, isCompilation, songs: [.song[].title] | sort}')
want="{\"name\":\"Album One\",\"artist\":\"Test Artist\",\"songCount\":11,\"isCompilation\":false,\"songs\":[\"Track A\",\"Track B\",\"Track C\",\"Track D\",\"Track E\",\"Track F\",\"Track G\",\"Track H\",\"Track I\",\"Track J\",\"Track K\"]}"
if [ "$got" = "$want" ]; then
	pass "getAlbum Album One: exact songs"
else
	fail "getAlbum Album One" "$got"
fi
got=$(api getAlbum -d "id=$BOID" | jq -c '.["subsonic-response"].album | {artist, isCompilation}')
if [ "$got" = '{"artist":"Various Artists","isCompilation":true}' ]; then
	pass "getAlbum Best Of: compilation, Various Artists"
else
	fail "getAlbum Best Of" "$got"
fi

# 6. getAlbumList2
got=$(api getAlbumList2 -d "type=alphabeticalbyname" | jq -c '[.["subsonic-response"].albumList2.album[].name]')
if [ "$got" = '["Album One","Album Two","Best Of"]' ]; then
	pass "getAlbumList2 alphabeticalbyname: exact 3 albums"
else
	fail "getAlbumList2" "$got"
fi

# 7. getSong
got=$(api getSong -d "id=$TAID" | jq -c '.["subsonic-response"].song | {title, album, artist, duration}')
if [ "$got" = '{"title":"Track A","album":"Album One","artist":"Test Artist","duration":2}' ]; then
	pass "getSong: exact values"
else
	fail "getSong" "$got"
fi

# 8. search2 / search3 (FTS -> tsvector/GIN on Postgres)
n=$(api search2 -d "q=Track" | jq '.["subsonic-response"].searchResult2.song | length')
if [ "$n" = "15" ]; then
	pass "search2 query=Track: 15 songs (tsvector FTS)"
else
	fail "search2" "songs=$n"
fi
n=$(api search3 -d "q=Track" -d "count=30" | jq '.["subsonic-response"].searchResult3.song | length')
if [ "$n" = "15" ]; then
	pass "search3 query=Track: 15 songs (tsvector FTS)"
else
	fail "search3" "songs=$n"
fi

# 8b. core endpoint completion (delta v1.6): similar songs + search v1
# (reuses TAIDART = 'Test Artist' artist id, set before phase B browse)

# 8b-1. getSimilarSongs2: 13 songs, all tier-1 (own artist), no dupes
got=$(api getSimilarSongs2 -d "id=$TAIDART" | jq -c --arg id "$TAIDART" '.["subsonic-response"].similarSongs2.song | [length, (map(.artistId) | unique == [$id]), (map(.id) | unique | length)]')
if [ "$got" = '[13,true,13]' ]; then
	pass "getSimilarSongs2: 13 songs, all tier-1 own-artist, no dupes"
else
	fail "getSimilarSongs2" "$got"
fi

# 8b-2. getSimilarSongs2: deterministic + count=5 is a prefix (tier order)
full=$(api getSimilarSongs2 -d "id=$TAIDART" | jq -c '.["subsonic-response"].similarSongs2.song | [.[].id]')
again=$(api getSimilarSongs2 -d "id=$TAIDART" | jq -c '.["subsonic-response"].similarSongs2.song | [.[].id]')
cut=$(api getSimilarSongs2 -d "id=$TAIDART" -d "count=5" | jq -c '.["subsonic-response"].similarSongs2.song | [.[].id]')
want=$(printf '%s' "$full" | jq -c '.[0:5]')
if [ "$full" = "$again" ] && [ "$full" != "[]" ] && [ "$cut" = "$want" ]; then
	pass "getSimilarSongs2: deterministic, count=5 is a prefix (tier order kept)"
else
	fail "getSimilarSongs2 deterministic" "full=${#full} again=${#again} cut=$cut want=$want"
fi

# 8b-3. getSimilarSongs2 unknown id -> error 70
got=$(api getSimilarSongs2 -d "id=zzz" | jq -c '.["subsonic-response"] | {status, code: .error.code}')
if [ "$got" = '{"status":"failed","code":70}' ]; then
	pass "getSimilarSongs2 unknown id: error 70"
else
	fail "getSimilarSongs2 70" "$got"
fi

# 8b-4. getSimilarSongs v1 (delta v1.32, Dinosonic port): the whole
# visible pool minus the anchor (15 - 1 = 14), anchor excluded, no dupes
TID=$(printf '%s' "$full" | jq -r '.[0]')
got=$(api getSimilarSongs -d "id=$TID" | jq -c --arg id "$TID" '.["subsonic-response"].similarSongs.song | [length, (map(.id) | index($id)), (map(.id) | unique | length)]')
if [ "$got" = '[14,null,14]' ]; then
	pass "getSimilarSongs: 14 songs (pool - anchor), anchor excluded, no dupes"
else
	fail "getSimilarSongs" "$got"
fi

# 8b-4b. getSimilarSongs v1: deterministic + count=5 is a prefix
fullv1=$(api getSimilarSongs -d "id=$TID" | jq -c '.["subsonic-response"].similarSongs.song | [.[].id]')
againv1=$(api getSimilarSongs -d "id=$TID" | jq -c '.["subsonic-response"].similarSongs.song | [.[].id]')
cutv1=$(api getSimilarSongs -d "id=$TID" -d "count=5" | jq -c '.["subsonic-response"].similarSongs.song | [.[].id]')
wantv1=$(printf '%s' "$fullv1" | jq -c '.[0:5]')
if [ "$fullv1" = "$againv1" ] && [ "$fullv1" != "[]" ] && [ "$cutv1" = "$wantv1" ]; then
	pass "getSimilarSongs: deterministic, count=5 is a prefix"
else
	fail "getSimilarSongs deterministic" "full=${#fullv1} again=${#againv1} cut=$cutv1 want=$wantv1"
fi

# 8b-4d. getSimilarSongs with an ARTIST id (delta v1.32, OpenSubsonic
# note: tag-organizing servers accept artist ids in v1) -> must return
# exactly what getSimilarSongs2 returns for the same id
v1a=$(api getSimilarSongs -d "id=$TAIDART" | jq -c '.["subsonic-response"].similarSongs.song | [.[].id]')
v2a=$(api getSimilarSongs2 -d "id=$TAIDART" | jq -c '.["subsonic-response"].similarSongs2.song | [.[].id]')
if [ "$v1a" = "$v2a" ] && [ "$v1a" != "[]" ]; then
	pass "getSimilarSongs artist id: identical to getSimilarSongs2"
else
	fail "getSimilarSongs artist id" "v1=${#v1a} v2=${#v2a}"
fi

# 8b-4e. getSimilarSongs2 with a SONG id (delta v1.32; some clients
# don't follow the spec) -> must equal getSimilarSongs for the same id
v2s=$(api getSimilarSongs2 -d "id=$TID" | jq -c '.["subsonic-response"].similarSongs2.song | [.[].id]')
if [ "$v2s" = "$fullv1" ] && [ "$v2s" != "[]" ]; then
	pass "getSimilarSongs2 song id: identical to getSimilarSongs"
else
	fail "getSimilarSongs2 song id" "v2s=${#v2s} v1=${#fullv1}"
fi

# 8b-4c. getTopSongs (delta v1.32 fallback chain, Last.fm off): no
# scrobbles -> album/disc/track order (never empty); unknown artist ->
# 70; no artist -> the user's play history (none yet -> empty)
got=$(api getTopSongs -d "artist=Test%20Artist" | jq -c '.["subsonic-response"].topSongs.song | [.[].title]')
if [ "$got" = '["Track A","Track B","Track C","Track D","Track E","Track F","Track G","Track H","Track I","Track J","Track K","Track A","Track B"]' ]; then
	pass "getTopSongs artist, no scrobbles: album/disc/track order (14)"
else
	fail "getTopSongs album order" "$got"
fi
got=$(api getTopSongs -d "artist=Artist%20X" | jq -c '.["subsonic-response"].topSongs.song | [.[].title]')
[ "$got" = '["Track X"]' ] && pass "getTopSongs Artist X: 1 song" || fail "getTopSongs Artist X" "$got"
got=$(api getTopSongs -d "artist=No%20Such%20Artist" | jq -c '.["subsonic-response"] | {status, code: .error.code}')
if [ "$got" = '{"status":"failed","code":70}' ]; then
	pass "getTopSongs unknown artist: error 70"
else
	fail "getTopSongs unknown artist" "$got"
fi
got=$(api getTopSongs | jq -c '.["subsonic-response"].topSongs.song | length')
[ "$got" = "0" ] && pass "getTopSongs no artist, no scrobbles: empty" || fail "getTopSongs no scrobbles" "$got"

# 8b-5. search v1: per-section routing (title / album / any / empty)
ok=1
got=$(api search -d "title=Track" | jq -c '.["subsonic-response"].searchResult | [(.artist // [] | length), (.album // [] | length), (.song // [] | length)]')
[ "$got" = '[0,0,15]' ] || { ok=0; fail "search v1 title=Track" "$got"; }
got=$(api search -d "album=Album" | jq -c '.["subsonic-response"].searchResult | [(.artist // [] | length), (.album // [] | length), (.song // [] | length)]')
[ "$got" = '[0,2,0]' ] || { ok=0; fail "search v1 album=Album" "$got"; }
got=$(api search -d "any=Test" | jq -c '.["subsonic-response"].searchResult | [(.artist // [] | length), (.album // [] | length), (.song // [] | length)]')
[ "$got" = '[1,2,13]' ] || { ok=0; fail "search v1 any=Test" "$got"; }
got=$(api search | jq -c '.["subsonic-response"] | [.status, (.searchResult.artist // [] | length), (.searchResult.album // [] | length), (.searchResult.song // [] | length)]')
[ "$got" = '["ok",0,0,0]' ] || { ok=0; fail "search v1 no params" "$got"; }
[ "$ok" = "1" ] && pass "search v1: per-section routing (title/album/any/empty)"

# 9. getGenres
got=$(api getGenres | jq -c '[.["subsonic-response"].genres.genre[] | {value, songCount}] | sort_by(.value)')
if [ "$got" = '[{"value":"Ambient","songCount":1},{"value":"Rock","songCount":1}]' ]; then
	pass "getGenres: exact Ambient/Rock"
else
	fail "getGenres" "$got"
fi

# 10. getIndexes (with and without musicFolderId)
got=$(api getIndexes -d "musicFolderId=$LIBID" | jq -c '[.["subsonic-response"].indexes.child[] | {title, isDir}]')
if [ "$got" = "[{\"title\":\"library\",\"isDir\":true}]" ]; then
	pass "getIndexes (musicFolderId): root folder"
else
	fail "getIndexes" "$got"
fi
got=$(api getIndexes | jq -c '[.["subsonic-response"].indexes.child[] | {title, isDir}]')
if [ "$got" = "[{\"title\":\"library\",\"isDir\":true}]" ]; then
	pass "getIndexes (no musicFolderId): falls back to accessible libraries"
else
	fail "getIndexes no-folder" "$got"
fi

# --- stream / download / cover art ---
SZ=$(stat -c %s "$LIBB/album1/track-a.flac")
out=$(curl -sS -w '%{http_code} %{size_download} %{content_type}' \
	--get "$URL/rest/stream.view" -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" \
	-d "id=$TAID" -o "$WORK/stream.bin")
if [ "$out" = "200 $SZ audio/x-flac" ]; then
	pass "stream: 200, full file ($SZ bytes), audio/x-flac"
else
	fail "stream" "$out"
fi
curl -sS -D "$WORK/r.hdr" -o "$WORK/r100.bin" -H 'Range: bytes=0-99' \
	--get "$URL/rest/stream.view" -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" -d "id=$TAID"
code=$(head -1 "$WORK/r.hdr" | awk '{print $2}')
sz100=$(wc -c < "$WORK/r100.bin" | tr -d ' ')
head -c 100 "$LIBB/album1/track-a.flac" > "$WORK/want100.bin"
if [ "$code" = "206" ] && [ "$sz100" = "100" ] && grep -q "Content-Range: bytes 0-99/$SZ" "$WORK/r.hdr" \
	&& cmp -s "$WORK/want100.bin" "$WORK/r100.bin"; then
	pass "stream Range bytes=0-99: 206 + Content-Range + exact 100 bytes"
else
	fail "stream Range" "code=$code size=$sz100"
fi
dd if="$LIBB/album1/track-a.flac" bs=1 skip=100 count=100 2>/dev/null > "$WORK/want100b.bin"

out=$(curl -sS -D "$WORK/d.hdr" -w '%{http_code} %{size_download}' \
	--get "$URL/rest/download.view" -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" \
	-d "id=$TAID" -o "$WORK/dl.bin")
if [ "$out" = "200 $SZ" ] && grep -qi 'Content-Disposition: *attachment; filename="track-a.flac"' "$WORK/d.hdr"; then
	pass "download: 200 + Content-Disposition attachment; filename=\"track-a.flac\""
else
	fail "download" "$out / $(grep -i content-disposition "$WORK/d.hdr")"
fi
curl -sS -D "$WORK/dr.hdr" -o "$WORK/dr100.bin" -H 'Range: bytes=100-199' \
	--get "$URL/rest/download.view" -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" -d "id=$TAID"
code=$(head -1 "$WORK/dr.hdr" | awk '{print $2}')
szb=$(wc -c < "$WORK/dr100.bin" | tr -d ' ')
if [ "$code" = "206" ] && [ "$szb" = "100" ] && cmp -s "$WORK/want100b.bin" "$WORK/dr100.bin"; then
	pass "download Range bytes=100-199: 206 + exact bytes"
else
	fail "download Range" "code=$code size=$szb"
fi

cover_ok=1
for ref in "mf-$TAID" "al-$A1ID" "ar-$TAIDART"; do
	curl -sS -o "$WORK/cover.bin" -w '%{http_code} %{content_type}' \
		--get "$URL/rest/getCoverArt.view" -d "c=$C" -d "v=$V" -d "u=$U" -d "p=$P" -d "f=json" \
		-d "id=$ref" > "$WORK/cover.out"
	line=$(cat "$WORK/cover.out")
	if [ "$line" = "200 image/png" ] && cmp -s "$FIX/cover.png" "$WORK/cover.bin"; then
		pass "getCoverArt $ref: 200 image/png, bytes == fixture art"
	else
		fail "getCoverArt $ref" "$line / $(cmp "$FIX/cover.png" "$WORK/cover.bin" 2>&1)"
		cover_ok=0
	fi
done

# --- rescan idempotency: stable IDs, same rows ---
snap1=$(dbq "select id || ' ' || path from media_file order by id")
api startScan >/dev/null 2>&1
if wait_done 60; then
	snap2=$(dbq "select id || ' ' || path from media_file order by id")
	if [ "$snap1" = "$snap2" ]; then
		pass "rescan idempotent: 15 stable track IDs, rows unchanged"
	else
		fail "rescan idempotent" "id/path set changed"
	fi
else
	fail "rescan" "timed out: $LAST_ST"
fi
stop_server
if [ "$SRV_EXIT" = "0" ]; then
	pass "graceful SIGTERM (exit 0)"
else
	fail "graceful SIGTERM" "exit $SRV_EXIT"
fi

# =====================================================================
# Phase C — delete files -> rescan -> rows + FTS gone
# =====================================================================
echo ""
echo "== phase C: deletion detection + FTS cleanup =="

rm -rf "$LIBB/album2"
start_server "$DB" "$LIBB" "$WORK/srv-c1.log"
wait_ping || fail "phase C boot" "ping timeout"
api startScan >/dev/null 2>&1
if wait_done 60; then
	pass "rescan after deletion completed"
else
	fail "rescan after deletion" "timed out: $LAST_ST"
fi
row=$(dbq "select (select count(*) from media_file)::text || '/' || (select count(*) from scan_file)::text || '/' || (select count(*) from album)::text")
if [ "$row" = "13/18/2" ]; then
	pass "rows removed: 13 tracks / 18 manifest rows / 2 albums"
else
	fail "rows removed" "$row want=13/18/2"
fi
n=$(dbq "select count(*) from album where name='Album Two'")
if [ "$n" = "0" ]; then
	pass "orphan album 'Album Two' deleted"
else
	fail "orphan album" "$n rows remain"
fi
n=$(api search3 -d "q=Two" -d "count=10" | jq '.["subsonic-response"].searchResult3.album // [] | length')
if [ "$n" = "0" ]; then
	pass "FTS: 'Album Two' no longer searchable"
else
	fail "FTS after deletion" "still $n album hits for 'Two'"
fi
n=$(api search3 -d "q=Track" -d "count=30" | jq '.["subsonic-response"].searchResult3.song | length')
if [ "$n" = "13" ]; then
	pass "FTS: remaining 13 songs still searchable"
else
	fail "FTS survivors" "songs=$n want=13"
fi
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
echo "m1-pass-pg: $PASS_COUNT passed, $FAIL_COUNT failed"
if [ "$FAIL_COUNT" -eq 0 ]; then
	echo "m1-pass-pg: PASS"
	exit 0
fi
echo "m1-pass-pg: FAIL"
exit 1
