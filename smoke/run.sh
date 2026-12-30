#!/usr/bin/env bash
# Real-browser smoke test of OpenSI Health.
#
#   bash smoke/run.sh           build, boot an isolated server, run the tests, tear down
#   bash smoke/run.sh --serve   the same server, kept up until Ctrl-C (for writing tests)
#   bash smoke/run.sh --analytics   analytics ON, pointed at 127.0.0.1; runs only TestAnalyticsOn
#   bash smoke/run.sh --coming-soon   no MODE=dev, no mail, sign-in or payment setting; runs only TestComingSoon
#   bash smoke/run.sh --billing   made-up Dodo settings and no way to Dodo; runs only TestBillingLeadsToDodo
#   bash smoke/run.sh --sites   SITES_PRIVATE=on; runs the tests whose pages change with it
#   bash smoke/run.sh --public-sites   SITES_PUBLIC=on, with a few websites added; runs only TestAdminSitesEnter
#   bash smoke/run.sh --human   the page at /human on, reading a made-up hospital on 127.0.0.1; runs only TestHumanPage
#   bash smoke/run.sh --human-admins   the same page, for admins only; runs only TestHumanAdmins
#   bash smoke/run.sh --agents   AGENT_SIGNUP=on and SITES_PRIVATE=on; runs only TestAgentAccount
#   bash smoke/run.sh --passkeys   the site at localhost, where browsers give passkeys; runs only TestHidden
#
# The default run leaves SITES_PRIVATE unset, as it is at release. --sites
# turns it on: a team can have its own website watched, and the home page has
# the box for its address. SMOKE_SITES tells the tests which of the two it is.
#
#   bash smoke/run.sh --part I/N      part I of N of the default run (see smoke/parts.sh)
#   bash smoke/run.sh --parallel N    all N parts of the default run at the same time
#
# Each part has a server and database of its own, so the parts share nothing.
# Its pictures go to smoke/out/part-I. Every test is in exactly one part.
#
# Isolation, in one place:
#   - its own database, opensi_smoke_<pid>, created here and dropped by the trap
#   - free HTTP and metrics ports picked at run time
#   - the server runs from an empty temp directory under `env -i`, so neither
#     the developer's configs/.env nor the calling shell reaches it
#   - every provider, analytics, mail, billing and social setting is empty,
#     SIMULATE=true, and the run fails if the server shows any sign of a real
#     outbound call
#
# --analytics is the one exception to "analytics is empty", and it stays on the
# machine: POSTHOG_KEY is a made-up key and POSTHOG_HOST is a free port on
# 127.0.0.1 where smoke/analytics_test.go listens as a stand-in for PostHog.
# The other tests assert that analytics is off, so they are not run in it.
#
# --billing is the one exception to "billing is empty": the server has made-up
# Dodo settings, so that Billing has its buttons, and a proxy that is not there,
# so that nothing it asks for leaves the machine. The browser answers for Dodo.
#
# --coming-soon starts the server as a fresh production instance would be
# before anything is connected: MODE=dev is left out (it forces sign-in on and
# writes mail to the log), and every mail, Google and billing setting is empty
# as in the default run. Every feature that needs one of them is then "coming
# soon" with a waitlist, which is what smoke/waitlist_test.go walks. The other
# tests sign in, so they are not run in it. Its pictures go to
# smoke/out/coming-soon, so a default run's pictures survive it.
set -uo pipefail

SMOKE_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT="$(dirname "$SMOKE_DIR")"
MODE="${1:-test}"
ANALYTICS=0
if [ "$MODE" = "--analytics" ]; then ANALYTICS=1; MODE=test; fi
COMING_SOON=0
if [ "$MODE" = "--coming-soon" ]; then COMING_SOON=1; MODE=test; fi
BILLING=0
if [ "$MODE" = "--billing" ]; then BILLING=1; MODE=test; fi
SITES=0
if [ "$MODE" = "--sites" ]; then SITES=1; MODE=test; fi
PUBLIC_SITES=0
if [ "$MODE" = "--public-sites" ]; then PUBLIC_SITES=1; MODE=test; fi
HUMAN=0
if [ "$MODE" = "--human" ]; then HUMAN=1; MODE=test; fi
HUMAN_FOR=on
if [ "$MODE" = "--human-admins" ]; then HUMAN=1 HUMAN_FOR=admins; MODE=test; fi
AGENTS=0
if [ "$MODE" = "--agents" ]; then AGENTS=1; SITES=1; MODE=test; fi
PASSKEYS=0
if [ "$MODE" = "--passkeys" ]; then PASSKEYS=1; MODE=test; fi
PART="" PARTS=""
if [ "$MODE" = "--part" ]; then
	[[ "${2:-}" =~ ^([1-9][0-9]*)/([1-9][0-9]*)$ ]] || { echo "usage: run.sh --part I/N" >&2; exit 2; }
	PART="${BASH_REMATCH[1]}" PARTS="${BASH_REMATCH[2]}" MODE=test
	[ "$PART" -le "$PARTS" ] || { echo "run.sh: no part $PART of $PARTS" >&2; exit 2; }
