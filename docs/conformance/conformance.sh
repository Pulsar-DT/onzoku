#!/bin/sh
# Onzoku conformance harness v1 — M0 gate.
#
# Locked format: docs/milestones/m0-foundation.md §4.
# Implementation: POSIX shell + curl + jq (JSONP/XML via grep).
#
# Usage:
#   conformance.sh <core|sweep|all>
#
# Environment:
#   ONZOKU_URL    server base URL            (default http://localhost:4100)
#   ONZOKU_USER   username                   (default admin)
#   ONZOKU_PASS   password                   (default password)
#   ONZOKU_APIKEY api key for tokenInfo      (optional)
#
# Exit: 0 when every check passed, 1 otherwise.

set -u

# Serialize conformance runs: at boot some harnesses kill every `onzoku`
# process (pkill -x onzoku), so two runs started at once SIGTERM each
# other's in-flight server (seen 2026-11-13: m5-pass-pg lost 21/47
# checks after a sibling harness killed its server 23 s in). flock
# blocks until the previous run has finished.
LOCK_FILE="${TMPDIR:-/tmp}/onzoku-conformance.lock"
exec 200>"$LOCK_FILE"
flock 200

ONZOKU_URL="${ONZOKU_URL:-http://localhost:4100}"
ONZOKU_USER="${ONZOKU_USER:-admin}"
ONZOKU_PASS="${ONZOKU_PASS:-password}"
ONZOKU_APIKEY="${ONZOKU_APIKEY:-}"
V="1.16.1"
C="onzoku-conformance"

PASS_COUNT=0
FAIL_COUNT=0
NL='
'

pass() { PASS_COUNT=$((PASS_COUNT + 1)); echo "PASS  $1"; }
fail() { FAIL_COUNT=$((FAIL_COUNT + 1)); echo "FAIL  $1  $2"; }

# http <query> -> body on stdout, http status on fd 3
http() {
	curl -s -w '\n%{http_code}' --get "$ONZOKU_URL$1"
}

# json_status <body> -> "ok" / "failed" / "missing"
json_status() {
	printf '%s' "$1" | jq -r '."subsonic-response".status // "missing"' 2>/dev/null
}

json_code() {
	printf '%s' "$1" | jq -r '."subsonic-response".error.code // "missing"' 2>/dev/null
}

# check_envelope <name> <query> <want>   want: ok | 10 | 40 | 43 | 44 | 20
# Asserts: HTTP 200, well-formed subsonic-response envelope, and the
# requested outcome (ok status or exact error code) in BOTH formats.
check_envelope() {
	name=$1
	query=$2
	want=$3

	# --- XML
	out=$(http "${query}&f=xml")
	code=${out##*"$NL"}
	body=${out%"$NL"*}
	if [ "$code" != "200" ]; then
		fail "$name (xml)" "http $code"
		return
	fi
	case $body in
	*'<Response>'* | *'<Response '*)
		fail "$name (xml)" "unexpected <Response> root wrapper: $body"
		;;
	*)
		xml_root=$body
		case $xml_root in
		'<?xml '*'?>'*) xml_root=${xml_root#*"?>"} ;;
		esac
		while :; do
			case $xml_root in
			' '* | '	'* | "$NL"*) xml_root=${xml_root#?} ;;
			*) break ;;
			esac
		done
		case $xml_root in
		'<subsonic-response '*)
			case $want in
			ok)
				case $xml_root in
				'<subsonic-response '*'status="ok"'*) pass "$name (xml)" ;;
				*) fail "$name (xml)" "expected status=ok: $body" ;;
				esac
				;;
			*)
				case $xml_root in
				'<subsonic-response '*'status="failed"'*'>'*'code="'"$want"'"'*)
					pass "$name (xml)"
					;;
				*) fail "$name (xml)" "expected code=$want: $body" ;;
				esac
				;;
			esac
			;;
		*)
			fail "$name (xml)" "expected root <subsonic-response: $body"
			;;
		esac
		;;
	esac

	# --- JSON
	out=$(http "${query}&f=json")
	code=${out##*"$NL"}
	body=${out%"$NL"*}
	if [ "$code" != "200" ]; then
		fail "$name (json)" "http $code"
		return
	fi
	status=$(json_status "$body")
	if [ "$want" = "ok" ]; then
		if [ "$status" = "ok" ]; then
			pass "$name (json)"
		else
			fail "$name (json)" "expected status=ok: $body"
		fi
	else
		got=$(json_code "$body")
		if [ "$got" = "$want" ]; then
			pass "$name (json)"
		else
			fail "$name (json)" "expected code=$want got=$got: $body"
		fi
	fi
}

