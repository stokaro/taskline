#!/usr/bin/env bash
# Select the Xcode that .xcode-version pins on a GitHub macOS runner, and
# print DEVELOPER_DIR=<path> for $GITHUB_ENV. A runner image has several
# Xcodes side by side, and its default one is not always the pinned one.
# The selection is system-wide (xcode-select --switch), because processes
# that do not inherit DEVELOPER_DIR use it too: a unit test runs Python
# through the /usr/bin/python3 shim, which asks the selected Xcode. Fails
# when the image has no such Xcode, rather than building with another.
# It runs only in GitHub Actions, so it never changes a developer's Mac.
#
# Usage: scripts/ci-xcode.sh >> "$GITHUB_ENV"
set -euo pipefail

[[ ${GITHUB_ACTIONS:-} == true ]] || {
	echo "ci-xcode: this selects the system's Xcode, so it runs only in GitHub Actions" >&2
	exit 1
}

cd "$(git rev-parse --show-toplevel)"
want=$(tr -d '[:space:]' <.xcode-version)
[[ $want =~ ^[0-9]+(\.[0-9]+)+$ ]] || {
	echo "ci-xcode: .xcode-version holds \"$want\", not a version" >&2
	exit 1
}
for app in "/Applications/Xcode_$want.app" "/Applications/Xcode_$want.0.app" \
	"/Applications/Xcode-$want.app" "/Applications/Xcode-$want.0.app"; do
	[[ -d $app ]] || continue
	have=$(DEVELOPER_DIR=$app/Contents/Developer xcodebuild -version | sed -n 's/^Xcode //p')
	if [[ $have == "$want" ]]; then
		sudo xcode-select --switch "$app/Contents/Developer"
		echo "ci-xcode: selected Xcode $have at $app" >&2
		echo "DEVELOPER_DIR=$app/Contents/Developer"
		exit 0
	fi
done
echo "ci-xcode: no Xcode $want on this runner; it has:" >&2
find /Applications -maxdepth 1 -name 'Xcode*.app' >&2
exit 1
