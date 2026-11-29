#!/usr/bin/env bash
# Self-test of scripts/mutation-shim.sh, the `go` wrapper of the mutation
# ratchet, against a fake toolchain go whose last argument picks what it
# prints and how it exits. The wrapper must give gremlins 2 for a mutant that
# does not compile, 1 for a test failure and 0 for a pass, record every run it
# cannot judge in broken.log with exit code 125, and stop the process group of
# go test once gremlins has killed the wrapper. `make shell` runs it.
set -euo pipefail

root=$(git rev-parse --show-toplevel)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
shim=$tmp/shim
mkdir "$shim"
cp "$root/scripts/mutation-shim.sh" "$shim/go"
chmod 755 "$shim/go"
printf '%s\n' "$tmp/fakego" >"$shim/real"

cat >"$tmp/fakego" <<'FAKE'
#!/usr/bin/env bash
if [[ $1 != test ]]; then
	echo "fake go $*"
	exit 3
fi
case ${!#} in
example.com/m/pass)
	printf 'ok  \texample.com/m/pass\t0.010s\n'
	;;
example.com/m/fail)
	printf -- '--- FAIL: TestSum (0.00s)\n    sum_test.go:9: got 3\nFAIL\nFAIL\texample.com/m/fail\t0.012s\nFAIL\n'
	exit 1
	;;
example.com/m/build | ./...)
	printf '# example.com/m/build\nbuild/sum.go:7:14: invalid operation: operator - not defined on s (variable of type string)\nFAIL\texample.com/m/build [build failed]\nFAIL\n'
	exit 1
	;;
example.com/m/setup)
	printf '# example.com/m/setup\nsetup/sum.go:3:8: package example.com/m/gone is not in std\nFAIL\texample.com/m/setup [setup failed]\nFAIL\n'
	exit 1
	;;
example.com/m/linker)
	printf '# example.com/m/linker\n/usr/local/go/pkg/tool/linux_amd64/link: signal: killed\nFAIL\texample.com/m/linker [build failed]\nFAIL\n'
	exit 1
	;;
example.com/m/nodiagnostic)
	printf '# example.com/m/nodiagnostic\nFAIL\texample.com/m/nodiagnostic [build failed]\nFAIL\n'
	exit 1
	;;
example.com/m/compilekilled)
	printf '# example.com/m/compilekilled\ncompilekilled/sum.go:7:14: syntax error: unexpected newline\ncompile: signal: killed\nFAIL\texample.com/m/compilekilled [build failed]\nFAIL\n'
	exit 1
	;;
example.com/m/toolsignal)
	printf '# example.com/m/toolsignal\ntoolsignal/sum.go:7:14: syntax error: unexpected newline\n%s\nFAIL\texample.com/m/toolsignal [build failed]\nFAIL\n' "$SIGNAL_LINE"
	exit 1
	;;
example.com/m/signalword)
	printf '# example.com/m/signalword\nsignalword/sum.go:7:14: invalid operation: "signal: " - n (mismatched types untyped string and int)\nFAIL\texample.com/m/signalword [build failed]\nFAIL\n'
	exit 1
	;;
example.com/m/host)
	printf '# example.com/m/host\nhost/sum.go:3:8: could not import fmt (open /tmp/fmt.a: %s)\nFAIL\texample.com/m/host [build failed]\nFAIL\n' "$HOST_ERROR"
	exit 1
	;;
example.com/m/notimed)
	printf 'FAIL\texample.com/m/notimed\t(unknown)\nFAIL\n'
	exit 1
	;;
example.com/m/disk)
	printf '# example.com/m/disk\ndisk/sum.go:3:8: could not import fmt (open /tmp/fmt.a: no space left on device)\nFAIL\texample.com/m/disk [build failed]\nFAIL\n'
	exit 1
	;;
example.com/m/dependency)
	printf '# example.com/m/dep\ndep/dep.go:7:14: undefined: x\nFAIL\texample.com/m/dep [build failed]\nFAIL\n'
	exit 1
	;;
example.com/m/usage)
	printf 'flag provided but not defined: -cpu 2\n'
	exit 2
	;;
example.com/m/hang)
	sleep 300 &
	echo "$$" >"${0%/*}/hang.tmp"
	mv "${0%/*}/hang.tmp" "${0%/*}/hang.pid"
	wait
	;;
*)
	exit 99
	;;
esac
FAKE
chmod 755 "$tmp/fakego"

failures=0
fail() {
	echo "FAIL  $*" >&2
	failures=$((failures + 1))
}

# entries prints how many runs broken.log holds.
entries() {
	if [[ -e $shim/broken.log ]]; then
		grep -c '^== go ' "$shim/broken.log" || true
	else
		echo 0
	fi
}