fi

# --parallel: one run of this script per part. It passes only if every part does.
if [ "$MODE" = "--parallel" ]; then
	[[ "${2:-}" =~ ^[1-9][0-9]*$ ]] || { echo "usage: run.sh --parallel N" >&2; exit 2; }
	logs="$(mktemp -d "${TMPDIR:-/tmp}/opensi-smoke-parts.XXXXXX")"
	pids=()
	trap 'kill -TERM "${pids[@]}" 2>/dev/null; wait; exit 130' INT TERM
	for i in $(seq 1 "$2"); do
		bash "${BASH_SOURCE[0]}" --part "$i/$2" >"$logs/part-$i.log" 2>&1 &
		pids+=("$!")
	done
	echo "[smoke] $2 parts running; their logs are in $logs"
	status=0
	for i in $(seq 1 "$2"); do
		wait "${pids[$((i - 1))]}" || status=1
		echo "[smoke] ---- part $i of $2 ----"
		cat "$logs/part-$i.log"
	done
	echo "[smoke] all $2 parts finished (exit $status)"
	exit "$status"
fi

say()  { printf '[smoke] %s\n' "$*"; }
die()  { printf '[smoke] FAIL: %s\n' "$*" >&2; STATUS=1; exit 1; }

for tool in go mysql curl openssl nc lsof; do
	command -v "$tool" >/dev/null 2>&1 || die "$tool is not on PATH"
done

# --- settings read at run time, never written anywhere -----------------------

# envval prints one value from the developer's configs/.env. Only the four
# MySQL settings are ever asked for; the file is not sourced, so its provider
# keys never enter this shell.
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

DB_HOST="${SMOKE_DB_HOST:-$(envval DB_HOST)}"; DB_HOST="${DB_HOST:-127.0.0.1}"
DB_PORT="${SMOKE_DB_PORT:-$(envval DB_PORT)}"; DB_PORT="${DB_PORT:-3306}"
DB_USER="${SMOKE_DB_USER:-$(envval DB_USER)}"; DB_USER="${DB_USER:-root}"
DB_PASSWORD="${SMOKE_DB_PASSWORD:-$(envval DB_PASSWORD)}"
[ "$DB_HOST" = "localhost" ] && DB_HOST=127.0.0.1

DB_NAME="opensi_smoke_$$"
[[ "$DB_NAME" =~ ^opensi_smoke_[0-9]+$ ]] || die "refusing to use database name $DB_NAME"

sql() { MYSQL_PWD="$DB_PASSWORD" mysql --protocol=TCP -h "$DB_HOST" -P "$DB_PORT" -u "$DB_USER" -N -B "$@"; }

WORK="$(mktemp -d "${TMPDIR:-/tmp}/opensi-smoke.XXXXXX")"
LOG="$WORK/server.log"
BIN="$WORK/opensi"
SERVER_PID=""
DB_CREATED=0
STATUS=1

# Screenshots of this run only: the directory is emptied, never removed.
OUT="$SMOKE_DIR/out"
[ "$COMING_SOON" = 1 ] && OUT="$SMOKE_DIR/out/coming-soon"
[ "$BILLING" = 1 ] && OUT="$SMOKE_DIR/out/billing"
[ "$SITES" = 1 ] && OUT="$SMOKE_DIR/out/sites"
[ "$PUBLIC_SITES" = 1 ] && OUT="$SMOKE_DIR/out/public-sites"
[ "$HUMAN" = 1 ] && OUT="$SMOKE_DIR/out/human-$HUMAN_FOR"
[ "$AGENTS" = 1 ] && OUT="$SMOKE_DIR/out/agents"
[ -n "$PART" ] && OUT="$SMOKE_DIR/out/part-$PART"
mkdir -p "$OUT"
find "$OUT" -mindepth 1 -maxdepth 1 \( -name '*.png' -o -name 'index.json' \) -delete

# --- teardown: always --------------------------------------------------------

