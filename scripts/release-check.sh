#!/usr/bin/env bash
# The pre-deploy checks of a release, run from a checkout of the tag (or of
# main before tagging). Works on a developer machine and in a Claude Code cloud
# session alike.
#
#   bash scripts/release-check.sh
#
# 1. MySQL: uses the one at OPENSI_IT_DB_HOST/PORT (default 127.0.0.1:3306,
#    root/opensi as in docker-compose.yml). If none answers, on Linux as root
#    with apt-get (a cloud session), it installs Ubuntu's mysql-server-8.0,
#    starts it and gives root the password "opensi". Elsewhere: `make db-up`.
# 2. gofmt, go vet, unit tests.
# 3. scripts/itest.sh: the migrations on a fresh database, then the store and
#    the binary against real MySQL.
# 4. smoke/run.sh, the real-browser walkthrough, if Chrome is on this machine.
#    A cloud session has none (browser downloads are blocked there): the same
#    walkthrough runs in GitHub Actions instead (release-check workflow), with
#    its screenshots as the smoke-screenshots artifact.
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT" || exit 1

say() { printf '[release-check] %s\n' "$*"; }
die() { printf '[release-check] FAIL: %s\n' "$*" >&2; exit 1; }

export OPENSI_IT_DB_HOST="${OPENSI_IT_DB_HOST:-127.0.0.1}"
export OPENSI_IT_DB_PORT="${OPENSI_IT_DB_PORT:-3306}"
export OPENSI_IT_DB_USER="${OPENSI_IT_DB_USER:-root}"
export OPENSI_IT_DB_PASSWORD="${OPENSI_IT_DB_PASSWORD:-opensi}"
export SMOKE_DB_HOST="${SMOKE_DB_HOST:-$OPENSI_IT_DB_HOST}"
export SMOKE_DB_PORT="${SMOKE_DB_PORT:-$OPENSI_IT_DB_PORT}"
export SMOKE_DB_USER="${SMOKE_DB_USER:-$OPENSI_IT_DB_USER}"
export SMOKE_DB_PASSWORD="${SMOKE_DB_PASSWORD:-$OPENSI_IT_DB_PASSWORD}"

db_ok() {
	command -v mysql >/dev/null 2>&1 &&
		MYSQL_PWD="$OPENSI_IT_DB_PASSWORD" mysql --protocol=TCP -h "$OPENSI_IT_DB_HOST" -P "$OPENSI_IT_DB_PORT" \
			-u "$OPENSI_IT_DB_USER" -N -B -e "SELECT 1" >/dev/null 2>&1
}

# --- 1. MySQL ------------------------------------------------------------------
if ! db_ok; then
	if [ "$(uname -s)" = Linux ] && [ "$(id -u)" = 0 ] && command -v apt-get >/dev/null 2>&1 &&
		[ "$OPENSI_IT_DB_HOST" = 127.0.0.1 ] && [ "$OPENSI_IT_DB_PASSWORD" = opensi ]; then
		if ! command -v mysqld >/dev/null 2>&1; then
			say "no MySQL here: installing Ubuntu's mysql-server-8.0 (a few minutes)"
			apt-get update -qq >/dev/null 2>&1
			DEBIAN_FRONTEND=noninteractive apt-get install -y -qq mysql-server-8.0 mysql-client >/dev/null 2>&1 ||
				die "apt-get could not install mysql-server-8.0"
		fi
		service mysql start >/dev/null 2>&1 || die "MySQL did not start"
		for _ in $(seq 1 30); do mysqladmin ping --silent >/dev/null 2>&1 && break; sleep 1; done
		# A fresh Ubuntu install lets root in over the socket only.
		mysql -uroot -e "ALTER USER 'root'@'localhost' IDENTIFIED WITH caching_sha2_password BY 'opensi';
			CREATE USER IF NOT EXISTS 'root'@'127.0.0.1' IDENTIFIED BY 'opensi';
			GRANT ALL ON *.* TO 'root'@'127.0.0.1' WITH GRANT OPTION;" 2>/dev/null || true
		MYSQL_PWD=opensi mysql --protocol=TCP -h 127.0.0.1 -uroot -e "SET GLOBAL time_zone='+00:00'" 2>/dev/null
	fi
	db_ok || die "no MySQL at $OPENSI_IT_DB_HOST:$OPENSI_IT_DB_PORT as $OPENSI_IT_DB_USER (try: make db-up)"
fi
say "MySQL at $OPENSI_IT_DB_HOST:$OPENSI_IT_DB_PORT answers"

# --- 2. format, vet, unit tests --------------------------------------------------
unformatted="$(gofmt -l .)"
[ -z "$unformatted" ] || die "gofmt would change: $unformatted"
go vet ./... || die "go vet"
go test -count=1 ./... || die "unit tests"
say "gofmt, vet and unit tests pass"

# --- 3. migrations and integration tests -----------------------------------------
bash scripts/itest.sh || die "integration tests (scripts/itest.sh)"
say "migrations and integration tests pass"

# --- 4. the browser walkthrough --------------------------------------------------
chrome="${SMOKE_CHROME:-}"
if [ -z "$chrome" ]; then
	for c in google-chrome google-chrome-stable chromium chromium-browser \
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome"; do
		if command -v "$c" >/dev/null 2>&1 || [ -x "$c" ]; then chrome="$c"; break; fi
	done
fi
if [ -z "$chrome" ]; then
	say "no Chrome on this machine: run the browser walkthrough in GitHub Actions (release-check workflow) and look at its smoke-screenshots artifact"
	say "PASS (unit, migrations, integration); browser walkthrough still to do in CI"
	exit 0
fi
GOTOOLCHAIN=auto bash smoke/run.sh || die "browser smoke test (smoke/run.sh)"
GOTOOLCHAIN=auto bash smoke/run.sh --coming-soon || die "browser smoke test, coming-soon mode"
say "PASS: unit, migrations, integration and the browser walkthrough (screenshots in smoke/out/)"
