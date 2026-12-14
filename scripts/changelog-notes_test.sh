#!/usr/bin/env bash
# Tests for changelog-notes.sh. Run: bash scripts/changelog-notes_test.sh
set -uo pipefail

dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
tmp="$(mktemp -d)"
trap 'rm -rf "$tmp"' EXIT
fail=0

cat > "$tmp/CHANGELOG.md" <<'MD'
# Changelog

Intro.

## v1.2.0 (2026-12-14)

### Fixed

- One.

## v1.1.0 (2026-12-01)

- Two.

## v1.0.0

MD

check() { # name, want, args...
  local name="$1" want="$2"; shift 2
  local got; got="$(bash "$dir/changelog-notes.sh" "$@" 2>/dev/null)"
  if [ "$got" != "$want" ]; then
    printf 'FAIL %s:\n--- got\n%s\n--- want\n%s\n' "$name" "$got" "$want"; fail=1
  else
    echo "ok   $name"
  fi
}

check "newest section, heading left out" $'### Fixed\n\n- One.' v1.2.0 "$tmp/CHANGELOG.md"
check "older section stops at the next heading" "- Two." v1.1.0 "$tmp/CHANGELOG.md"
check "a prefix of another version is not it" "" v1.2 "$tmp/CHANGELOG.md"

for v in v9.9.9 v1.0.0; do
  if bash "$dir/changelog-notes.sh" "$v" "$tmp/CHANGELOG.md" >/dev/null 2>&1; then
    echo "FAIL $v: a missing or empty section must fail"; fail=1
  else
    echo "ok   $v fails"
  fi
done

# The real changelog has notes for its newest version.
newest="$(grep -m1 -oE '^## v[0-9]+\.[0-9]+\.[0-9]+' "$dir/../CHANGELOG.md" | cut -c4-)"
if bash "$dir/changelog-notes.sh" "$newest" >/dev/null; then echo "ok   CHANGELOG.md has notes for $newest"; else fail=1; fi

exit $fail