cleanup() {
	trap - EXIT INT TERM

	if [ -n "$SERVER_PID" ] && kill -0 "$SERVER_PID" 2>/dev/null; then
		kill -TERM "$SERVER_PID" 2>/dev/null
		for _ in $(seq 1 50); do
			kill -0 "$SERVER_PID" 2>/dev/null || break
			sleep 0.2
		done
		kill -KILL "$SERVER_PID" 2>/dev/null
		wait "$SERVER_PID" 2>/dev/null
	fi

	if [ -n "$SERVER_PID" ]; then
		if kill -0 "$SERVER_PID" 2>/dev/null; then
			say "teardown: server pid $SERVER_PID is STILL RUNNING"; STATUS=1
		else
			say "teardown: server pid $SERVER_PID is gone"
		fi
	fi

	if [ "$DB_CREATED" = 1 ]; then
		sql -e "DROP DATABASE IF EXISTS \`$DB_NAME\`" 2>/dev/null
		left="$(sql -e "SHOW DATABASES LIKE '$DB_NAME'" 2>/dev/null)"
		if [ -n "$left" ]; then
			say "teardown: database $DB_NAME is STILL THERE"; STATUS=1
		else
			say "teardown: database $DB_NAME dropped"
		fi
	fi

	if [ "$STATUS" = 0 ] || [ "$MODE" = "--serve" ]; then
		rm -rf "$WORK"
	else
		rm -f "$BIN"
		say "kept for the post-mortem: $WORK (server.log, test.out)"
	fi

	exit "$STATUS"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

# --- build -------------------------------------------------------------------

# Another change may leave the tree uncompilable for a moment; that is not
# this test's failure, so the build is retried for up to ten minutes.
say "building ./cmd/opensi"
built=0
for attempt in $(seq 1 11); do
	if (cd "$ROOT" && CGO_ENABLED=0 go build -trimpath -o "$BIN" ./cmd/opensi) 2>"$WORK/build.err"; then
		built=1; break
	fi
	[ "$attempt" = 11 ] && break
	say "build failed (attempt $attempt), retrying in 60s:"; sed 's/^/    /' "$WORK/build.err" | head -n 8
	sleep 60
done
[ "$built" = 1 ] || { cat "$WORK/build.err" >&2; die "the parent module does not build"; }

# --- database and ports ------------------------------------------------------

sql -e "SELECT 1" >/dev/null 2>"$WORK/db.err" || { cat "$WORK/db.err" >&2; die "cannot reach MySQL at $DB_HOST:$DB_PORT as $DB_USER"; }
sql -e "CREATE DATABASE \`$DB_NAME\` CHARACTER SET utf8mb4" || die "cannot create database $DB_NAME"
DB_CREATED=1
say "database $DB_NAME on $DB_HOST:$DB_PORT"

# free_port prints a port nothing listens on. The range stays clear of the
# developer's own server (8765/2765) and of the sandbox ports (20000+).
free_port() {
	local p
	for _ in $(seq 1 200); do
		p=$((31000 + RANDOM % 8000))
		[ "$p" = "${1:-0}" ] && continue
		if ! nc -z 127.0.0.1 "$p" >/dev/null 2>&1; then printf '%s' "$p"; return 0; fi
	done
	return 1
}
HTTP_PORT="$(free_port)" || die "no free port"
METRICS_PORT="$(free_port "$HTTP_PORT")" || die "no free port"
BASE="http://127.0.0.1:$HTTP_PORT"
[ "$PASSKEYS" = 1 ] && BASE="http://localhost:$HTTP_PORT"

# The stand-in for PostHog: a made-up key, and a loopback port that only the
# test listens on. Never a real host.
ANALYTICS_KEY="phc_smoke_not_a_real_key"
ANALYTICS_ADDR=""
if [ "$ANALYTICS" = 1 ]; then
	for _ in $(seq 1 20); do
		ANALYTICS_PORT="$(free_port "$HTTP_PORT")" || die "no free port"
		[ "$ANALYTICS_PORT" != "$METRICS_PORT" ] && break
	done
	[ "$ANALYTICS_PORT" != "$METRICS_PORT" ] || die "no free port for the analytics collector"
	ANALYTICS_ADDR="127.0.0.1:$ANALYTICS_PORT"
fi

# --human: where the test itself listens as the hospital. The server reads it in
# place of the real one, and only because every run here is a simulated one.
HUMAN_ADDR=""
if [ "$HUMAN" = 1 ]; then
	for _ in $(seq 1 20); do
		HUMAN_PORT="$(free_port "$HTTP_PORT")" || die "no free port"
		[ "$HUMAN_PORT" != "$METRICS_PORT" ] && break
	done
	[ "$HUMAN_PORT" != "$METRICS_PORT" ] || die "no free port for the made-up hospital"
	HUMAN_ADDR="127.0.0.1:$HUMAN_PORT"
fi

ADMIN_EMAIL="smoke-admin-$$@example.test"
DEAD_KEY_SLUG="cerebras"

# --- the server's whole environment ------------------------------------------

# BLANK is every setting that could make the server talk to someone else.
# `env -i` already leaves them unset; naming them makes the intent checkable.
BLANK=(
	OPENAI_API_KEY ANTHROPIC_API_KEY GEMINI_API_KEY GROQ_API_KEY MISTRAL_API_KEY COHERE_API_KEY
	DEEPSEEK_API_KEY XAI_API_KEY TOGETHER_API_KEY FIREWORKS_API_KEY PERPLEXITY_API_KEY CEREBRAS_API_KEY
	OPENROUTER_API_KEY DASHSCOPE_API_KEY MOONSHOT_API_KEY AZURE_OPENAI_API_KEY AZURE_OPENAI_ENDPOINT
	VERCEL_AI_GATEWAY_KEY HF_TOKEN
	S3_BUCKET_NAME S3_REGION S3_ACCESS_KEY_ID S3_SECRET_ACCESS_KEY
	AWS_ACCESS_KEY_ID AWS_SECRET_ACCESS_KEY AWS_SESSION_TOKEN AWS_REGION AWS_PROFILE
	POSTHOG_KEY POSTHOG_HOST RESEND_API_KEY GOOGLE_CLIENT_ID GOOGLE_CLIENT_SECRET
	STRIPE_SECRET_KEY STRIPE_WEBHOOK_SECRET STRIPE_PRICE_PRO STRIPE_PRICE_TEAM
	RAZORPAY_KEY_ID RAZORPAY_KEY_SECRET RAZORPAY_WEBHOOK_SECRET RAZORPAY_PLAN_PRO RAZORPAY_PLAN_TEAM
	BLUESKY_HANDLE BLUESKY_APP_PASSWORD X_API_TOKEN
	INGEST_SECRET MAIN_URL ADS_PROVIDER ADS_ID NEWSLETTER_SPONSOR
	TRACE_EXPORTER TRACER_URL TRACER_HOST SIMULATE_INCIDENT CONFIG_DIR
)

# Anything the catalog or the developer's .env names that is not listed above
# is blanked too, so a provider added later cannot slip through.
while IFS= read -r name; do
	[ -n "$name" ] && BLANK+=("$name")
done < <(
	{
		grep -rhoE '\b[A-Z][A-Z0-9]*(_[A-Z0-9]+)*_(API_KEY|KEY|TOKEN|SECRET|ENDPOINT|PASSWORD)\b' "$ROOT/catalog" "$ROOT/config" 2>/dev/null
		[ -f "$ROOT/configs/.env" ] && grep -oE '^[[:space:]]*[A-Z][A-Z0-9_]*=' "$ROOT/configs/.env" | tr -d ' \t=' |
			grep -E '(_API_KEY|_KEY|_TOKEN|_SECRET|_ENDPOINT|_PASSWORD|^AWS_|^AZURE_|^POSTHOG_|^STRIPE_|^RAZORPAY_|^BLUESKY_|^GOOGLE_|^RESEND_)'
	} | sort -u | grep -vE '^(SESSION_SECRET|ENCRYPTION_KEY|DB_PASSWORD)$'
)

SERVER_ENV=(
	"PATH=/usr/bin:/bin"
	"HOME=$WORK"
	"TMPDIR=$WORK"
	"APP_NAME=opensi-smoke"
	"HTTP_PORT=$HTTP_PORT"
	"METRICS_PORT=$METRICS_PORT"
	"ROLE=all"
	"REGION=bom"
	"LOG_LEVEL=INFO"
	"DB_DIALECT=mysql"
	"DB_HOST=$DB_HOST"
	"DB_PORT=$DB_PORT"
	"DB_USER=$DB_USER"
	"DB_PASSWORD=$DB_PASSWORD"
	"DB_NAME=$DB_NAME"
	"BASE_URL=$BASE"
	"SIMULATE=true"
	# Three simulated regions, so the region tabs have something to switch.
	"SIMULATE_REGIONS=bom,fra,iad"
	# One service whose key is refused (every model call answers 402, as a
	# key without credit does), for smoke/deadkey_test.go. Simulated like
	# everything else: no call is made.
	"SIMULATE_DEAD_KEY_OF=$DEAD_KEY_SLUG"
	"HOSTED_BY=ZopCloud"
	"SESSION_SECRET=$(openssl rand -hex 32)"
	"ENCRYPTION_KEY=$(openssl rand -hex 32)"
	# The second address is for the test of the look: an address may ask for
	# three sign-in links in a quarter of an hour.
	"ADMIN_EMAILS=$ADMIN_EMAIL,lineup-$ADMIN_EMAIL,usage-$ADMIN_EMAIL,many1280-$ADMIN_EMAIL,many390-$ADMIN_EMAIL"
	"GOFR_TELEMETRY=false"
	# Each browser context sends its own value, so the per-IP limits (ten
	# sign-in links per 15 minutes, three reports per service) count per
	# test rather than for the whole run. Nothing but this test reaches the
	# port, so nobody else can pick a key.
	"CLIENT_IP_HEADER=X-Smoke-Client"
)
# MODE=dev is the default run's one local-work switch. --coming-soon leaves
# it out: nothing forces sign-in on, and no mail is written to the log.
if [ "$COMING_SOON" = 0 ]; then
	SERVER_ENV+=("MODE=dev")
fi
if [ "$BILLING" = 1 ]; then
	SERVER_ENV+=("DODO_MODE=live" "DODO_API_KEY=smoke" "DODO_WEBHOOK_SECRET=whsec_c21va2U="
		"DODO_PRODUCT_PRO_MONTHLY=pdt_smoke_month" "DODO_PRODUCT_PRO_YEARLY=pdt_smoke_year"
		"HTTPS_PROXY=http://127.0.0.1:9")
fi
if [ "$SITES" = 1 ]; then
	SERVER_ENV+=("SITES_PRIVATE=on")
fi
if [ "$PUBLIC_SITES" = 1 ]; then
	SERVER_ENV+=("SITES_PUBLIC=on")
fi
if [ "$HUMAN" = 1 ]; then
	SERVER_ENV+=("HUMAN_APPOINTMENTS=$HUMAN_FOR" "HUMAN_STAND_IN=http://$HUMAN_ADDR")
fi
if [ "$AGENTS" = 1 ]; then
	SERVER_ENV+=("AGENT_SIGNUP=on")
fi
for name in "${BLANK[@]}"; do
	if [ "$ANALYTICS" = 1 ] && { [ "$name" = POSTHOG_KEY ] || [ "$name" = POSTHOG_HOST ]; }; then continue; fi
	SERVER_ENV+=("$name=")
done
if [ "$ANALYTICS" = 1 ]; then
	SERVER_ENV+=("POSTHOG_KEY=$ANALYTICS_KEY" "POSTHOG_HOST=http://$ANALYTICS_ADDR")
fi

# The claim "every key is empty" is checked, not assumed.
for kv in "${SERVER_ENV[@]}"; do
	name="${kv%%=*}"; value="${kv#*=}"
	case "$name" in SESSION_SECRET|ENCRYPTION_KEY|DB_PASSWORD) continue ;; esac
	# --analytics: exactly these two values, and the host is loopback.
	if [ "$ANALYTICS" = 1 ] && [ "$kv" = "POSTHOG_KEY=$ANALYTICS_KEY" ]; then continue; fi
	if [ "$ANALYTICS" = 1 ] && [ "$name" = POSTHOG_HOST ] && [[ "$value" =~ ^http://127\.0\.0\.1:[0-9]+$ ]]; then continue; fi
	# --billing: exactly these two values, which open nothing.
	if [ "$BILLING" = 1 ] && [[ "$kv" =~ ^DODO_(API_KEY=smoke|WEBHOOK_SECRET=whsec_c21va2U=)$ ]]; then continue; fi
	if [[ "$name" =~ (_API_KEY|_KEY|_TOKEN|_SECRET|_PASSWORD|_ENDPOINT)$|^(AWS|AZURE|POSTHOG|STRIPE|RAZORPAY|BLUESKY|GOOGLE|RESEND)_|^(MAIN_URL|INGEST_SECRET)$ ]] && [ -n "$value" ]; then
		die "$name would reach the server with a value"
	fi
done

# The working directory has no configs/.env, so there is no file to load.
mkdir -p "$WORK/cwd"

# --- seed and start ----------------------------------------------------------

say "seeding 30 days of sample data"
(cd "$WORK/cwd" && exec env -i "${SERVER_ENV[@]}" "$BIN" seed -days=30) >"$WORK/seed.log" 2>&1 ||
	{ tail -n 30 "$WORK/seed.log" >&2; die "seed failed"; }
grep -q 'seeded 30 days' "$WORK/seed.log" || { tail -n 30 "$WORK/seed.log" >&2; die "seed did not report 30 days"; }

# The websites are read once, at the start, so they are put in before it.
# Their names are under example.com, where no such name resolves.
if [ "$PUBLIC_SITES" = 1 ]; then
	for i in 1 2 3 4 5 6; do
		sql -D "$DB_NAME" -e "INSERT INTO sites (host, check_host, source, fit, state_since, created_at)
			VALUES ('smoke-site$i.example.com', 'smoke-site$i.example.com', 'website', 'list', UTC_TIMESTAMP(3), UTC_TIMESTAMP(3))" ||
			die "cannot add a website"
	done
fi

# The ports were free when they were picked, before the seed; by now another
# run may hold one. A server whose metrics port is taken ends at once or, where
# that happens as it starts, serves on without it, and the waits below would
# read the other one's metrics. Either way it is started again on another.
metrics_taken='metrics port [0-9]+ is blocked|error while listening to metrics server.*address already in use'
for attempt in 1 2 3 4 5; do
	say "starting the server on $BASE (metrics :$METRICS_PORT)"
	(cd "$WORK/cwd" && exec env -i "${SERVER_ENV[@]}" "$BIN") >"$LOG" 2>&1 &
	SERVER_PID=$!

	ready=0
	for _ in $(seq 1 240); do
		kill -0 "$SERVER_PID" 2>/dev/null || break
		if grep -q 'opensi ready' "$LOG" && curl -fsS -o /dev/null "$BASE/.well-known/alive" 2>/dev/null; then ready=1; break; fi
		sleep 0.5
	done

	sleep 1 # both listeners have said by now whether they could
	if ! grep -qE "$metrics_taken" "$LOG"; then
		grep -q 'bind: address already in use' "$LOG" && { tail -n 40 "$LOG" >&2; die "a port of the server is taken"; }
		break
	fi
	[ "$attempt" -lt 5 ] || { tail -n 40 "$LOG" >&2; die "no metrics port stays free"; }

	say "the metrics port :$METRICS_PORT is taken: starting again on another"
	kill -TERM "$SERVER_PID" 2>/dev/null
	wait "$SERVER_PID" 2>/dev/null
	taken="$METRICS_PORT"
	while :; do
		METRICS_PORT="$(free_port "$HTTP_PORT")" || die "no free port"
		case "$METRICS_PORT" in "$taken"|"${ANALYTICS_PORT:-}"|"${HUMAN_PORT:-}") ;; *) break ;; esac
	done
	for i in "${!SERVER_ENV[@]}"; do
		case "${SERVER_ENV[$i]}" in METRICS_PORT=*) SERVER_ENV[i]="METRICS_PORT=$METRICS_PORT" ;; esac
	done
