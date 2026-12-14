#!/usr/bin/env bash
# live-check.sh: what a visitor and a reporting check meet on the live site,
# from outside it. Run after every deploy; GitHub runs it on
# every release-notes pull request, so no step needs a developer machine.
#
#   scripts/live-check.sh [base-url]     default https://opensi.health
#
# It reads pages and sends one report with a made-up token. The server refuses
# that token after looking it up, so a 401 proves the report path and its
# columns are in place; a 500 means the schema or the server is wrong. Nothing
# is stored.
set -euo pipefail

base="${1:-https://opensi.health}"
base="${base%/}"
fails=0
tmp="$(mktemp)"
trap 'rm -f "$tmp"' EXIT

# The host answers 200 with a "Getting things ready" page while a fresh
# container starts, so a page is only counted once that page is gone.
get() { # path want-status want-text
	local path="$1" want="$2" text="$3" code=""
	for _ in 1 2 3 4 5 6 7 8 9 10 11 12; do
		code="$(curl -sS -o "$tmp" -w '%{http_code}' --max-time 20 "$base$path" || echo 000)"
		grep -q 'Getting things ready' "$tmp" || break
		sleep 10
	done
	if [[ "$code" != "$want" ]] || ! grep -qF "$text" "$tmp"; then
		echo "FAIL GET $path: status $code (want $want), text \"$text\" $(grep -qF "$text" "$tmp" && echo found || echo missing)"
		fails=$((fails + 1))
	else
		echo "ok   GET $path: $code"
	fi
}

post_report() { # label auth-header want-status
	local label="$1" auth="$2" want="$3" code
	local args=(-sS -o "$tmp" -w '%{http_code}' --max-time 20 -X POST
		-H 'Content-Type: application/json'
		--data '{"status":200,"latency_ms":1,"error":""}')
	[[ -n "$auth" ]] && args+=(-H "Authorization: $auth")
	code="$(curl "${args[@]}" "$base/api/v1/checks/results" || echo 000)"
	if [[ "$code" != "$want" ]]; then
		echo "FAIL POST report ($label): status $code (want $want): $(head -c 300 "$tmp")"
		fails=$((fails + 1))
	else
		echo "ok   POST report ($label): $code"
	fi
}

get / 200 'OpenSI'
get /pricing 200 'Pro'
get /incidents 200 'OpenSI'
get /.well-known/alive 200 ''

post_report 'no token' '' 401
post_report 'unknown token' "Bearer opensi_report_$(printf '0%.0s' {1..64})" 401

if ((fails > 0)); then
	echo "live-check: $fails failed on $base"
	exit 1
fi
echo "live-check: all passed on $base"
