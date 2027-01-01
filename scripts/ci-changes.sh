#!/usr/bin/env bash
# Decide whether a change needs the native macOS lanes, the mutation runs
# and the screenshots. Prints `native=true|false`, `mutation=true|false`,
# `ratchet=true|false` and `screenshots=true|false` for $GITHUB_OUTPUT.
#
# Usage: scripts/ci-changes.sh <base-sha> <head-sha>
#        scripts/ci-changes.sh --files < paths
#        scripts/ci-changes.sh --mutation-files < paths
#
# The first form compares the merge base of base and head with head, so a
# moving master does not count as a change of the pull request, and prints
# all four lines. The ci workflow runs the native jobs (native-check,
# native-ui and native-min-os) on native=true and the mutation jobs
# (mutation-darwin and mutation-linux) on mutation=true or ratchet=true.
# ratchet=true means the change touches the mutation ratchet itself
# (scripts/mutation.sh, its go wrapper scripts/mutation-shim.sh,
# tools/go.mod or tools/go.sum), and the mutation jobs then sweep every
# package instead of the changed ones. screenshots=true means the change
# touches the README screenshots or what draws them, and the screenshots job
# takes them again. An unknown base (a new branch, a force push) counts as
# all four, so a lane is never skipped or narrowed by mistake. Any git
# failure is an error, never a "not native".
# The second form decides from a list of paths on standard input; the merge
# guard uses it with the master copy of this script and the paginated file
# list of a pull request, including the old names of renamed files.
# The third form prints `mutation=true` or `mutation=false`: whether the
# paths hold a file under cmd/ or internal/, or go.mod or go.sum, which
# needs the ci workflow's mutation jobs, mutation-darwin and mutation-linux.
# The merge guard uses it like the second.
#
# The ci workflow itself is a native path, so a change to the macOS jobs
# runs them.
set -euo pipefail

native_paths='^(apps/|cmd/|internal/|api/|go\.(mod|sum)$|mise\.(toml|lock)$|Makefile$|\.xcode-version$|\.github/workflows/ci\.yml$|scripts/(native-(check|xcode)\.sh|ci-xcode\.sh|bundle-helper\.sh|check-string-catalog\.py|seed-store\.py|verify-source-build\.py|reference\.py)$)'
mutation_paths='^(cmd/|internal/|go\.(mod|sum)$)'
ratchet_paths='^(scripts/mutation(-shim)?\.sh|tools/go\.(mod|sum))$'
screenshot_paths='^(docs/screenshots/|apps/macos/TasklineUITests/(ScreenshotTests|Support/VirtualDisplay)\.swift$|scripts/(screenshots|seed-store)\.py$)'

# decide NAME PATTERN PATHS prints NAME=true when a line of PATHS matches
# PATTERN and NAME=false when none does. The match ignores case, since a
# path that differs only in case names the same file on macOS.
decide() {
	if grep -qiE "$2" <<<"$3"; then
		echo "$1=true"
	else
		echo "$1=false"
	fi
}

case ${1:-} in
--files)
	paths=$(cat)
	decide native "$native_paths" "$paths"
	exit 0
	;;
--mutation-files)
	paths=$(cat)
	decide mutation "$mutation_paths" "$paths"
	exit 0
	;;
esac

base=${1:-}
head=${2:?head sha required}

if [[ -z $base || $base =~ ^0+$ ]] || ! git cat-file -e "$base^{commit}" 2>/dev/null; then
	echo "native=true"
	echo "mutation=true"
	echo "ratchet=true"
	echo "screenshots=true"
	exit 0
fi
git cat-file -e "$head^{commit}"

# A command substitution, not a pipe: with pipefail, `git diff | grep -q`
# fails when grep exits early, and that failure must not read as "no match".
changed=$(git diff --name-only "$base...$head")
decide native "$native_paths" "$changed"
decide mutation "$mutation_paths" "$changed"
decide ratchet "$ratchet_paths" "$changed"
decide screenshots "$screenshot_paths" "$changed"
