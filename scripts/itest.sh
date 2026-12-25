#!/usr/bin/env bash
# Integration tests of OpenSI Health: the store against a real MySQL, the
# binary as real processes, and the journeys of a person through the site.
#
#   bash scripts/itest.sh                    everything
#   bash scripts/itest.sh -run TestBoot -v   extra arguments go to `go test`
#
# The tests that start a server mostly wait for its next minute, so eight run at
# a time whatever the number of CPUs (go test -parallel).
#
# Isolation, in one place:
#   - every database is named opensi_it_<pid of this script>_<n>; this script
#     and the tests create them, and the trap below drops whatever is left
#   - the MySQL address and login are read from configs/.env at run time, one
#     value at a time; the file is never sourced and nothing is written down.
#     The calling shell's DB_* and REDIS_* variables are not used at all
#   - the tests start every server under `env -i` from an empty directory, on
#     free ports picked at run time (see itest/harness_test.go)
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"

say() { printf '[itest] %s\n' "$*"; }
die() { printf '[itest] FAIL: %s\n' "$*" >&2; STATUS=1; exit 1; }

for tool in go mysql pgrep; do
	command -v "$tool" >/dev/null 2>&1 || die "$tool is not on PATH"
done

# envval prints one value from configs/.env.
envval() {
	local file="$ROOT/configs/.env" line
	[ -f "$file" ] || return 0
	line="$(grep -E "^[[:space:]]*$1=" "$file" | tail -n 1)" || return 0
	line="${line#*=}"
	line="${line%$'\r'}"
	line="${line%\"}"; line="${line#\"}"
	line="${line%\'}"; line="${line#\'}"
	printf '%s' "$line"
}

# OPENSI_IT_DB_* override the file (for CI); the shell's own DB_* never do.
IT_HOST="${OPENSI_IT_DB_HOST:-$(envval DB_HOST)}"; IT_HOST="${IT_HOST:-127.0.0.1}"
IT_PORT="${OPENSI_IT_DB_PORT:-$(envval DB_PORT)}"; IT_PORT="${IT_PORT:-3306}"
IT_USER="${OPENSI_IT_DB_USER:-$(envval DB_USER)}"; IT_USER="${IT_USER:-root}"
IT_PASSWORD="${OPENSI_IT_DB_PASSWORD:-$(envval DB_PASSWORD)}"
[ "$IT_HOST" = "localhost" ] && IT_HOST=127.0.0.1

PREFIX="opensi_it_$$"
[[ "$PREFIX" =~ ^opensi_it_[0-9]+$ ]] || die "refusing to use database prefix $PREFIX"
BASE_DB="${PREFIX}_0"

sql() { MYSQL_PWD="$IT_PASSWORD" mysql --protocol=TCP -h "$IT_HOST" -P "$IT_PORT" -u "$IT_USER" -N -B "$@"; }

# ours lists the databases of this run. The underscore is escaped: in LIKE it
# would otherwise match any character.
ours() { sql -e "SHOW DATABASES LIKE '${PREFIX//_/\\_}\\_%'" 2>/dev/null | grep -E "^${PREFIX}_[0-9]+$" || true; }

WORK="$(mktemp -d "${TMPDIR:-/tmp}/opensi-itest.XXXXXX")"
BIN="$WORK/opensi"
STATUS=1
DB_REACHED=0