done
[ "$ready" = 1 ] || { tail -n 40 "$LOG" >&2; die "the server did not become ready"; }

# --- proof that nothing real is configured -----------------------------------

# outbound fails the run when the server holds, or has logged, anything that
# is not the simulation talking to localhost.
outbound() {
	grep -q 'SIMULATE=true: monitors without a key are generated' "$LOG" || die "the SIMULATE=true warning is not in the log"
	grep -q 'Loaded config from file' "$LOG" && die "the server loaded a config file; it must run on its environment alone"
	grep -q 'GoFr records the number of active servers' "$LOG" && die "GoFr telemetry is on"

	if [ "$1" = after ] && [ "$COMING_SOON" = 1 ]; then
		# Nothing is connected, so nothing may be mailed, not even to the log.
		grep -q 'email not sent' "$LOG" && die "a mail was attempted on a server with no mail capability"
		grep -q 'MODE=dev' "$LOG" && die "the server ran in dev mode"
	elif [ "$1" = after ]; then
		grep -q 'email not sent (MODE=dev, RESEND_API_KEY is unset)' "$LOG" || die "mail did not go through the log mailer"
	fi

	# A real probe is recorded by the cost guard and flushed to spend_daily
	# under its kind; a simulated one is not (internal/sched/sched.go, emit).
	local real
	real="$(sql -D "$DB_NAME" -e "SELECT COALESCE(SUM(calls),0) FROM spend_daily")" || die "cannot read spend_daily"
	[ "$real" = 0 ] || die "spend_daily records $real real provider calls: $(sql -D "$DB_NAME" -e "SELECT DISTINCT kind FROM spend_daily" | tr '\n' ' ')"

	# Every connection the server holds must be loopback.
	local remote
	remote="$(lsof -a -p "$SERVER_PID" -i -n -P 2>/dev/null | awk 'NR>1 && /->/ {print $9}' | grep -vE -- '->(127\.0\.0\.1|\[::1\]):' || true)"
	[ -z "$remote" ] || die "the server has a non-loopback connection open: $remote"
}
outbound boot
say "isolation holds at boot: simulation on, no config file, no telemetry, loopback sockets only"

