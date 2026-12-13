#!/bin/sh
# Onzoku M0 manual pass — the complete owner checklist in one script.
#
# Covers every item of the locked M0 slice manual checklist
# (docs/milestones/m0-foundation.md + m0-handoff.md):
#   1. fresh boot (defaults, data dir layout, structured logs)
#   2. config system: defaults, flags, env, file, full precedence,
#      implicit config.json, validation failures, --help
#   3. conformance core + sweep (all 81 routes)
#   4. auth modes positive (password, enc:hex, token+salt)
#   5. graceful shutdown + restart integrity (no re-migration)
#   6. master-key persistence semantics (same key vs random key)
#   7. SIGKILL recovery (hard kill, DB integrity)
#   8. CLI edge cases (--help, port already in use)
#
# Usage (from the repo root, with dist/onzoku built — `make build`):
#   sh docs/conformance/manual-pass.sh
#
# The script uses its own throwaway data dirs and ports 4100-4960;
# make sure nothing else is listening on those. --keep retains the
# temp data dirs for inspection.

set -u

# Serialize conformance runs: at boot some harnesses kill every `onzoku`
# process (pkill -x onzoku), so two runs started at once SIGTERM each
# other's in-flight server (seen 2026-11-13: m5-pass-pg lost 21/47
# checks after a sibling harness killed its server 23 s in). flock
# blocks until the previous run has finished.
exec 200>/tmp/opencode/onzoku-conformance.lock
flock 200

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
ROOT=$(CDPATH= cd -- "$SCRIPT_DIR/../.." && pwd)
BIN="$ROOT/dist/onzoku"
KEEP=0
[ "${1:-}" = "--keep" ] && KEEP=1

TMP=$(mktemp -d /tmp/onzoku-manual-XXXXXX)
PASS=0
FAIL=0
PIDS=""

# Run every server from the throwaway workdir, so an implicit config.json
# in the caller's CWD can't leak into tests that assume defaults.
cd "$TMP"

pass() { PASS=$((PASS + 1)); echo "PASS  $1"; }
fail() { FAIL=$((FAIL + 1)); echo "FAIL  $1  ${2:-}"; }
section() { echo; echo "=== $1 ==="; }

cleanup() {
	for p in $PIDS; do
		case " $REAPED " in *" $p "*) continue ;; esac
		kill "$p" 2>/dev/null
		wait "$p" 2>/dev/null
	done
	[ "$KEEP" = 1 ] || rm -rf "$TMP"
}
trap cleanup INT TERM EXIT

http_json() { # url -> body, http code on last line
	curl -s -w '\n%{http_code}' --get "$1"
}
jcode() { printf '%s' "$1" | jq -r '."subsonic-response".error.code // "missing"' 2>/dev/null; }
jstatus() { printf '%s' "$1" | jq -r '."subsonic-response".status // "missing"' 2>/dev/null; }

# boot <name> <port> <datadir> [binary args...]
# Starts the server, waits until ping with default creds succeeds.
boot() {
	NAME=$1; PORT=$2; DATA=$3; shift 3
	mkdir -p "$DATA"
	"$BIN" --data "$DATA" "$@" >"$DATA/boot.log" 2>&1 &
	PID=$!
	PIDS="$PIDS $PID"
	i=0
	while [ "$i" -lt 80 ]; do
		if ! kill -0 "$PID" 2>/dev/null; then
			echo "      (boot died: $NAME — last lines:)"
			tail -3 "$DATA/boot.log" | sed 's/^/      /'
			return 1
		fi
		if curl -sf -o /dev/null "http://127.0.0.1:$PORT/rest/ping.view?c=mp&v=1.16.1&u=admin&p=password&f=json"; then
			return 0
		fi
		i=$((i + 1)); sleep 0.25
	done
	echo "      (boot timed out: $NAME — port $PORT already in use?)"
	return 1
}

# expect_boot <name> <port> <datadir> <want-port-in-log-or-empty> [binary args...]
# Pass an empty want-port when the log level suppresses the INFO "starting" line.
expect_boot() {
	NAME=$1; PORT=$2; DATA=$3; WANT=$4; shift 4
	if boot "$NAME" "$PORT" "$DATA" "$@"; then
		pass "$NAME: listening on $PORT"
		if [ -n "$WANT" ] && ! grep -q "port=$WANT" "$DATA/logs/onzoku.log"; then
			fail "$NAME: resolved config port" "log lacks port=$WANT"
		fi
		return 0
	fi
	fail "$NAME: boot on $PORT"
	return 1
}

ping_json() { # port -> json body of ping
	curl -s "http://127.0.0.1:$1/rest/ping.view?c=mp&v=1.16.1&u=admin&p=password&f=json"
}

first_pid() { echo "$PIDS" | awk '{print $1}'; }
last_pid()  { echo "$PIDS" | awk '{print $NF}'; }

