#!/usr/bin/env bash
# May the release of a commit on main skip the full test suites, because they
# already passed on exactly this code in its pull request?
#
#   GITHUB_REPOSITORY=owner/repo GITHUB_SHA=<commit> GH_TOKEN=... bash scripts/release-decide.sh
#
# Prints `skip=true` or `skip=false` on stdout (and to $GITHUB_OUTPUT), and the
# reason on stderr (and to $GITHUB_STEP_SUMMARY). It only reads.
#
# skip=true needs all of these; anything else, and any question it cannot get
# an answer to, is skip=false:
#
#   - exactly one merged pull request into main has this commit as its merge
#     commit, and its head commit belongs to no other pull request
#   - the commit's tree is the tree of that head commit
#   - the commit's parent is an ancestor of the head, and the pull request's
#     base was never changed: so the pull request runs, which test the head
#     merged into its base, tested that same tree
#   - the pull request changes no workflow and not this script
#   - every pull_request run of ci.yml and of release-check.yml for the head
#     commit succeeded, and at its first attempt
set -uo pipefail

repo="${GITHUB_REPOSITORY:?}" sha="${GITHUB_SHA:?}"

answer() { # skip, reason
	echo "skip=$1"
	[ -n "${GITHUB_OUTPUT:-}" ] && echo "skip=$1" >>"$GITHUB_OUTPUT"
	local say="release of ${sha:0:12}: skip full tests: $1 ($2)"
	echo "$say" >&2
	[ -n "${GITHUB_STEP_SUMMARY:-}" ] && echo "$say" >>"$GITHUB_STEP_SUMMARY"
	exit 0
}
full() { answer false "$1"; }

# get PATH FILTER: the filtered answer of one API call. A call that fails, or
# an answer without what the filter reads, fails.
get() {
	local body
	body="$(gh api "repos/$repo/$1")" || return 1
	jq -er "$2" <<<"$body"
}

# all PATH FILTER: the same, over every page of a list.
every() {
	local body
	body="$(gh api --paginate "repos/$repo/$1")" || return 1
	jq -rs "add // [] | $2" <<<"$body"
}

commit="$(get "git/commits/$sha" '[.tree.sha, .parents[0].sha] | if all then join(" ") else empty end')" || full "cannot read the commit"
read -r tree parent <<<"$commit"

prs="$(every "commits/$sha/pulls" "[.[] | select(.merged_at != null and .base.ref == \"main\" and .merge_commit_sha == \"$sha\")]
	| map(\"\(.number) \(.head.sha)\") | .[]")" || full "cannot list its pull requests"
[ -n "$prs" ] || full "no merged pull request has it as its merge commit"
[ "$(wc -l <<<"$prs")" -eq 1 ] || full "several pull requests have it as their merge commit"
read -r pr head <<<"$prs"

sharing="$(every "commits/$head/pulls" "[.[] | select(.head.sha == \"$head\")] | length")" || full "cannot list the pull requests of the head"
[ "$sharing" = 1 ] || full "the head of #$pr belongs to $sharing pull requests"

head_tree="$(get "git/commits/$head" .tree.sha)" || full "cannot read the head of #$pr"
[ "$tree" = "$head_tree" ] || full "the tree differs from the head of #$pr"

behind="$(get "compare/$parent...$head" .behind_by)" || full "cannot compare the parent with the head of #$pr"
[ "$behind" = 0 ] || full "the head of #$pr did not hold all of main"

retargeted="$(every "issues/$pr/events" '[.[] | select(.event == "base_ref_changed" or .event == "automatic_base_change_succeeded")] | length')" ||
	full "cannot read the events of #$pr"
[ "$retargeted" = 0 ] || full "the base of #$pr was changed"

# The API lists at most 3000 files of a pull request.
files="$(every "pulls/$pr/files?per_page=100" 'map(.filename, .previous_filename // empty) | .[]')" || full "cannot list the files of #$pr"
[ -n "$files" ] && [ "$(wc -l <<<"$files")" -lt 3000 ] || full "cannot see every file of #$pr"
if grep -qE '^(\.github/workflows/|scripts/release-decide\.sh$)' <<<"$files"; then
	full "#$pr changes a workflow or this decision"
fi

# The workflow file names the runs, so another workflow called the same does
# not count.
for workflow in ci.yml release-check.yml; do
	state="$(get "actions/workflows/$workflow/runs?head_sha=$head&event=pull_request&per_page=100" \
		'.workflow_runs | if length == 0 then "none" else (map(if .conclusion == "success" and .run_attempt > 1 then "passed only when run again" else .conclusion // .status end) | map(select(. != "success")) | first // "success") end')" ||
		full "cannot read the runs of $workflow"
	[ "$state" = success ] || full "$workflow on the head of #$pr: $state"
done

answer true "ci and release-check passed on the same tree in #$pr"