# The scheduler dispatches on the minute. Until it has, "no real probe ran" says
# nothing, and the region tabs have no data; so wait for the first dispatch.
say "waiting for the first dispatch (up to 75s)"
dispatched=0
for _ in $(seq 1 150); do
	if curl -fsS "http://127.0.0.1:$METRICS_PORT/metrics" 2>/dev/null | grep -q '^opensi_probes_total'; then dispatched=1; break; fi
	sleep 0.5
done
[ "$dispatched" = 1 ] || die "the scheduler did not dispatch within 75s"
sleep 2 # let the workers finish the batch before it is counted
probes="$(curl -fsS "http://127.0.0.1:$METRICS_PORT/metrics" | awk '/^opensi_probes_total/ {n += $NF} END {print n + 0}')"
outbound boot
say "first dispatch done: $probes probes ran, none of them real (spend_daily is empty; checked again at the end, and /admin is checked by TestAdmin)"

export SMOKE_URL="$BASE"
export SMOKE_LOG="$LOG"
export SMOKE_ADMIN_EMAIL="$ADMIN_EMAIL"
export SMOKE_METRICS_URL="http://127.0.0.1:$METRICS_PORT"
# The tests promote one throwaway team to Pro (billing is unconfigured, so no
# page can do it). They get the smoke database and nothing else.
export SMOKE_DB_HOST="$DB_HOST" SMOKE_DB_PORT="$DB_PORT" SMOKE_DB_USER="$DB_USER" SMOKE_DB_NAME="$DB_NAME"
export MYSQL_PWD="$DB_PASSWORD"
export SMOKE_OUT="$OUT"
export SMOKE_DEAD_KEY="$DEAD_KEY_SLUG"
export SMOKE_ANALYTICS_ADDR="$ANALYTICS_ADDR"
export SMOKE_COMING_SOON="$COMING_SOON"
export SMOKE_BILLING="$BILLING"
export SMOKE_SITES="$SITES"
export SMOKE_PUBLIC_SITES="$PUBLIC_SITES"
export SMOKE_HUMAN_ADDR="$HUMAN_ADDR" SMOKE_HUMAN_FOR="$HUMAN_FOR"
export SMOKE_AGENTS="$AGENTS"

