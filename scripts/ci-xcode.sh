#!/usr/bin/env bash
# Print DEVELOPER_DIR=<path> for $GITHUB_ENV: the Xcode that .xcode-version
# pins, as installed on a GitHub macOS runner. A runner image has several
# Xcodes side by side, and its default one is not always the pinned one.
# Fails when the image has no such Xcode, rather than building with another.
#
# Usage: scripts/ci-xcode.sh >> "$GITHUB_ENV"
set -euo pipefail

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
		echo "ci-xcode: Xcode $have at $app" >&2
		echo "DEVELOPER_DIR=$app/Contents/Developer"
		exit 0
	fi
done
echo "ci-xcode: no Xcode $want on this runner; it has:" >&2
find /Applications -maxdepth 1 -name 'Xcode*.app' >&2
exit 1
