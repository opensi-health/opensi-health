#!/bin/sh
# Prints the release this checkout is at: the newest "## vX.Y.Z" heading of
# CHANGELOG.md (release.yml tags main from the same heading), or "dev" when
# there is none. The Dockerfile and the Makefile use it when no tag is given.
set -eu
dir="$(dirname "$0")/.."
v="$(grep -m1 -oE '^## v[0-9]+\.[0-9]+\.[0-9]+' "$dir/CHANGELOG.md" 2>/dev/null | cut -c4- || true)"
echo "${v:-dev}"