if [ "$MODE" = "--serve" ]; then
	{
		printf 'export SMOKE_URL=%q SMOKE_LOG=%q SMOKE_ADMIN_EMAIL=%q SMOKE_METRICS_URL=%q\n' "$SMOKE_URL" "$SMOKE_LOG" "$SMOKE_ADMIN_EMAIL" "$SMOKE_METRICS_URL"
		printf 'export SMOKE_DB_HOST=%q SMOKE_DB_PORT=%q SMOKE_DB_USER=%q SMOKE_DB_NAME=%q\n' "$DB_HOST" "$DB_PORT" "$DB_USER" "$DB_NAME"
	} >"$WORK/env.sh"
	say "serving. In another shell: source $WORK/env.sh; export MYSQL_PWD=<the local MySQL password>; (cd smoke && go test -count=1 ./...)"
	say "Ctrl-C stops the server and drops $DB_NAME"
	wait "$SERVER_PID"
	STATUS=0
	exit 0
fi

# --- the tests ---------------------------------------------------------------

# With analytics on, only the test written for it: every other test asserts
# that analytics is off.
ONLY=()
if [ "$ANALYTICS" = 1 ]; then
	ONLY=(-run "^TestAnalyticsOn\$")
	say "analytics is ON for this run: key $ANALYTICS_KEY, host http://$ANALYTICS_ADDR (the test's collector)"
