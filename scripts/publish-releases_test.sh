#!/usr/bin/env bash
# Tests for scripts/publish-releases.sh, in a throwaway git repository with a
# stand-in for gh. Run by the ci workflow and by hand:
#
#   bash scripts/publish-releases_test.sh
set -uo pipefail

SCRIPT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/publish-releases.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

fails=0
ok() { printf 'ok   %s\n' "$*"; }
bad() { printf 'FAIL %s\n' "$*"; fails=$((fails + 1)); }

# gh stand-in: lists the Releases in $STUB/releases, records every other call
# in $STUB/calls.
mkdir -p "$WORK/bin"
cat >"$WORK/bin/gh" <<'EOF'
#!/usr/bin/env bash
if [ "$1 $2" = "api repos/o/r/releases?per_page=100" ]; then
	cat "$STUB/releases"
	exit 0
fi
printf '%s\n' "$*" >>"$STUB/calls"
EOF
chmod +x "$WORK/bin/gh"

# A repository with three commits on main, one off main, and a bare origin.
setup() {
	rm -rf "$WORK/repo" "$WORK/origin.git" "$WORK/stub"
	mkdir -p "$WORK/stub" "$WORK/repo/scripts" "$WORK/repo/docs/releases"
	: >"$WORK/stub/releases"
	: >"$WORK/stub/calls"
	git init -q --bare "$WORK/origin.git"
	cd "$WORK/repo" || exit 1
	git init -q -b main
	git config user.email t@example.com
	git config user.name test
	git config push.negotiate false
	cp "$SCRIPT" scripts/
	for n in 1 2 3; do
		echo "$n" >file && git add -A && git commit -qm "c$n"
	done
	git remote add origin "$WORK/origin.git"
	git push -q origin main
	git fetch -q origin
	git checkout -q -b side
	echo side >file && git commit -qam side
	git checkout -q main
}

sha() { git rev-parse "$1"; }
short() { git rev-parse --short=7 "$1"; }
run() { STUB="$WORK/stub" GH="$WORK/bin/gh" GITHUB_REPOSITORY=o/r GITHUB_ACTIONS= bash scripts/publish-releases.sh "$@" >"$WORK/out" 2>&1; }

# 1. Notes naming a commit on main: the tag lands on that commit, not on
#    main's head, and the Release is made, Latest, and the checks are started
#    on the tag.
setup
echo "Live on opensi.health (revision 1, commit $(short HEAD~1)). Tests passed." >docs/releases/v1.0.0.md
if run && [ "$(git ls-remote origin refs/tags/v1.0.0^{} | cut -f1)" = "$(sha HEAD~1)" ] &&
	grep -q 'releases -f tag_name=v1.0.0 -f name=v1.0.0 -F body=@docs/releases/v1.0.0.md -f make_latest=true' "$WORK/stub/calls" &&
	grep -q 'workflows/ci.yml/dispatches -f ref=v1.0.0' "$WORK/stub/calls" &&
	grep -q 'workflows/release-check.yml/dispatches -f ref=v1.0.0' "$WORK/stub/calls"; then
	ok "tags the named commit, publishes the Release as Latest, starts ci and release-check on the tag"
else
	bad "named commit: $(cat "$WORK/out" "$WORK/stub/calls")"
fi

# 2. --dry-run changes nothing.
setup
echo "Live (commit $(short HEAD))." >docs/releases/v1.0.0.md
if run --dry-run && grep -q 'would tag' "$WORK/out" && [ -z "$(git ls-remote origin 'refs/tags/*')" ] && [ ! -s "$WORK/stub/calls" ]; then
	ok "--dry-run tags and publishes nothing"
else
	bad "dry run: $(cat "$WORK/out" "$WORK/stub/calls")"
fi

# 3. A Release that exists is left alone.
setup
echo "Live (commit $(short HEAD))." >docs/releases/v1.0.0.md
echo v1.0.0 >"$WORK/stub/releases"
if run && [ ! -s "$WORK/stub/calls" ] && [ -z "$(git ls-remote origin 'refs/tags/*')" ]; then
	ok "an existing Release is not made again"
else
	bad "existing Release: $(cat "$WORK/out" "$WORK/stub/calls")"
fi

# 4. Notes with no commit and no tag are refused, and nothing is tagged.
setup
echo "Live on opensi.health." >docs/releases/v1.0.0.md
if ! run && grep -q 'names no commit' "$WORK/out" && [ ! -s "$WORK/stub/calls" ]; then
	ok "notes with no commit and no tag are refused"
else
	bad "no commit: $(cat "$WORK/out")"
fi

# 5. A commit that is not on main is refused.
setup
echo "Live (commit $(short side))." >docs/releases/v1.0.0.md
if ! run && grep -q 'is not on main' "$WORK/out" && [ -z "$(git ls-remote origin 'refs/tags/*')" ]; then
	ok "a commit off main is refused"
else
	bad "off main: $(cat "$WORK/out")"
fi

# 6. An existing tag on another commit than the notes name is refused.
setup
git tag -a v1.0.0 -m v1.0.0 HEAD~2
echo "Live (commit $(short HEAD))." >docs/releases/v1.0.0.md
if ! run && grep -q 'the tag is on' "$WORK/out" && [ ! -s "$WORK/stub/calls" ]; then
	ok "a tag on another commit than the notes name is refused"
else
	bad "tag mismatch: $(cat "$WORK/out")"
fi

# 7. An existing tag with notes naming no commit gets its Release, and no
#    checks are started (no tag was made).
setup
git tag -a v1.0.0 -m v1.0.0 HEAD~2
echo "Live on opensi.health." >docs/releases/v1.0.0.md
if run && grep -q 'tag_name=v1.0.0' "$WORK/stub/calls" && ! grep -q dispatches "$WORK/stub/calls"; then
	ok "an existing tag gets its Release and starts no checks"
else
	bad "existing tag: $(cat "$WORK/out" "$WORK/stub/calls")"
fi

# 8. A held version is titled "(not deployed)" and is never Latest; the
#    highest deployed one is; the checks start on the highest new tag only.
setup
echo "Live (commit $(short HEAD~2))." >docs/releases/v1.0.0.md
echo "Live (commit $(short HEAD~1))." >docs/releases/v1.1.0.md
echo "**Not deployed.** Held (commit $(short HEAD))." >docs/releases/v1.2.0.md
echo "Live (commit $(short HEAD))." >docs/releases/v1.10.0.md
if run &&
	grep -q 'name=v1.0.0 .*make_latest=false' "$WORK/stub/calls" &&
	grep -q 'name=v1.2.0 (not deployed) .*make_latest=false' "$WORK/stub/calls" &&
	grep -q 'name=v1.10.0 .*make_latest=true' "$WORK/stub/calls" &&
	[ "$(grep -c dispatches "$WORK/stub/calls")" = 2 ] && grep -q 'dispatches -f ref=v1.10.0' "$WORK/stub/calls"; then
	ok "versions sort as numbers; held one is not Latest; checks start on the newest tag only"
else
	bad "ordering: $(cat "$WORK/out" "$WORK/stub/calls")"
fi

# 9. A notes file not named vX.Y.Z.md is an error.
setup
echo "Live (commit $(short HEAD))." >docs/releases/v1.0.md
if ! run && grep -q 'is not named vX.Y.Z.md' "$WORK/out"; then
	ok "a notes file with a bad name is refused"
else
	bad "bad name: $(cat "$WORK/out")"
fi

if [ "$fails" -gt 0 ]; then
	printf '%d failed\n' "$fails"
	exit 1
fi
echo "all passed"
