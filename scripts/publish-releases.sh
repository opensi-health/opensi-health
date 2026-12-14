#!/usr/bin/env bash
# Tags and GitHub Releases from the notes in docs/releases, with no developer
# machine: the release-publish workflow runs this on every push to main that
# touches docs/releases.
#
#   bash scripts/publish-releases.sh            # create what is missing
#   bash scripts/publish-releases.sh --dry-run  # say what it would do, change nothing
#
# For each docs/releases/vX.Y.Z.md whose Release does not exist yet:
#
# 1. The tag. If vX.Y.Z already exists it is kept, and the notes' commit (if
#    they name one) must be the commit it points at. Otherwise the tag is made
#    on the commit the notes' first line names ("... commit 1a2b3c4 ..."),
#    which must be on main. Notes with no commit and no tag are an error: the
#    tag would otherwise land on whatever main is now, which is not what was
#    tested and deployed.
# 2. The Release, titled vX.Y.Z, with the notes as its text. Notes whose first
#    line starts with "**Not deployed" are titled "vX.Y.Z (not deployed)" and
#    are never Latest. The highest deployed version is Latest.
#
# A tag pushed with the workflow's own token starts no other workflow, so for
# the highest tag this run creates it starts ci (image to ghcr.io) and
# release-check (Chrome walkthrough) on that tag by workflow_dispatch, which is
# the one event such a token may start.
#
# Environment: GITHUB_REPOSITORY (owner/name), MAIN_REF (default origin/main),
# GH (default gh; tests put a stub here).
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$ROOT" || exit 1

DRY=0
[ "${1:-}" = "--dry-run" ] && DRY=1

REPO="${GITHUB_REPOSITORY:-opensi-health/opensi-health}"
MAIN_REF="${MAIN_REF:-origin/main}"
GH="${GH:-gh}"

say() { printf '[publish-releases] %s\n' "$*"; }
problems=0
problem() {
	printf '[publish-releases] ERROR: %s\n' "$*" >&2
	[ -n "${GITHUB_ACTIONS:-}" ] && printf '::error::%s\n' "$*"
	problems=$((problems + 1))
}

git rev-parse --verify -q "$MAIN_REF^{commit}" >/dev/null || {
	problem "$MAIN_REF is not a commit here (fetch main first)"
	exit 1
}

# Releases that exist, one tag name per line.
existing="$("$GH" api "repos/$REPO/releases?per_page=100" --jq '.[].tag_name')" || {
	problem "could not list the Releases of $REPO"
	exit 1
}

has_release() { printf '%s\n' "$existing" | grep -qxF "$1"; }
not_deployed() { head -n1 "$1" | grep -q '^\*\*Not deployed'; }

mapfile -t versions < <(
	for f in docs/releases/v*.md; do
		[ -e "$f" ] || continue
		v="$(basename "$f" .md)"
		if [[ "$v" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
			echo "$v"
		else
			echo "BAD:$f"
		fi
	done | sort -V
)

latest=""
for v in "${versions[@]}"; do
	case "$v" in BAD:*) problem "${v#BAD:} is not named vX.Y.Z.md" && continue ;; esac
	not_deployed "docs/releases/$v.md" || latest="$v"
done

newest_new_tag=""
for v in "${versions[@]}"; do
	case "$v" in BAD:*) continue ;; esac
	notes="docs/releases/$v.md"

	if has_release "$v"; then
		continue
	fi

	named="$(head -n1 "$notes" | grep -oE 'commit [0-9a-f]{7,40}' | head -n1 | cut -d' ' -f2)"
	tagged="$(git rev-parse -q --verify "refs/tags/$v^{commit}" 2>/dev/null)"

	if [ -n "$tagged" ]; then
		if [ -n "$named" ] && [ "${tagged#"$named"}" = "$tagged" ]; then
			problem "$v: the tag is on ${tagged:0:12}, but its notes name commit $named"
			continue
		fi
		target="$tagged"
	else
		if [ -z "$named" ]; then
			problem "$v: no tag, and the first line of $notes names no commit (write \"commit <sha>\" there)"
			continue
		fi

		target="$(git rev-parse -q --verify "$named^{commit}" 2>/dev/null)"
		if [ -z "$target" ]; then
			problem "$v: commit $named in $notes is not in this repository"
			continue
		fi

		if ! git merge-base --is-ancestor "$target" "$MAIN_REF"; then
			problem "$v: commit $named is not on main"
			continue
		fi
	fi

	title="$v"
	make_latest=false
	if not_deployed "$notes"; then
		title="$v (not deployed)"
	elif [ "$v" = "$latest" ]; then
		make_latest=true
	fi

	if [ "$DRY" = 1 ]; then
		if [ -n "$tagged" ]; then
			say "$v: would create the Release \"$title\" on the existing tag (${target:0:12}), latest=$make_latest"
		else
			say "$v: would tag ${target:0:12} and create the Release \"$title\", latest=$make_latest"
		fi
		continue
	fi

	if [ -z "$tagged" ]; then
		if ! git tag -a "$v" -m "$v" "$target" || ! git push origin "refs/tags/$v"; then
			problem "$v: could not create or push the tag on ${target:0:12}"
			git tag -d "$v" >/dev/null 2>&1
			continue
		fi
		say "$v: tagged ${target:0:12}"
		newest_new_tag="$v"
	fi

	if ! "$GH" api -X POST "repos/$REPO/releases" -f tag_name="$v" -f name="$title" \
		-F body=@"$notes" -f make_latest="$make_latest" --jq .html_url; then
		problem "$v: could not create the Release"
		continue
	fi
	say "$v: Release \"$title\" published, latest=$make_latest"
done

if [ "$DRY" = 0 ] && [ -n "$newest_new_tag" ]; then
	for wf in ci.yml release-check.yml; do
		if "$GH" api -X POST "repos/$REPO/actions/workflows/$wf/dispatches" -f ref="$newest_new_tag" >/dev/null; then
			say "$newest_new_tag: started $wf on the tag"
		else
			# A tag on a commit whose workflow has no workflow_dispatch can't be
			# started this way. The Release stands; the run is what is missing.
			say "$newest_new_tag: could not start $wf on the tag (no workflow_dispatch at that commit?)"
			[ -n "${GITHUB_ACTIONS:-}" ] && printf '::warning::%s: %s was not started on the tag\n' "$newest_new_tag" "$wf"
		fi
	done
fi

if [ "$problems" -gt 0 ]; then
	say "$problems problem(s); see above"
	exit 1
fi
say "done"