fi
if [ "$COMING_SOON" = 1 ]; then
	ONLY=(-run "^TestComingSoon\$")
	say "coming-soon run: no MODE=dev, no mail, sign-in or payment capability"
fi
if [ "$BILLING" = 1 ]; then
	ONLY=(-run "^TestBillingLeadsToDodo\$")
	say "Dodo is set up with made-up keys for this run, and out of reach: only the test of what leads there"
fi
if [ "$SITES" = 1 ]; then
	ONLY=(-run "^Test(OwnWebsite|ShortServiceListHasNoSearch|UXFirstScreenHoldsTheAnswer|UXLiveRefreshKeepsTyping|UXHomeBoxOnlyWhereItWorks|HomeHeroIntroducesTheTerm|NoLogoInTheCityHidesAnother|LiveEntryPointsAndOperatorViews|EveryLinkOnEveryPageResolves|NoPageShowsAIOrSIInTheBrowser)\$")
	say "SITES_PRIVATE is on for this run: only the tests whose pages change with it"
fi

if [ "$PUBLIC_SITES" = 1 ]; then
	ONLY=(-run "^TestAdminSitesEnter\$")
	say "SITES_PUBLIC is on for this run: only the test of the websites people add"
fi

if [ "$HUMAN" = 1 ]; then
	ONLY=(-run "^TestHuman(Page|Admins)\$")
	say "HUMAN_APPOINTMENTS is $HUMAN_FOR for this run: only the test of that page, with a made-up hospital at $HUMAN_ADDR"
fi

if [ "$AGENTS" = 1 ]; then
	ONLY=(-run "^TestAgentAccount\$")
	say "AGENT_SIGNUP is on for this run: only the test of the accounts agents open"
fi

if [ "$PASSKEYS" = 1 ]; then
	ONLY=(-run "^TestHidden\$")
	say "the site is at localhost for this run: only the test of the passkey pages"
