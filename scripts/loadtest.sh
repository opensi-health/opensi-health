#!/usr/bin/env bash
# What checking many private services costs: processor, memory, database and
# lateness, inside the limits of the production container. The sites are fake
# and on this machine; the runner, the https client and MySQL are real.
#
#   bash scripts/loadtest.sh                      1,000 and 10,000 services every five minutes
#   bash scripts/loadtest.sh "10000 1m 70s"       services, how often, how long to run first
#   bash scripts/loadtest.sh "10000 5m 310s -do down"    more words go to loadtest run
#
# Run it first for a whole interval, as above: only then does every site have
# a second check, and the first one costs twice as much as those after it.
#
#   CPU=15 MB=250     the limits: percent of one processor, and memory
#   OUT=FILE          where the results go, one line of JSON a case
#   BIN=FILE          a loadtest built from another version, to compare with
#   OPENSI_IT_DB_HOST, _PORT, _USER, _PASSWORD    MySQL, as in scripts/itest.sh
#
# It needs root, for the limits. The database opensi_load_<pid> is its own and
# is dropped at the end.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
CPU="${CPU:-15}" MB="${MB:-250}"
HOST="${OPENSI_IT_DB_HOST:-127.0.0.1}" PORT="${OPENSI_IT_DB_PORT:-3306}"
USER_="${OPENSI_IT_DB_USER:-root}" PASSWORD="${OPENSI_IT_DB_PASSWORD:-}"
DB="opensi_load_$$"
WORK="$(mktemp -d "${TMPDIR:-/tmp}/opensi-load.XXXXXX")"
OUT="${OUT:-$WORK/results.jsonl}"
BIN="${BIN:-$WORK/loadtest}"
GROUP="opensi-load-$$"

sql() { MYSQL_PWD="$PASSWORD" mysql --protocol=TCP -h "$HOST" -P "$PORT" -u "$USER_" -N -B "$@"; }

SITES=
cleanup() {
	[ -z "$SITES" ] || kill "$SITES" 2>/dev/null || true
	sql -e "DROP DATABASE IF EXISTS \`$DB\`" || true
	sleep 1
	rmdir /sys/fs/cgroup/cpu/"$GROUP" /sys/fs/cgroup/memory/"$GROUP" /sys/fs/cgroup/"$GROUP" 2>/dev/null || true
}
trap cleanup EXIT

cd "$ROOT"
go build -o "$WORK/loadtest" ./scripts/loadtest
go build -o "$WORK/opensi" ./cmd/opensi

sql -e "CREATE DATABASE \`$DB\` CHARACTER SET utf8mb4"
mkdir "$WORK/cwd"
(cd "$WORK/cwd" && env -i PATH=/usr/bin:/bin "HOME=$WORK" APP_NAME=opensi-load GOFR_TELEMETRY=false DB_DIALECT=mysql "DB_HOST=$HOST" \
	"DB_PORT=$PORT" "DB_USER=$USER_" "DB_PASSWORD=$PASSWORD" "DB_NAME=$DB" "CMD_LOGS_FILE=$WORK/migrate.log" "$WORK/opensi" migrate >/dev/null)

"$WORK/loadtest" sites -roots "$WORK/roots.pem" >"$WORK/sites.log" 2>&1 &
SITES=$!
for _ in $(seq 50); do [ -s "$WORK/roots.pem" ] && break; sleep 0.2; done

# The control group: version 1 keeps processor and memory apart.
if [ -d /sys/fs/cgroup/cpu ]; then
	CG="/sys/fs/cgroup/cpu/$GROUP"
	mkdir "$CG" "/sys/fs/cgroup/memory/$GROUP"
	echo $((MB * 1024 * 1024)) >"/sys/fs/cgroup/memory/$GROUP/memory.limit_in_bytes"
	JOIN="$CG/cgroup.procs /sys/fs/cgroup/memory/$GROUP/cgroup.procs"
else
	CG="/sys/fs/cgroup/$GROUP"
	mkdir "$CG"
	echo $((MB * 1024 * 1024)) >"$CG/memory.max"
	JOIN="$CG/cgroup.procs"
fi

[ $# -gt 0 ] || set -- "1000 5m 310s" "10000 5m 310s"
for case in "$@"; do
	read -r n every warm more <<<"$case"
	if [ -e "$CG/cpu.cfs_quota_us" ]; then echo -1 >"$CG/cpu.cfs_quota_us"; else echo max >"$CG/cpu.max"; fi
	# shellcheck disable=SC2016,SC2086 # expanded by the inner shell; more is words
	GOMEMLIMIT="$((MB * 8 / 10))MiB" JOIN="$JOIN" bash -c 'for f in $JOIN; do echo $BASHPID >"$f"; done; exec "$@"' _ \
		"$BIN" run -roots "$WORK/roots.pem" -dsn "$USER_:$PASSWORD@tcp($HOST:$PORT)/$DB" -cgroup "$CG" -cpu "$CPU" \
		-n "$n" -every "$every" -warm "${warm:-310s}" -for 60s ${more:-} | tee -a "$OUT"
done

echo "results: $OUT" >&2
