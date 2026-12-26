#!/usr/bin/env bash
# Splits the browser tests into parts that can run at the same time, each
# against a server and database of its own.
#
#   bash smoke/parts.sh I N < names    prints the names of part I of N, one a line
#
# names is one test name a line, as `go test -list` prints them. Every name
# read is in exactly one part, so no test can fall between two. The weights in
# times.txt only balance the parts: a test that is not in it counts as 5 s.
# The same names and times give the same parts on every machine.
set -euo pipefail
export LC_ALL=C

part="${1:?part}" of="${2:?number of parts}"
[[ "$part" =~ ^[1-9][0-9]*$ && "$of" =~ ^[1-9][0-9]*$ ]] && [ "$part" -le "$of" ] ||
	{ echo "parts.sh: no part $part of $of" >&2; exit 2; }

times="$(dirname "${BASH_SOURCE[0]}")/times.txt"

awk -v times="$times" '
	BEGIN { while ((getline line < times) > 0) { split(line, f, " "); if (f[1] ~ /^Test/) w[f[1]] = f[2] } }
	/^Test/ { print (($1 in w) ? w[$1] : 5), $1 }
' | sort -k1,1gr -k2,2 | awk -v part="$part" -v of="$of" '
	{
		least = 1
		for (i = 2; i <= of; i++) if (load[i] + 0 < load[least] + 0) least = i
		load[least] += $1
		if (least == part) print $2
	}
'