fi

if [ -n "$PART" ]; then
	names="$(cd "$SMOKE_DIR" && go test -list '^Test' .)" || die "cannot list the tests"
	mine="$(printf '%s\n' "$names" | bash "$SMOKE_DIR/parts.sh" "$PART" "$PARTS")" || die "cannot split the tests"
	[ -n "$mine" ] || die "part $PART of $PARTS holds no test"
	planned="$(printf '%s\n' "$mine" | wc -l | tr -d ' ')"
	ONLY=(-run "^($(printf '%s\n' "$mine" | paste -sd '|' -))\$")
	say "part $PART of $PARTS: $planned of $(printf '%s\n' "$names" | grep -c '^Test') tests"
fi

say "running the browser tests"
started=$(date +%s)
(cd "$SMOKE_DIR" && go test -count=1 -v -timeout 25m ${ONLY[@]+"${ONLY[@]}"} ./... 2>&1) | tee "$WORK/test.out" | grep -vE '^(=== (RUN|PAUSE|CONT|NAME)|[[:space:]]+--- PASS)'
STATUS=${PIPESTATUS[0]}
took=$(( $(date +%s) - started ))

passed=$(grep -cE '^--- PASS' "$WORK/test.out")
failed=$(grep -cE '^--- FAIL' "$WORK/test.out")
skipped=$(grep -cE '^--- SKIP' "$WORK/test.out")

kill -0 "$SERVER_PID" 2>/dev/null || { say "the server died during the tests:"; tail -n 30 "$LOG" >&2; STATUS=1; }
if grep -qE 'panic:|goroutine [0-9]+ \[running\]' "$LOG"; then
	say "the server log has a panic:"; grep -nE -A6 'panic:' "$LOG" | head -n 30 >&2; STATUS=1
fi
TESTS=$STATUS
outbound after
# A sign-in, confirm or OAuth link carries its secret in the query. The request
# log must never show it: httpx.redactURI blanks it before GoFr logs the URI.
leaked=$(grep -E '"uri":"' "$LOG" | grep -oE '[?&](token|code|state)=[^&" ]+' | grep -vcE '=REDACTED$' || true)
if [ "${leaked:-0}" != 0 ]; then
	say "the request log shows $leaked link secrets (the values are not printed)"; TESTS=1
fi
# The privacy page says a visitor's address is not in the request log:
# httpx.hideAddress removes it from the request GoFr logs (X-Forwarded-For
# and RemoteAddr, which is all its logger reads). Every request line is
# checked, and a log with no request line proves nothing.
requests=$(grep -cE '"uri":"' "$LOG" || true)
addressed=$(grep -E '"uri":"' "$LOG" | grep -cE '"ip":"[^"]' || true)
if [ "${requests:-0}" = 0 ]; then
	say "the request log has no request lines, so the address check proved nothing"; TESTS=1
elif [ "${addressed:-0}" != 0 ]; then
	say "the request log records a client address on $addressed of $requests request lines (the addresses are not printed)"; TESTS=1
else
	say "the request log holds no client address: $requests request lines checked"
fi
if [ "$COMING_SOON" = 1 ]; then
	say "isolation held to the end: no mail at all, no real provider call, loopback sockets only"
else
	say "isolation held to the end: mail only to the log, no real provider call, loopback sockets only"
fi
STATUS=$TESTS

# A part that ran fewer tests than it was given has lost some.
if [ -n "$PART" ] && [ $((passed + failed + skipped)) != "$planned" ]; then
	say "part $PART of $PARTS was given $planned tests and reported $((passed + failed + skipped))"; STATUS=1
fi

bugs=$(grep -c 'PRODUCT BUG:' "$WORK/test.out")
say "tests: $passed passed, $failed failed, $skipped skipped in ${took}s (go test exit $STATUS); $bugs PRODUCT BUG assertions"
say "screenshots: $(find "$OUT" -name '*.png' | wc -l | tr -d ' ') in $OUT ($(find "$OUT" -name 'FAIL-*.png' | wc -l | tr -d ' ') of a failed assertion), listed in $OUT/index.json"
if [ "$failed" != 0 ]; then
	say "failed: $(grep -E '^--- FAIL' "$WORK/test.out" | awk '{print $3}' | tr '\n' ' ')"
	# The failed assertions as index.json records them, cut to a line each,
	# so a run whose pictures cannot be fetched still says what failed.
	if [ -f "$OUT/index.json" ]; then
		awk '/"status": "fail"/ { f = 1; next } f && /"note":/ { sub(/^[[:space:]]*"note": /, ""); print "    " substr($0, 1, 400); f = 0 }' "$OUT/index.json"
	fi
fi
exit "$STATUS"
