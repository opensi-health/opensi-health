#!/usr/bin/env bash
# Tests for release-decide.sh, with a stand-in for `gh` that answers from
# files. Run: bash scripts/release-decide_test.sh
set -uo pipefail

dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fail=0

mkdir -p "$tmp/bin"
cat >"$tmp/bin/gh" <<'SH'
#!/usr/bin/env bash
# gh api [--paginate] repos/o/r/PATH: the answer is the file named for PATH.
path="${!#}"
path="${path#repos/o/r/}"
file="$FAKE/$(printf '%s' "${path%%\?*}" | tr '/' '_')"
[ -f "$file" ] || { echo "gh: HTTP 500 for $path" >&2; exit 1; }
cat "$file"
SH
chmod +x "$tmp/bin/gh"

merged=aaaa head=bbbb parent=pppp

runs() { # state...: newest last; a state is a conclusion, or a status in progress
	local n=0 out="" s
	for s in "$@"; do
		n=$((n + 1))
		case "$s" in
		queued | in_progress) out+="{\"run_number\":$n,\"status\":\"$s\",\"conclusion\":null}," ;;
		*) out+="{\"run_number\":$n,\"run_attempt\":1,\"status\":\"completed\",\"conclusion\":\"$s\"}," ;;
		esac
	done
	printf '{"workflow_runs":[%s]}' "${out%,}"
}

pull() { # number, base
	printf '{"number":%s,"merged_at":"2026-01-01T00:00:00Z","merge_commit_sha":"%s","base":{"ref":"%s"},"head":{"sha":"%s"}}' "$1" "$merged" "$2" "$head"
}

# scenario writes the answers of a release that may skip; a test then spoils
# one of them.
scenario() {
	rm -rf "$tmp/api"
	mkdir -p "$tmp/api"
	export FAKE="$tmp/api"
	echo "{\"tree\":{\"sha\":\"t1\"},\"parents\":[{\"sha\":\"$parent\"}]}" >"$FAKE/git_commits_$merged"
	echo "{\"tree\":{\"sha\":\"t1\"},\"parents\":[]}" >"$FAKE/git_commits_$head"
	echo "[$(pull 7 main)]" >"$FAKE/commits_${merged}_pulls"
	echo "[$(pull 7 main)]" >"$FAKE/commits_${head}_pulls"
	echo '{"behind_by":0}' >"$FAKE/compare_$parent...$head"
	echo '[{"event":"merged"}]' >"$FAKE/issues_7_events"
	echo '[{"filename":"CHANGELOG.md"},{"filename":"internal/web/web.go"}]' >"$FAKE/pulls_7_files"
	runs success >"$FAKE/actions_workflows_ci.yml_runs"
	runs success >"$FAKE/actions_workflows_release-check.yml_runs"
}

check() { # name, want
	local got
	got="$(PATH="$tmp/bin:$PATH" GITHUB_REPOSITORY=o/r GITHUB_SHA=$merged GITHUB_OUTPUT="" GITHUB_STEP_SUMMARY="" \
		bash "$dir/release-decide.sh" 2>"$tmp/why")"
	if [ "$got" != "skip=$2" ]; then
		echo "FAIL $1: got '$got', want skip=$2: $(cat "$tmp/why")"
		fail=1
	else
		echo "ok   $1: $(sed 's/^.*skip full tests: //' "$tmp/why")"
	fi
}

scenario
check "same tree, both green" true

scenario; runs success failure >"$FAKE/actions_workflows_ci.yml_runs"
check "same tree, ci red" false
scenario; runs failure >"$FAKE/actions_workflows_release-check.yml_runs"
check "same tree, release-check red" false
scenario; runs failure success >"$FAKE/actions_workflows_ci.yml_runs"
check "red, then green on the same head" false
scenario; echo '{"workflow_runs":[{"run_number":1,"run_attempt":2,"status":"completed","conclusion":"success"}]}' >"$FAKE/actions_workflows_release-check.yml_runs"
check "green only at the second attempt" false
scenario; runs cancelled >"$FAKE/actions_workflows_ci.yml_runs"
check "same tree, ci cancelled" false
scenario; runs success in_progress >"$FAKE/actions_workflows_release-check.yml_runs"
check "same tree, still running" false
scenario; runs queued >"$FAKE/actions_workflows_ci.yml_runs"
check "same tree, still queued" false
scenario; runs >"$FAKE/actions_workflows_release-check.yml_runs"
check "release-check never ran" false

scenario; echo '{"tree":{"sha":"t2"},"parents":[]}' >"$FAKE/git_commits_$head"
check "different tree" false
scenario; echo '{"behind_by":1}' >"$FAKE/compare_$parent...$head"
check "head did not hold all of main" false
scenario; echo '[{"event":"base_ref_changed"}]' >"$FAKE/issues_7_events"
check "base of the pull request changed" false
scenario; echo '[{"filename":".github/workflows/ci.yml"}]' >"$FAKE/pulls_7_files"
check "pull request changes a workflow" false
scenario; echo '[{"filename":"x","previous_filename":"scripts/release-decide.sh"}]' >"$FAKE/pulls_7_files"
check "pull request moves this script" false

scenario; echo '[]' >"$FAKE/commits_${merged}_pulls"
check "push with no pull request" false
scenario; echo "[$(pull 7 other)]" >"$FAKE/commits_${merged}_pulls"
check "pull request into another branch" false
scenario; echo "[$(pull 7 main),$(pull 8 main)]" >"$FAKE/commits_${merged}_pulls"
check "several pull requests" false
scenario; echo "[$(pull 7 main),$(pull 8 other)]" >"$FAKE/commits_${head}_pulls"
check "head shared by two pull requests" false

for missing in "git_commits_$merged" "commits_${merged}_pulls" "commits_${head}_pulls" "git_commits_$head" \
	"compare_$parent...$head" issues_7_events pulls_7_files actions_workflows_ci.yml_runs actions_workflows_release-check.yml_runs; do
	scenario; rm "$FAKE/$missing"
	check "API error on $missing" false
done
scenario; echo '{"message":"Not Found"}' >"$FAKE/git_commits_$merged"
check "an answer without a tree" false

exit "$fail"
