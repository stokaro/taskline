#!/usr/bin/env bash
# Embed the Go helper in the app bundle and sign it (ADR 0001, "Required work
# in P1"). Xcode runs this as the last build phase of the Taskline target,
# before it signs the app, so the app's signature seals a signed helper.
#
# The helper is built by the Makefile (`make native-helper`), because Xcode
# has no Go toolchain on its PATH; TASKLINE_HELPER names the result. The copy
# is signed under a temporary name and then renamed over the old one, so a
# signed executable that a running core was started from is never rewritten
# in place (docs/architecture.md §5).
#
# Environment (set by Xcode): TASKLINE_HELPER, TASKLINE_HELPER_ID,
# TARGET_BUILD_DIR, CONTENTS_FOLDER_PATH, CODE_SIGNING_ALLOWED,
# EXPANDED_CODE_SIGN_IDENTITY or CODE_SIGN_IDENTITY.
set -euo pipefail

die() {
	echo "error: bundle-helper: $*" >&2
	exit 1
}

helper=${TASKLINE_HELPER:?}
id=${TASKLINE_HELPER_ID:?}
dest_dir="${TARGET_BUILD_DIR:?}/${CONTENTS_FOLDER_PATH:?}/Helpers"
dest="$dest_dir/taskline"

[[ -f $helper ]] || die "no helper at $helper; run \`make native-helper\` (or \`make native-app\`) first"
archs=$(lipo -archs "$helper" 2>/dev/null) || die "$helper is not a Mach-O executable"
[[ $archs == arm64 ]] || die "$helper is built for '$archs'; the app ships arm64 only"

mkdir -p "$dest_dir"
tmp=$(mktemp "$dest_dir/.taskline.XXXXXX")
trap 'rm -f "$tmp"' EXIT
cp "$helper" "$tmp"
chmod 0755 "$tmp"

if [[ ${CODE_SIGNING_ALLOWED:-YES} == YES ]]; then
	identity=${EXPANDED_CODE_SIGN_IDENTITY:-${CODE_SIGN_IDENTITY:--}}
	# Its own identifier and the hardened runtime; a secure timestamp is
	# for distribution signing, not for development builds.
	codesign --force --sign "$identity" --identifier "$id" --options runtime --timestamp=none "$tmp"
	codesign --verify --strict "$tmp"
fi

mv -f "$tmp" "$dest"
trap - EXIT
