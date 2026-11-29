#!/usr/bin/env bash
# Prove that the guardrails still fire. Probe files that break each rule are
# placed in a temporary copy of the working tree (tracked and untracked files,
# not ignored ones), which is then linted and graph-checked. Every rule must
# report its probe, and every path exemption must hold only where it is meant
# to, so a configuration change cannot disable a guardrail unnoticed. The real
# tree is never modified, so this can run next to other targets.
set -euo pipefail

root=$(git rev-parse --show-toplevel)
cd "$root"

# The linters that may never be suppressed with //nolint. The Makefile list may
# grow; it may not lose any of these.
required_guarded=(forbidigo depguard errcheck staticcheck govet unused gocognit gocyclo funlen nestif exhaustive)
guarded=$(make -s print-guarded)
for linter in "${required_guarded[@]}"; do
	if [[ ,$guarded, != *",$linter,"* ]]; then
		echo "FAIL  GUARDED_LINTERS in the Makefile lost $linter" >&2
		exit 1
	fi
done

copy=$(mktemp -d)
trap 'rm -rf "$copy"' EXIT
git ls-files -z --cached --others --exclude-standard |
	while IFS= read -r -d '' f; do
		# A listed file may be deleted in the working tree; skip it without
		# letting the loop's last status fail the pipeline.
		if [[ -e $f ]]; then printf '%s\0' "$f"; fi
	done |
	tar --null -T - -cf - | tar -xf - -C "$copy"
cd "$copy"

place() {
	mkdir -p "$(dirname "$1")"
	cp "$root/scripts/testdata/$2" "$1"
}
place internal/zzlintprobe/probe.go lintprobe.go.txt
place internal/zzlintprobe/generated.go lintprobe-generated.go.txt
place internal/zzlintprobe/probe_test.go lintprobe_test.go.txt
# The process syscalls differ between the platforms; each has a probe.
place internal/zzlintprobe/spawn_darwin.go lintprobe-spawn_darwin.go.txt
place internal/zzlintprobe/clone_linux.go lintprobe-clone_linux.go.txt
place internal/zzcgoprobe/cgo.go lintprobe-cgo.go.txt
# A file without cgo keeps the package loadable when cgo is off.
printf '// Package zzcgoprobe holds the cgo probe.\npackage zzcgoprobe\n' >internal/zzcgoprobe/doc.go
place internal/config/zz_probe.go lintprobe-config.go.txt
place internal/platform/clock/zz_probe.go lintprobe-clock.go.txt
place internal/invariant/zz_probe.go lintprobe-invariant.go.txt
place internal/platform/procexec/zz_probe.go lintprobe-procexec.go.txt
place internal/platform/tz/zz_probe.go lintprobe-tz.go.txt
place cmd/zzprobe/main.go lintprobe-cmd.go.txt
{
	echo "package zzlintprobe"
	echo
	for linter in "${required_guarded[@]}"; do
		echo "var _ = 0 //nolint:$linter // the probe checks that nolintguard rejects this directive"
	done
} >internal/zzlintprobe/guarded.go

probes=(./internal/zzlintprobe/ ./internal/config/ ./internal/platform/clock/ ./internal/invariant/ ./internal/platform/procexec/ ./internal/platform/tz/ ./cmd/zzprobe/)
lint=$(golangci-lint run "${probes[@]}" 2>&1 || true)
guard=$(go tool -modfile=tools/go.mod nolintguard -require-justification -forbidden-linters="$guarded" ./internal/zzlintprobe/ 2>&1 || true)
arch=$(go test -count=1 -run 'TestModuleObeysDependencyRules/(linux|darwin-cgo)' ./internal/archtest/ 2>&1 || true)

status=0
expect() {
	local name=$1 output=$2 pattern=$3
	if grep -qE -- "$pattern" <<<"$output"; then
		echo "ok    $name"
	else
		echo "FAIL  $name: no finding matched /$pattern/" >&2
		status=1
	fi
}
refuse() {
	local name=$1 output=$2 pattern=$3
	if grep -qE -- "$pattern" <<<"$output"; then
		echo "FAIL  $name: unexpected finding /$pattern/" >&2
		status=1
	else
		echo "ok    $name"
	fi
}
at() { echo "$1:[0-9]+:[0-9]+: .*$2"; }