cleanup() {
	trap - EXIT INT TERM

	# A test that was interrupted can leave a server behind. They all run from
	# this run's own copy of the binary, so the path identifies them.
	local pids
	pids="$(pgrep -f "^$BIN" 2>/dev/null || true)"
	if [ -n "$pids" ]; then
		say "teardown: stopping left-over processes: $(echo $pids)"
		kill -TERM $pids 2>/dev/null
		sleep 2
		kill -KILL $pids 2>/dev/null
	fi
	pids="$(pgrep -f "^$BIN" 2>/dev/null || true)"
	if [ -n "$pids" ]; then
		say "teardown: processes STILL RUNNING: $(echo $pids)"; STATUS=1
	else
		say "teardown: no process of this run is left"
	fi

	if [ "$DB_REACHED" = 1 ]; then
		local db left
		for db in $(ours); do
			sql -e "DROP DATABASE IF EXISTS \`$db\`" 2>/dev/null
		done
		left="$(ours)"
		if [ -n "$left" ]; then
			say "teardown: databases STILL THERE: $(echo $left)"; STATUS=1
		else
			say "teardown: no ${PREFIX}_* database is left"
		fi
	fi

	if [ "$STATUS" = 0 ]; then
		rm -rf "$WORK"
	else
		rm -f "$BIN"
		say "kept for the post-mortem: $WORK"
	fi

	exit "$STATUS"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# Another change may leave the tree uncompilable for a moment; that is not
# this test's failure, so the build is tried again for a few minutes.
say "building ./cmd/opensi"
built=0
for attempt in 1 2 3 4 5 6; do
	if (cd "$ROOT" && CGO_ENABLED=0 go build -trimpath -o "$BIN" ./cmd/opensi) 2>"$WORK/build.err"; then
		built=1; break
	fi
	[ "$attempt" = 6 ] && break
	say "build failed (attempt $attempt), retrying in 30s:"; sed 's/^/    /' "$WORK/build.err" | head -n 6
	sleep 30
done
[ "$built" = 1 ] || { cat "$WORK/build.err" >&2; die "the module does not build"; }

sql -e "SELECT 1" >/dev/null 2>"$WORK/db.err" || { cat "$WORK/db.err" >&2; die "cannot reach MySQL at $IT_HOST:$IT_PORT as $IT_USER"; }
DB_REACHED=1

# The base database is migrated by the binary itself, the way `make migrate`
# does it. The store tests compare their own schema against it.
sql -e "CREATE DATABASE \`$BASE_DB\` CHARACTER SET utf8mb4" || die "cannot create database $BASE_DB"
say "database prefix $PREFIX on $IT_HOST:$IT_PORT"

mkdir -p "$WORK/cwd"
(cd "$WORK/cwd" && exec env -i PATH=/usr/bin:/bin "HOME=$WORK" "TMPDIR=$WORK" APP_NAME=opensi-itest LOG_LEVEL=INFO \
	GOFR_TELEMETRY=false DB_DIALECT=mysql "DB_HOST=$IT_HOST" "DB_PORT=$IT_PORT" "DB_USER=$IT_USER" \
	"DB_PASSWORD=$IT_PASSWORD" "DB_NAME=$BASE_DB" "CMD_LOGS_FILE=$WORK/migrate.gofr.log" "$BIN" migrate) >"$WORK/migrate.log" 2>&1 ||
	{ tail -n 30 "$WORK/migrate.log" >&2; die "opensi migrate failed"; }
# A command writes its log to CMD_LOGS_FILE. The line the framework logs on connecting
# says which database it really reached.
grep -qF "'$BASE_DB' database at '$IT_HOST:$IT_PORT'" "$WORK/migrate.gofr.log" ||
	{ grep -i 'connected to' "$WORK/migrate.gofr.log" >&2; die "opensi migrate did not connect to $BASE_DB at $IT_HOST:$IT_PORT"; }
grep -q 'migrations applied' "$WORK/migrate.log" || { tail -n 30 "$WORK/migrate.log" >&2; die "opensi migrate did not report success"; }

# The tests get exactly these and the Go toolchain's own environment. The DSN
# names no database: each test creates and drops its own.
export OPENSI_IT_DSN="$IT_USER:$IT_PASSWORD@tcp($IT_HOST:$IT_PORT)/"
export OPENSI_IT_PREFIX="$PREFIX"
export OPENSI_IT_MIGRATED="$BASE_DB"
export OPENSI_IT_BIN="$BIN"
export OPENSI_IT_WORK="$WORK"

say "running the integration tests"
started=$(date +%s)
(cd "$ROOT" && env -u DB_HOST -u DB_PORT -u DB_USER -u DB_PASSWORD -u DB_NAME -u DB_DIALECT -u REDIS_HOST -u REDIS_PORT \
	go test -count=1 -tags integration -timeout 25m -parallel 8 -v "$@" ./internal/store/... ./itest/... ./cmd/opensi/... 2>&1) |
	tee "$WORK/test.out" | grep -vE '^(=== (RUN|PAUSE|CONT|NAME)|[[:space:]]*--- PASS)'
STATUS=${PIPESTATUS[0]}
took=$(( $(date +%s) - started ))

passed=$(grep -cE '^[[:space:]]*--- PASS' "$WORK/test.out")
failed=$(grep -cE '^[[:space:]]*--- FAIL' "$WORK/test.out")
skipped=$(grep -cE '^[[:space:]]*--- SKIP' "$WORK/test.out")
say "tests: $passed passed, $failed failed, $skipped skipped in ${took}s (go test exit $STATUS)"
if [ "$failed" != 0 ]; then
	say "failed: $(grep -E '^[[:space:]]*--- FAIL' "$WORK/test.out" | awk '{print $3}' | tr '\n' ' ')"
fi
exit "$STATUS"
