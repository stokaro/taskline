#!/usr/bin/env bash
# Run every fuzz target in the module for a fixed time each.
# Usage: scripts/fuzz.sh [fuzztime]   (default 10s; the weekly lane uses longer)
set -euo pipefail

fuzztime=${1:-10s}
root=$(git rev-parse --show-toplevel)
cd "$root"

# Each line: <package directory> <FuzzName>
targets=$(git ls-files --cached --others --exclude-standard -- '*_test.go' | xargs grep -HoE '^func Fuzz[A-Za-z0-9_]+\(' 2>/dev/null |
	sed -E 's#^(.*)/[^/]+_test\.go:func (Fuzz[A-Za-z0-9_]+)\($#\1 \2#' | sort -u || true)

if [[ -z $targets ]]; then
	echo "fuzz: no fuzz targets in the module yet"
	exit 0
fi

count=0
while read -r dir name; do
	echo "fuzz: ./$dir $name for $fuzztime"
	go test -run='^$' -fuzz="^${name}\$" -fuzztime="$fuzztime" "./$dir"
	count=$((count + 1))
done <<<"$targets"
echo "fuzz: $count target(s) passed"
