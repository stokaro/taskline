#!/usr/bin/env bash
# The `go` that scripts/mutation.sh puts first on gremlins' PATH; see
# write_shim there. mutation.sh copies this file to DIR/go and writes the
# absolute path of the toolchain's go to DIR/real. Every call but `go test`
# runs that go unchanged.
#
# gremlins v0.6.0 decides a mutant's status from the exit code of `go test`
# alone: 1 is killed, 2 is not viable, any other code is lived
# (go-gremlins/gremlins#321). `go test` exits 1 when the package does not
# build, and also when the toolchain or the host fails, so this wrapper maps
# the exit code of a mutant's run, which names one package as its last
# argument:
#   0    the tests passed: lived;
#   1    the tests ran and failed ("FAIL <package> <time>"): killed;
#   2    "FAIL <package> [build failed]" with a compiler or vet diagnostic
#        (file.go:line:column:) and no sign that the toolchain or the host
#        failed: no line that ends in go's report of a process that died,
#        "<command>: signal: <name>", no full disk, I/O error, read-only
#        file system, exhausted quota, file descriptors or memory. Then the
#        mutant does not compile;
#   125  anything else: a setup failure, a build failure without a diagnostic
#        or of another package, any other exit code of go test, or a failure
#        of this wrapper. The command and its output are appended to
#        DIR/broken.log, and the ratchet fails while that file is not empty,
#        so a broken toolchain or host never passes as a verdict on a mutant.
# A `go test` over a pattern, such as gremlins' coverage run over ./pkg/...,
# keeps go's exit code. Every `go test` prints its output when it ends, so
# gremlins can show why a coverage run failed.
#
# go test runs in a process group of its own. gremlins ends a mutant past its
# budget with SIGKILL, which this wrapper cannot catch, so a watchdog kills
# that process group once the wrapper is gone; otherwise the run would go on
# until its own -timeout. The watchdog ignores INT, TERM and HUP: they reach
# the wrapper's process group, not that of go test, so the watchdog must
# outlive the wrapper to stop it.
dir=$(dirname -- "${BASH_SOURCE[0]}")
broken=$dir/broken.log
if ! IFS= read -r real <"$dir/real" || [[ -z $real ]]; then
	echo "== go $*: no path of the toolchain's go in $dir/real" >>"$broken"
	exit 125
fi
if [[ ${1-} != test ]]; then
	exec "$real" "$@"
fi
if ! out=$(mktemp "$dir/out.XXXXXX"); then
	echo "== go $*: mktemp failed" >>"$broken"
	exit 125
fi
set -m
"$real" "$@" >"$out" 2>&1 &
child=$!
set +m
(
	trap '' INT TERM HUP
	while kill -0 "$$" 2>/dev/null; do
		sleep 1
	done
	kill -KILL -- "-$child" 2>/dev/null
) </dev/null >/dev/null 2>&1 &
watchdog=$!
wait "$child"
rc=$?
# The watchdog ignores TERM, so only KILL stops it; reaping it here keeps the
# shell from reporting the kill.
{ kill -KILL "$watchdog" && wait "$watchdog"; } 2>/dev/null
cat "$out"
pkg=${!#}
if [[ $pkg != *...* ]]; then
	# The verdicts of go test on the tested package: "ran" for a test run
	# that failed, "build" for a build failure, "other" for anything else.
	kind=$(awk -v p="$pkg" '$1 == "FAIL" && $2 == p {
		if (NF == 3 && $3 ~ /^[0-9]+(\.[0-9]+)?s$/) print "ran"
		else if (NF == 4 && $3 == "[build" && $4 == "failed]") print "build"
		else print "other"
	}' "$out")
	if ((rc == 1)) && [[ $kind == ran ]]; then
		:
	elif ((rc == 1)) && [[ $kind == build ]] && grep -Eq '\.go:[0-9]+:[0-9]+: ' "$out" &&
		! grep -Eq ': signal: [^:]+$' "$out" &&
		! grep -Eiq 'no space left on device|input/output error|read-only file system|disk quota exceeded|too many open files|cannot allocate memory' "$out"; then
		rc=2
	elif ((rc != 0)); then
		{
			echo "== go $* (exit $rc)"
			cat "$out"
		} >>"$broken"
		rc=125
	fi
fi
rm -f "$out"
exit "$rc"