# expect NAME EXIT RECORDED ARGS... runs the wrapper with ARGS and requires
# exit code EXIT and RECORDED new entries in broken.log.
expect() {
	local name=$1 want=$2 recorded=$3 before rc=0
	shift 3
	before=$(entries)
	"$shim/go" "$@" >"$tmp/out" 2>&1 </dev/null || rc=$?
	if ((rc != want)); then
		fail "$name: exit code $rc, want $want; output:"
		cat "$tmp/out" >&2
	elif (($(entries) - before != recorded)); then
		fail "$name: broken.log grew by $(($(entries) - before)) runs, want $recorded"
	else
		echo "ok    $name: exit code $rc"
	fi
}

args=(test -timeout 1m -failfast)
expect "a pass" 0 0 "${args[@]}" example.com/m/pass
expect "a test failure" 1 0 "${args[@]}" example.com/m/fail
grep -q 'sum_test.go:9: got 3' "$tmp/out" || fail "the output of go test is not printed"
expect "a compile error" 2 0 "${args[@]}" example.com/m/build
expect "a setup failure" 125 1 "${args[@]}" example.com/m/setup
expect "a build failure without a diagnostic" 125 1 "${args[@]}" example.com/m/linker
expect "a build failure without a diagnostic or a signal" 125 1 "${args[@]}" example.com/m/nodiagnostic
expect "a diagnostic from a compiler that was killed" 125 1 "${args[@]}" example.com/m/compilekilled
for line in "/usr/local/go/pkg/tool/darwin_arm64/compile: signal: segmentation fault (core dumped)" \
	"/opt/go root/pkg/tool/linux_amd64/asm: signal: trace/breakpoint trap" \
	"go build example.com/m/toolsignal: /usr/local/go/pkg/tool/linux_amd64/vet: signal: terminated"; do
	SIGNAL_LINE=$line expect "a diagnostic next to \"$line\"" 125 1 "${args[@]}" example.com/m/toolsignal
done
expect "a compile error that quotes \"signal: \"" 2 0 "${args[@]}" example.com/m/signalword
expect "a build failure on a full disk" 125 1 "${args[@]}" example.com/m/disk
for error in "input/output error" "read-only file system" "disk quota exceeded" "too many open files" "cannot allocate memory"; do
	HOST_ERROR=$error expect "a diagnostic with $error" 125 1 "${args[@]}" example.com/m/host
done
expect "a FAIL line of the package without a time" 125 1 "${args[@]}" example.com/m/notimed
expect "a build failure of another package" 125 1 "${args[@]}" example.com/m/dependency
expect "exit code 2 of go test itself" 125 1 "${args[@]}" example.com/m/usage
expect "a coverage run over a pattern" 1 0 test -cover -coverprofile "$tmp/cover.out" ./...
grep -q 'build/sum.go:7:14' "$tmp/out" || fail "the output of a failing coverage run is not printed"
expect "another go command" 3 0 env GOOS
grep -qx 'fake go env GOOS' "$tmp/out" || fail "another go command does not reach the toolchain's go"
grep -q '^== go test .*example.com/m/setup (exit 1)$' "$shim/broken.log" || fail "broken.log does not name the command"
grep -q 'package example.com/m/gone is not in std' "$shim/broken.log" || fail "broken.log does not hold the output"

# stopped NAME SIGNAL GROUP starts a go test that hangs, sends SIGNAL to the
# wrapper, or with GROUP true to the wrapper's whole process group as a
# terminal's Ctrl-C would, and requires the process group of go test, here
# the fake go and its sleep, to be gone within 10 s.
stopped() {
	local name=$1 signal=$2 group=$3 wrapper target pgid
	rm -f "$tmp/hang.pid"
	if [[ $group == true ]]; then
		set -m
	fi
	"$shim/go" "${args[@]}" example.com/m/hang >/dev/null 2>&1 </dev/null &
	wrapper=$!
	set +m
	target=$wrapper
	if [[ $group == true ]]; then
		target=-$wrapper
	fi
	for _ in $(seq 100); do
		if [[ -s $tmp/hang.pid ]]; then
			break
		fi
		sleep 0.1
	done
	if ! read -r pgid <"$tmp/hang.pid" 2>/dev/null || ! kill -0 -- "-$pgid" 2>/dev/null; then
		fail "$name: the hanging go test did not start"
		kill -KILL "$wrapper" 2>/dev/null || true
		wait "$wrapper" 2>/dev/null || true
		return
	fi
	kill "-$signal" -- "$target"
	wait "$wrapper" 2>/dev/null || true
	for _ in $(seq 100); do
		if ! kill -0 -- "-$pgid" 2>/dev/null; then
			break
		fi
		sleep 0.1
	done
	if kill -0 -- "-$pgid" 2>/dev/null; then
		fail "$name: process group $pgid of go test outlived the wrapper by 10 s"
		kill -KILL -- "-$pgid" 2>/dev/null || true
	else
		echo "ok    $name: the process group of go test is gone"
	fi
}

# gremlins ends a mutant past its budget with SIGKILL.
stopped "a wrapper killed by gremlins" KILL false
stopped "TERM to the wrapper's process group" TERM true

if ((failures > 0)); then
	echo "mutation-shim-test: $failures failure(s)" >&2
	exit 1
fi