# check_jsonp <name> <query> — asserts the callback wrapper and a
# well-formed JSON payload inside it.
check_jsonp() {
	name=$1
	query=$2
	out=$(http "${query}&f=jsonp&callback=conform")
	code=${out##*"$NL"}
	body=${out%"$NL"*}
	case $body in
	"conform("*");")
		inner=${body#conform(}
		inner=${inner%);}
		status=$(json_status "$inner")
		if [ "$code" = "200" ] && [ -n "$status" ] && [ "$status" != "missing" ]; then
			pass "$name (jsonp)"
		else
			fail "$name (jsonp)" "wrapper ok but payload not parseable: $body"
		fi
		;;
	*)
		fail "$name (jsonp)" "expected callback wrapper, got: $body"
		;;
	esac
}

CRED="u=$ONZOKU_USER&p=$ONZOKU_PASS"

core() {
	echo "== conformance core: $ONZOKU_URL (user=$ONZOKU_USER) =="

	for ep in ping getLicense; do
		q="/rest/${ep}.view?c=$C&v=$V&$CRED"
		check_envelope "$ep" "$q" ok
		check_jsonp "$ep" "$q"
	done

	# tokenInfo requires an API key; without one it must return 44.
	if [ -n "$ONZOKU_APIKEY" ]; then
		q="/rest/tokenInfo.view?c=$C&v=$V&apiKey=$ONZOKU_APIKEY"
		check_envelope "tokenInfo" "$q" ok
		check_jsonp "tokenInfo" "$q"
	else
		q="/rest/tokenInfo.view?c=$C&v=$V&apiKey=no-such-key"
		check_envelope "tokenInfo (no key -> 44)" "$q" 44
		echo "NOTE  tokenInfo positive case skipped (set ONZOKU_APIKEY to enable)"
	fi

	# Error matrix — each asserted in XML and JSON by check_envelope.
	check_envelope "wrong password" "/rest/ping.view?c=$C&v=$V&u=$ONZOKU_USER&p=definitely-wrong" 40
	check_envelope "unknown user" "/rest/ping.view?c=$C&v=$V&u=nobody-here&p=x" 40
	check_envelope "missing credentials" "/rest/ping.view?c=$C&v=$V" 10
	check_envelope "unknown api key" "/rest/ping.view?c=$C&v=$V&apiKey=no-such-key" 44
	check_envelope "conflicting auth (u+p+apiKey)" "/rest/ping.view?c=$C&v=$V&$CRED&apiKey=x" 43
	check_envelope "client newer than server" "/rest/ping.view?c=$C&v=1.99.0&$CRED" 20
}

