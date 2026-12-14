#!/usr/bin/env bash
# Prints the notes of one release from CHANGELOG.md: the lines under its
# "## vX.Y.Z" heading, up to the next "## " heading, without the heading
# itself. Exits non-zero, printing nothing, when the changelog has no such
# heading or the section is empty: a tag is never released without notes.
#
#   bash scripts/changelog-notes.sh v0.1.0 [CHANGELOG.md]
set -euo pipefail

tag="${1:?usage: changelog-notes.sh vX.Y.Z [CHANGELOG.md]}"
file="${2:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/CHANGELOG.md}"

notes="$(awk -v tag="$tag" '
  /^## / { if (inside) exit; split($0, h, " "); if (h[2] == tag) { inside = 1; next } }
  inside { print }
' "$file" | sed -e '/./,$!d' | sed -e ':a' -e '/^\n*$/{$d;N;ba' -e '}')"

if [ -z "${notes//[[:space:]]/}" ]; then
  echo "changelog-notes: no notes for $tag in $file" >&2
  exit 1
fi

printf '%s\n' "$notes"
