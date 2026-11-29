#!/usr/bin/env bash
# Run a command without network access. On Linux the command runs in a new
# network namespace with only loopback up, as the calling user, with no
# supplementary groups (so no docker.sock) and no_new_privs (so no sudo back
# out of the namespace). In CI a missing isolation is an error. Elsewhere,
# for example on macOS, which has no equivalent for an unprivileged process,
# it runs unchanged with a notice. Tests must not need the network
# (docs/quality-and-testing.md).
# Usage: scripts/offline.sh <command> [args...]
set -euo pipefail

if [[ $# -eq 0 ]]; then
	echo "usage: scripts/offline.sh <command> [args...]" >&2
	exit 2
fi

if [[ $(uname -s) != Linux ]] || ! command -v unshare >/dev/null || ! command -v setpriv >/dev/null || ! sudo -n true 2>/dev/null; then
	if [[ -n ${CI:-} || -n ${GITHUB_ACTIONS:-} ]]; then
		echo "offline: network isolation is required in CI but unshare, setpriv or passwordless sudo is missing" >&2
		exit 1
	fi
	echo "offline: network isolation is not available here; running without it" >&2
	exec "$@"
fi

uid=$(id -u)
gid=$(id -g)
# The inner shell brings up loopback, proves that the outside is unreachable,
# then drops back to the calling user with the caller's PATH.
exec sudo -E unshare --net -- bash -euo pipefail -c '
	ip link set lo up
	if getent ahosts proxy.golang.org >/dev/null 2>&1; then
		echo "offline: name resolution still works; isolation failed" >&2
		exit 3
	fi
	uid=$1 gid=$2 path=$3
	shift 3
	exec setpriv --reuid="$uid" --regid="$gid" --clear-groups --no-new-privs -- env "PATH=$path" "$@"
' offline "$uid" "$gid" "$PATH" "$@"