p=internal/zzlintprobe/probe.go
expect "forbidigo clock" "$lint" "$(at $p '\[clock\]')"
expect "forbidigo env" "$lint" "$(at $p 'os\.Getenv.*\[env\]')"
expect "forbidigo env (os.ExpandEnv)" "$lint" "$(at $p 'os\.ExpandEnv.*\[env\]')"
expect "forbidigo env (syscall.Getenv)" "$lint" "$(at $p 'syscall\.Getenv.*\[env\]')"
expect "forbidigo env (os.UserHomeDir)" "$lint" "$(at $p 'os\.UserHomeDir.*\[env\]')"
expect "forbidigo print" "$lint" "$(at $p 'fmt\.Println.*\[print\]')"
expect "forbidigo print (println builtin)" "$lint" "$(at $p 'use of .println. .*\[print\]')"
expect "forbidigo panic" "$lint" "$(at $p '\[panic\]')"
expect "forbidigo procexec (syscall.Exec)" "$lint" "$(at $p 'syscall\.Exec.*\[procexec\]')"
expect "forbidigo procexec (os.StartProcess)" "$lint" "$(at $p 'os\.StartProcess.*\[procexec\]')"
expect "forbidigo tz (time.LoadLocation)" "$lint" "$(at $p 'time\.LoadLocation. .*\[tz\]')"
expect "forbidigo tz (time.LoadLocationFromTZData)" "$lint" "$(at $p 'time\.LoadLocationFromTZData.*\[tz\]')"
expect "forbidigo tz (time.Local)" "$lint" "$(at $p 'time\.Local. .*\[tz\]')"
expect "forbidigo tz (time.Time.Local)" "$lint" "$(at $p 'time\.Time\{\}\.Local. .*\[tz\]')"
case $(go env GOOS) in
darwin)
	expect "forbidigo procexec (syscall.SYS_POSIX_SPAWN)" "$lint" "$(at internal/zzlintprobe/spawn_darwin.go 'syscall\.SYS_POSIX_SPAWN.*\[procexec\]')"
	expect "forbidigo procexec (unix.SYS_POSIX_SPAWN)" "$lint" "$(at internal/zzlintprobe/spawn_darwin.go 'unix\.SYS_POSIX_SPAWN.*\[procexec\]')"
	;;
linux)
	expect "forbidigo procexec (syscall.SYS_CLONE)" "$lint" "$(at internal/zzlintprobe/clone_linux.go 'syscall\.SYS_CLONE.*\[procexec\]')"
	expect "forbidigo procexec (unix.SYS_CLONE3)" "$lint" "$(at internal/zzlintprobe/clone_linux.go 'unix\.SYS_CLONE3.*\[procexec\]')"
	expect "forbidigo procexec (unix.SYS_EXECVEAT)" "$lint" "$(at internal/zzlintprobe/clone_linux.go 'unix\.SYS_EXECVEAT.*\[procexec\]')"
	;;
esac
expect "depguard log" "$lint" "$(at $p '\(depguard\)')"
expect "generated header does not exempt" "$lint" "$(at internal/zzlintprobe/generated.go '\[clock\]')"
expect "config may not read time" "$lint" "$(at internal/config/zz_probe.go '\[clock\]')"
refuse "config may read the environment" "$lint" "$(at internal/config/zz_probe.go '\[env\]')"
expect "clock may not read the environment" "$lint" "$(at internal/platform/clock/zz_probe.go '\[env\]')"
refuse "clock may read time" "$lint" "$(at internal/platform/clock/zz_probe.go '\[clock\]')"
expect "only invariant.go may panic" "$lint" "$(at internal/invariant/zz_probe.go '\[panic\]')"
expect "procexec may not read time" "$lint" "$(at internal/platform/procexec/zz_probe.go '\[clock\]')"
refuse "procexec may start and replace processes" "$lint" "$(at internal/platform/procexec/zz_probe.go '\[procexec\]')"
expect "tz may not read time" "$lint" "$(at internal/platform/tz/zz_probe.go '\[clock\]')"
refuse "tz may load zones" "$lint" "$(at internal/platform/tz/zz_probe.go '\[tz\]')"
refuse "tests may load zones" "$lint" "$(at internal/zzlintprobe/probe_test.go '\[tz\]')"
expect "commands may not panic" "$lint" "$(at cmd/zzprobe/main.go '\[panic\]')"
refuse "commands may print" "$lint" "$(at cmd/zzprobe/main.go '\[print\]')"
for linter in "${required_guarded[@]}"; do
	expect "nolintguard $linter" "$guard" "$(at internal/zzlintprobe/guarded.go "$linter")"
done
expect "nolintguard on a finding" "$guard" "$(at $p forbidigo)"
expect "archtest exec" "$arch" 'exec-only-in-procexec: .*/internal/zzlintprobe -> os/exec'
expect "archtest execabs" "$arch" 'exec-only-in-procexec: .*/internal/zzlintprobe -> golang.org/x/sys/execabs'
expect "archtest test files" "$arch" 'sql-only-in-storage: .*/internal/zzlintprobe/_test -> database/sql'
expect "archtest cgo" "$arch" 'cgo-only-in-secrets: .*/internal/zzcgoprobe -> C'
exit "$status"
