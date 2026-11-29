#!/usr/bin/env bash
# Test of how scripts/mutation.sh --changed treats a baseline entry without a
# score, in a scratch repository with a fake go and a fake gremlins, so that
# nothing is built or swept. An entry whose package directory HEAD no longer
# has must leave the baseline; an entry of a package that is still there
# must fail the run until --drop names it. `make shell` runs it.
set -euo pipefail

root=$(git rev-parse --show-toplevel)
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
mkdir "$tmp/bin" "$tmp/goroot" "$tmp/goroot/bin" "$tmp/scores"
# The toolchain's go that the wrapper would run; no fake mutant reaches it.
printf '#!/bin/sh\nexit 3\n' >"$tmp/goroot/bin/go"
chmod 755 "$tmp/goroot/bin/go"

# The fake go answers what scripts/mutation.sh asks of the toolchain. Its
# packages are the directories that hold a .go file other than a test, and
# go build writes the fake gremlins.
cat >"$tmp/bin/go" <<'FAKE'
#!/usr/bin/env bash
set -euo pipefail
packages() {
	find . -name '*.go' ! -name '*_test.go' ! -path './.git/*' | sed -E 's#/[^/]*$##; s#^\.$##; s#^\./##' |
		sort -u | while read -r dir; do echo "example.com/m${dir:+/$dir}"; done
}
case "$1 ${2-}" in
"list -m") echo example.com/m ;;
"env GOOS") echo linux ;;
"env GOROOT") echo "$FAKE_GOROOT" ;;
"list ./...") packages ;;
"list -f") packages ;;
"build -modfile=tools/go.mod")
	mkdir -p "${4%/*}"
	cp "$FAKE_GREMLINS" "$4"
	chmod 755 "$4"
	;;
*)
	echo "fake go: unexpected go $*" >&2
	exit 3
	;;
esac
FAKE
chmod 755 "$tmp/bin/go"

# The fake gremlins copies the report of the package from $FAKE_SCORES, a
# file named after the package directory with / as _, or reports no
# mutants when there is none.
cat >"$tmp/gremlins" <<'FAKE'
#!/usr/bin/env bash
set -euo pipefail
out=
while (($# > 1)); do
	if [[ $1 == --output ]]; then
		out=$2
	fi
	shift
done
score=$FAKE_SCORES/$(tr / _ <<<"${1#./}")
if [[ -e $score ]]; then
	cp "$score" "$out"
else
	echo "No results to report."
fi
FAKE
export FAKE_GOROOT=$tmp/goroot FAKE_GREMLINS=$tmp/gremlins FAKE_SCORES=$tmp/scores
export PATH="$tmp/bin:$PATH"
unset GOFLAGS

report='{"files": [], "mutants_total": 10, "mutants_not_viable": 0, "mutants_not_covered": 0, "test_efficacy": 90, "mutations_coverage": 100}'
for pkg in internal_a internal_c; do
	echo "$report" >"$tmp/scores/$pkg"
done

repo=$tmp/repo
mkdir "$repo"
cd "$repo"
git() {
	command git -c user.name=mutation-test -c user.email=mutation-test@example.invalid \
		-c commit.gpgsign=false -c core.hooksPath=/dev/null "$@"
}
git init -q
mkdir scripts quality internal internal/a internal/b internal/c internal/c/testdata
cp "$root/scripts/mutation.sh" "$root/scripts/mutation-shim.sh" scripts/
echo 'module example.com/m' >go.mod
for pkg in a b c; do
	printf 'package %s\n' "$pkg" >"internal/$pkg/$pkg.go"
done
echo input >internal/c/testdata/input.txt
entry='{"efficacy": 90, "coverage": 100}'
printf '{\n"internal/a": %s,\n"internal/b": %s,\n"internal/c": %s\n}\n' "$entry" "$entry" "$entry" >quality/mutation-baseline-linux.json
git add -A
git commit -q -m base
git update-ref refs/remotes/origin/master HEAD
base=$(git rev-parse HEAD)

failures=0
# check NAME WANT_RC WANT_ENTRIES WANT_LINE ARGS... runs scripts/mutation.sh
# with ARGS on the commit at HEAD and checks its exit code, the entries of
# the baseline afterwards and a line of its output.
check() {
	local name=$1 want_rc=$2 want_entries=$3 want_line=$4 rc=0 entries
	shift 4
	scripts/mutation.sh "$@" >"$tmp/out" 2>&1 || rc=$?
	entries=$(python3 -I -c 'import json, sys; print(" ".join(json.load(open(sys.argv[1]))))' quality/mutation-baseline-linux.json)
	if ((rc == want_rc)) && [[ $entries == "$want_entries" ]] && grep -qF -- "$want_line" "$tmp/out"; then
		echo "ok    $name"
	else
		echo "FAIL  $name: exit code $rc, entries $entries; want $want_rc, $want_entries and the line \"$want_line\"; output:"
		sed 's/^/      /' "$tmp/out"
		failures=1
	fi
	git reset -q --hard "$base"
}

git rm -q -r internal/b
echo '// changed' >>internal/a/a.go
git commit -q -am 'delete internal/b'
check "a deleted package loses its entry" 0 "internal/a internal/c" \
	"drop  internal/b: in the baseline but HEAD no longer has its directory" --changed --update

git rm -q internal/c/c.go
git commit -q -m 'delete the code of internal/c'
check "a directory left without a package keeps its entry" 1 "internal/a internal/b internal/c" \
	"FAIL  internal/c: in the baseline but has no scored mutants now" --changed --update

rm "$tmp/scores/internal_c"
echo '// changed' >>internal/c/c.go
git commit -q -am 'change internal/c'
check "a package without a score keeps its entry" 1 "internal/a internal/b internal/c" \
	"remove the entry by running again with --changed --update --drop internal/c" --changed --update
echo '// changed' >>internal/c/c.go
git commit -q -am 'change internal/c'
check "--drop removes the entry of a package without a score" 0 "internal/a internal/b" \
	"drop  internal/c: in the baseline but has no scored mutants now; --drop removes its entry" \
	--changed --update --drop internal/c

exit "$failures"