# Routes registered in internal/server/routes.go. startScan/getScanStatus
# are envelope-only at M0 ("registered, unverified").
ROUTES='
/rest/addChatMessage.view
/rest/changePassword.view
/rest/createBookmark.view
/rest/createInternetRadioStation.view
/rest/createPlaylist.view
/rest/createPodcastChannel.view
/rest/createShare.view
/rest/createUser.view
/rest/deleteBookmark.view
/rest/deleteInternetRadioStation.view
/rest/deletePlaylist.view
/rest/deletePodcastChannel.view
/rest/deletePodcastEpisode.view
/rest/deleteShare.view
/rest/deleteUser.view
/rest/downloadPodcastEpisode.view
/rest/download.view
/rest/getAlbumInfo2.view
/rest/getAlbumInfo.view
/rest/getAlbumList2.view
/rest/getAlbumList.view
/rest/getAlbum.view
/rest/getArtistInfo2.view
/rest/getArtistInfo.view
/rest/getArtists.view
/rest/getArtist.view
/rest/getAvatar.view
/rest/getBookmarks.view
/rest/getCaptions.view
/rest/getChatMessages.view
/rest/getCoverArt.view
/rest/getGenres.view
/rest/getIndexes.view
/rest/getInternetRadioStations.view
/rest/getLicense.view
/rest/getLyricProviders.view
/rest/getLyricsBySongId.view
/rest/getLyrics.view
/rest/getMusicDirectory.view
/rest/getMusicFolders.view
/rest/getNewestPodcasts.view
/rest/getNowPlaying.view
/rest/getOpenSubsonicExtensions.view
/rest/getPlaylists.view
/rest/getPlaylist.view
/rest/getPlayQueueByIndex.view
/rest/getPlayQueue.view
/rest/getPodcasts.view
/rest/getRandomSongs.view
/rest/getScanStatus.view
/rest/getShares.view
/rest/getSimilarSongs2.view
/rest/getSimilarSongs.view
/rest/getSongsByGenre.view
/rest/getSong.view
/rest/getStarred2.view
/rest/getStarred.view
/rest/getTopSongs.view
/rest/getTranscodeDecision.view
/rest/getUsers.view
/rest/getUser.view
/rest/getVideoInfo.view
/rest/getVideos.view
/rest/hls.m3u8
/rest/jukeboxControl.view
/rest/onzoku/getQuickPicks
/rest/onzoku/transcodeStats
/rest/ping.view
/rest/refreshPodcasts.view
/rest/savePlayQueueByIndex.view
/rest/savePlayQueue.view
/rest/scrobble.view
/rest/search2.view
/rest/search3.view
/rest/search.view
/rest/setRating.view
/rest/startScan.view
/rest/star.view
/rest/stream.view
/rest/tokenInfo.view
/rest/unstar.view
/rest/updateInternetRadioStation.view
/rest/updatePlaylist.view
/rest/updateShare.view
/rest/updateUser.view
/rest/upload.view
'

# check_route <route> <query> <mode>
# mode=auth:    any well-formed envelope is a pass (handlers legitimately
#               error on missing ids).
# mode=noauth:  envelope must be error 10/40, or ok for public routes.
check_route() {
	route=$1
	query=$2
	mode=$3
	name="sweep $route ($mode)"

	out=$(http "${query}&f=json")
	code=${out##*"$NL"}
	body=${out%"$NL"*}
	if [ "$code" != "200" ]; then
		fail "$name" "http $code"
		return
	fi
	status=$(json_status "$body")
	if [ "$status" = "missing" ]; then
		fail "$name" "no subsonic-response envelope: $body"
		return
	fi
	if [ "$mode" = "auth" ]; then
		pass "$name"
	else
		got=$(json_code "$body")
		case $status in
		ok)
			# Only getOpenSubsonicExtensions is public by design.
			case $route in
			/rest/getOpenSubsonicExtensions.view) pass "$name" ;;
			*) fail "$name" "expected auth error, got ok" ;;
			esac
			;;
		failed)
			case $got in
			10 | 40) pass "$name" ;;
			*) fail "$name" "expected code 10/40, got $got" ;;
			esac
			;;
		esac
	fi
}

sweep() {
	echo "== conformance sweep: $ONZOKU_URL =="
	for route in $ROUTES; do
		case $route in
		/rest/startScan.view | /rest/getScanStatus.view)
			check_route "$route" "${route}?c=$C&v=$V&$CRED" auth
			echo "NOTE  $route registered, unverified — content is M1"
			;;
		*)
			check_route "$route" "${route}?c=$C&v=$V&$CRED" auth
			;;
		esac
		check_route "$route" "${route}?c=$C&v=$V" noauth
	done
}

cmd=${1:-all}
case $cmd in
core) core ;;
sweep) sweep ;;
all) core; echo; sweep ;;
*)
	echo "usage: $0 <core|sweep|all>" >&2
	exit 2
	;;
esac

echo
echo "== conformance summary: $PASS_COUNT passed, $FAIL_COUNT failed =="
if [ "$FAIL_COUNT" -gt 0 ]; then
	exit 1
fi
exit 0