# wait_http <port> — succeeds as soon as the server answers ANY HTTP
# response (used when auth is expected to FAIL, so boot()'s ping can't
# detect readiness).
wait_http() {
	i=0
	while [ "$i" -lt 80 ]; do
		if curl -s -o /dev/null "http://127.0.0.1:$1/rest/ping.view?c=mp&v=1.16.1&u=admin&p=x&f=json"; then
			return 0
		fi
		i=$((i + 1)); sleep 0.25
	done
	return 1
}

# reap <pid> — stop, wait, and mark reaped so cleanup doesn't double-wait.
REAPED=""
reap() {
	kill -TERM "$1" 2>/dev/null
	wait "$1" 2>/dev/null
	REAPED="$REAPED $1"
}

if [ ! -x "$BIN" ]; then
	echo "binary not found: $BIN"
	echo "build it first:  make build   (or: go build -tags sqlite_fts5 -o dist/onzoku ./cmd/main)"
	exit 2
fi

echo "Onzoku M0 manual pass"
echo "binary: $BIN"
echo "workdir: $TMP"

# ---------------------------------------------------------------- 1. boot
section "1. fresh boot (empty data dir, defaults)"
D1="$TMP/data1"
expect_boot "fresh-boot" 4100 "$D1" 4100 || exit 1

for f in onzoku.db logs/onzoku.log transcode; do
	if [ -e "$D1/$f" ]; then pass "created data dir: $f"; else fail "data dir layout" "$f missing"; fi
done
LOG="$D1/logs/onzoku.log"
if grep -q '^time=.*level=INFO msg="opening database" component=server' "$LOG"; then
	pass "structured log format (time=/level=/component=/msg=) in $LOG"
else
	fail "structured log format" "log line shape not found in $LOG"
fi
if grep -q 'created default admin user' "$LOG"; then
	pass "default admin user created + warning logged"
else
	fail "default admin" "no admin-creation warning in log"
fi
OUT=$(http_json "http://127.0.0.1:4100/rest/ping.view?c=mp&v=1.16.1&u=admin&p=password")
if printf '%s' "$OUT" | grep -q 'status="ok"'; then pass "ping default format = XML"; else fail "ping XML" "$OUT"; fi
OUT=$(http_json "http://127.0.0.1:4100/rest/ping.view?c=mp&v=1.16.1&u=admin&p=wrong&f=json")
[ "$(jcode "$OUT")" = "40" ] && pass "wrong password -> 40" || fail "wrong password" "got $(jcode "$OUT")"

# ---------------------------------------------------------------- 2. config
section "2. config system (defaults < file < env < flags)"

expect_boot "flags" 4200 "$TMP/data2" 4200 --port 4200

export ONZOKU_PORT=4300
expect_boot "env" 4300 "$TMP/data3" 4300
unset ONZOKU_PORT

cat > "$TMP/cfg.json" <<'EOF'
{ "server": { "port": 4400 } }
EOF
expect_boot "file" 4400 "$TMP/data4" 4400 --config "$TMP/cfg.json"

# log level via config file (separate boot; INFO suppressed at warn)
cat > "$TMP/cfg-warn.json" <<'EOF'
{ "logging": { "level": "warn" } }
EOF
expect_boot "file-warn" 4800 "$TMP/data8" "" --config "$TMP/cfg-warn.json" --port 4800
if grep -q 'level=WARN' "$TMP/data8/logs/onzoku.log" && ! grep -q 'level=INFO' "$TMP/data8/logs/onzoku.log"; then
	pass "file: log level warn applied (INFO lines suppressed)"
else
	fail "file log level" "expected warn-only lines in data8 log"
fi

# precedence: file(4400) < env(4500)
export ONZOKU_PORT=4500
expect_boot "env-beats-file" 4500 "$TMP/data5" 4500 --config "$TMP/cfg.json"
# precedence: file(4400) < env(4500) < flag(4600)
expect_boot "flag-beats-env-beats-file" 4600 "$TMP/data6" 4600 --config "$TMP/cfg.json" --port 4600
unset ONZOKU_PORT

# implicit config.json in CWD (no --config given), port 4700
mkdir -p "$TMP/cwdtest"
echo '{ "server": { "port": 4700 } }' > "$TMP/cwdtest/config.json"
( cd "$TMP/cwdtest" && expect_boot "implicit-config.json" 4700 "$TMP/data7" 4700; \
  echo "$PID" > "$TMP/implicit.pid" ) > "$TMP/implicit.out" 2>&1
if grep -q '^PASS' "$TMP/implicit.out"; then
	pass "implicit config.json in CWD (no --config flag) -> port 4700"
else
	fail "implicit config.json" "$(cat "$TMP/implicit.out")"
fi
[ -f "$TMP/implicit.pid" ] && PIDS="$PIDS $(cat "$TMP/implicit.pid")"

# validation failures: clean non-zero exit + error message, no panic
vfail() { # name, expected substring, [binary args...]
	NAME=$1; SUB=$2; shift 2
	OUT=$(cd "$TMP" && "$BIN" --data "$TMP/vdata" "$@" 2>&1)
	if [ $? -eq 0 ]; then
		fail "$NAME" "expected failure, exited 0"
		return
	fi
	if printf '%s' "$OUT" | grep -qi "$SUB" && ! printf '%s' "$OUT" | grep -q 'panic'; then
		pass "$NAME: clean error"
	else
		fail "$NAME" "output: $OUT"
	fi
}
export ONZOKU_PORT=70000
vfail "validation: bad port" "port"
unset ONZOKU_PORT
export ONZOKU_LOG_LEVEL=verbose
vfail "validation: bad log level" "log level"
unset ONZOKU_LOG_LEVEL
export ONZOKU_MASTER_KEY=short-key
vfail "validation: bad master key size" "master key"
unset ONZOKU_MASTER_KEY
vfail "validation: missing explicit --config" "config file" --config /nonexistent/onzoku-config.json

section "3. conformance (core + full route sweep) on port 4100"
if (cd "$ROOT" && ONZOKU_URL=http://127.0.0.1:4100 sh docs/conformance/conformance.sh all) > "$TMP/conformance.out" 2>&1; then
	pass "conformance all: $(tail -1 "$TMP/conformance.out")"
else
	fail "conformance" "see $TMP/conformance.out (kept even without --keep if it fails)"
	grep '^FAIL' "$TMP/conformance.out" | head -10
fi

section "4. auth modes (positive, once each) on port 4100"
B="http://127.0.0.1:4100/rest/ping.view?v=1.16.1&c=mp&f=json"
OUT=$(curl -s "$B&u=admin&p=password")
[ "$(jstatus "$OUT")" = "ok" ] && pass "password auth" || fail "password auth" "$OUT"
OUT=$(curl -s "$B&u=admin&p=enc:70617373776f7264")
[ "$(jstatus "$OUT")" = "ok" ] && pass "enc: hex password auth" || fail "enc: auth" "$OUT"
S=salt42
T=$(printf 'password%s' "$S" | md5sum | cut -d' ' -f1)
OUT=$(curl -s "$B&u=admin&t=$T&s=$S")
[ "$(jstatus "$OUT")" = "ok" ] && pass "token+salt auth (MD5)" || fail "token+salt auth" "$OUT"

section "5. graceful shutdown + restart integrity"
MAIN_PID=$(echo "$PIDS" | awk '{print $1}')
kill -TERM "$MAIN_PID"; wait "$MAIN_PID" 2>/dev/null; CODE=$?
[ "$CODE" = "0" ] && pass "SIGTERM -> exit 0" || fail "SIGTERM exit code" "$CODE"
if grep -q 'msg="shutdown complete"' "$LOG"; then
	pass "shutdown sequence logged (signal -> pause scan -> complete)"
else
	fail "shutdown log" "no 'shutdown complete' line"
fi
LINES=$(wc -l < "$LOG")
if boot "restart" 4100 "$D1"; then
	pass "restart: ping OK on same data dir"
	if tail -n "+$((LINES + 1))" "$LOG" | grep -q 'applying migration'; then
		fail "restart" "migrations re-applied on restart"
	else
		pass "restart: no re-migration (schema intact)"
	fi
	NEWPID=$(echo "$PIDS" | awk '{print $NF}')
	kill -TERM "$NEWPID"; wait "$NEWPID" 2>/dev/null
	[ $? = 0 ] && pass "second SIGTERM -> exit 0" || fail "second SIGTERM" "non-zero exit"
else
	fail "restart boot"
fi

# ------------------------------------------------ 6. master key
section "6. master-key persistence semantics"
MKD="$TMP/data-mk"
export ONZOKU_MASTER_KEY=0123456789abcdef0123456789abcdef
if boot "mk-fixed-key" 4900 "$MKD" --port 4900; then
	pass "mk: boot with fixed master key"
	OUT=$(curl -s "http://127.0.0.1:4900/rest/changePassword.view?c=mp&v=1.16.1&u=admin&p=password&username=admin&password=newpass&f=json")
	if [ "$(jstatus "$OUT")" = "ok" ]; then
		pass "mk: changePassword accepted"
	else
		fail "mk: changePassword" "$OUT"
	fi
	OUT=$(curl -s "http://127.0.0.1:4900/rest/ping.view?c=mp&v=1.16.1&u=admin&p=newpass&f=json")
	[ "$(jstatus "$OUT")" = "ok" ] && pass "mk: new password works" || fail "mk: new password" "$OUT"
	OUT=$(curl -s "http://127.0.0.1:4900/rest/ping.view?c=mp&v=1.16.1&u=admin&p=password&f=json")
	[ "$(jcode "$OUT")" = "40" ] && pass "mk: old password rejected" || fail "mk: old password" "$OUT"
	reap "$PID"
else
	fail "mk: boot with fixed master key"
fi

# same key -> the changed password must survive restart
if boot "mk-same-key" 4900 "$MKD" --port 4900; then
	OUT=$(curl -s "http://127.0.0.1:4900/rest/ping.view?c=mp&v=1.16.1&u=admin&p=newpass&f=json")
	if [ "$(jstatus "$OUT")" = "ok" ]; then
		pass "mk: same key -> password survives restart"
	else
		fail "mk: same-key restart" "$OUT"
	fi
	reap "$PID"
else
	fail "mk: same-key restart boot"
fi

# no key -> random per-boot key -> password must NOT survive
unset ONZOKU_MASTER_KEY
"$BIN" --data "$MKD" --port 4900 >"$MKD/boot3.log" 2>&1 &
PID=$!
PIDS="$PIDS $PID"
if wait_http 4900; then
	OUT=$(curl -s "http://127.0.0.1:4900/rest/ping.view?c=mp&v=1.16.1&u=admin&p=newpass&f=json")
	if [ "$(jcode "$OUT")" = "40" ]; then
		pass "mk: no key -> password does NOT survive (documented caveat)"
	else
		fail "mk: random-key restart" "expected 40, got: $OUT"
	fi
	reap "$PID"
else
	fail "mk: random-key restart boot"
fi

# ------------------------------------------------ 7. SIGKILL
section "7. SIGKILL recovery (hard kill, DB integrity)"
K9D="$TMP/data-k9"
export ONZOKU_MASTER_KEY=0123456789abcdef0123456789abcdef
if boot "k9" 4950 "$K9D" --port 4950; then
	kill -9 "$PID"; wait "$PID" 2>/dev/null; REAPED="$REAPED $PID"
	pass "k9: SIGKILL sent (no cleanup ran)"
	if boot "k9-restart" 4950 "$K9D" --port 4950; then
		pass "k9: restart after SIGKILL, ping OK"
		if grep -qi 'corrupt' "$K9D/logs/onzoku.log"; then
			fail "k9: DB integrity" "log mentions corruption"
		else
			pass "k9: no corruption in log"
		fi
		reap "$PID"
	else
		fail "k9: restart boot"
	fi
else
	fail "k9: initial boot"
fi
unset ONZOKU_MASTER_KEY

# ------------------------------------------------ 8. CLI edges
section "8. CLI edge cases"
HELP_OUT=$("$BIN" --help 2>&1); HELP_CODE=$?
if [ "$HELP_CODE" -le 2 ] \
	&& printf '%s' "$HELP_OUT" | grep -q -- '-config string' \
	&& printf '%s' "$HELP_OUT" | grep -q -- '-port int' \
	&& printf '%s' "$HELP_OUT" | grep -q -- '-data string' \
	&& printf '%s' "$HELP_OUT" | grep -q -- '-log-level string'; then
	pass "--help lists all flags"
else
	fail "--help" "exit=$HELP_CODE out=$HELP_OUT"
fi

# port already in use -> clean error + non-zero exit, no panic.
# Note: we can't use boot() here — busy-a still answers pings on the
# port, so we must watch busy-b's own process exit.
if boot "busy-a" 4960 "$TMP/data-busy" --port 4960; then
	mkdir -p "$TMP/data-busy2"
	"$BIN" --data "$TMP/data-busy2" --port 4960 >"$TMP/data-busy2/boot.log" 2>&1 &
	BPID=$!
	PIDS="$PIDS $BPID"
	i=0
	while [ "$i" -lt 40 ] && kill -0 "$BPID" 2>/dev/null; do i=$((i + 1)); sleep 0.25; done
	if kill -0 "$BPID" 2>/dev/null; then
		fail "port in use" "second server still running (bind did not fail)"
	else
		wait "$BPID" 2>/dev/null; RC=$?
		REAPED="$REAPED $BPID"
		if [ "$RC" -ne 0 ] && grep -qi 'in use' "$TMP/data-busy2/boot.log" \
			&& ! grep -q 'panic' "$TMP/data-busy2/boot.log"; then
			pass "port already in use: clean error, no panic"
		else
			fail "port in use" "rc=$RC log: $(tail -2 "$TMP/data-busy2/boot.log" | tr '\n' ' ')"
		fi
	fi
else
	fail "busy: initial boot on 4960"
fi

echo
echo "==================================================="
echo "M0 manual pass: $PASS passed, $FAIL failed"
echo "workdir kept at: $TMP (delete unless --keep was used)"
echo "==================================================="
[ "$FAIL" -eq 0 ] || exit 1
exit 0
