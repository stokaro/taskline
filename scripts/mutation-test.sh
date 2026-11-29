#!/usr/bin/env bash
# Test of scripts/mutation.sh in a scratch repository with a fake go and a
# fake gremlins, so that nothing is built or swept. With --changed, an entry
# whose directory holds no package at HEAD must leave the baseline, and an
# entry of a package without a score must fail the run until --drop names
# it. --shard must put every package in exactly one shard, the largest
# first into the lightest shard, and --merge must give what one run over
# all packages gives, and refuse a missing shard, shards of another commit,
# system or selection, and results that the split does not account for.
# `make shell` runs it.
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

report='{"files": [], "mutants_total": 10, "mutants_killed": 9, "mutants_lived": 1, "mutants_not_viable": 0, "mutants_not_covered": 0, "test_efficacy": 90, "mutations_coverage": 100}'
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
	"drop  internal/b: in the baseline but go list ./... lists no package in its directory at HEAD" --changed --update

git rm -q internal/c/c.go
git commit -q -m 'delete the code of internal/c'
check "a directory left without a package loses its entry" 0 "internal/a internal/b" \
	"drop  internal/c: in the baseline but go list ./... lists no package in its directory at HEAD" --changed --update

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

# run NAME WANT_RC WANT_LINE ARGS... runs scripts/mutation.sh with ARGS and
# checks its exit code and a line of its output, without a reset.
run() {
	local name=$1 want_rc=$2 want_line=$3 rc=0
	shift 3
	scripts/mutation.sh "$@" >"$tmp/out" 2>&1 || rc=$?
	if ((rc == want_rc)) && grep -qF -- "$want_line" "$tmp/out"; then
		echo "ok    $name"
	else
		echo "FAIL  $name: exit code $rc; want $want_rc and the line \"$want_line\"; output:"
		sed 's/^/      /' "$tmp/out"
		failures=1
	fi
}
# lines FILE COUNT writes a Go file of COUNT lines.
lines() {
	{
		echo "package ${1%/*}" | sed 's#.*/##'
		for _ in $(seq 2 "$2"); do echo "// line"; done
	} >"$1"
}

# Packages of known weights: internal/a weighs its tree, internal/a/x
# included, 1 + 300 + 20 lines; internal/b 201, internal/c 101, internal/d
# 50 and internal/a/x 20.
mkdir internal/d internal/a/x
lines internal/a/big.go 300
lines internal/a/x/x.go 20
lines internal/b/big.go 200
lines internal/c/big.go 100
lines internal/d/d.go 50
for pkg in internal_a internal_a_x internal_b internal_c internal_d; do
	echo "$report" >"$tmp/scores/$pkg"
done
git add -A
git commit -q -m sizes
sized=$(git rev-parse HEAD)

for i in 1 2 3; do
	run "shard $i of 3 writes its result" 0 "mutation: shard $i/3 sweeps" --shard "$i/3" --partial "$tmp/parts/p$i"
done
assignment=$(python3 -I -c 'import json, sys; print(json.dumps(json.load(open(sys.argv[1]))["assignment"]))' "$tmp/parts/p1/plan.json")
want='[["internal/a"], ["internal/b"], ["internal/a/x", "internal/c", "internal/d"]]'
if [[ $assignment == "$want" ]]; then
	echo "ok    the split puts every package in one shard, the largest first into the lightest"
else
	echo "FAIL  the split is $assignment, want $want"
	failures=1
fi
indexed=$(cat "$tmp/parts/p3/index" | cut -d ' ' -f 1 | paste -s -d ' ' -)
if [[ $indexed == "internal/a/x internal/c internal/d" ]]; then
	echo "ok    a shard sweeps only its own packages"
else
	echo "FAIL  shard 3 swept $indexed"
	failures=1
fi

grep -F 'mutation: internal/c: efficacy 90%, coverage 100%; 9 killed, 1 lived' "$tmp/out" >/dev/null || {
	echo "FAIL  shard 3 printed no result line for internal/c"
	failures=1
}
run "the merge of every shard updates the baseline" 0 "merging 3 shard(s) of the full sweep" \
	--merge "$tmp/parts" --goos linux --update
cp quality/mutation-baseline-linux.json "$tmp/merged.json"
git reset -q --hard "$sized"
run "one run over every package updates the baseline" 0 "updated quality/mutation-baseline-linux.json" --update
if cmp -s quality/mutation-baseline-linux.json "$tmp/merged.json"; then
	echo "ok    the merge writes what one run over every package writes"
else
	echo "FAIL  the merged baseline differs from one run's:"
	diff "$tmp/merged.json" quality/mutation-baseline-linux.json | sed 's/^/      /'
	failures=1
fi
git reset -q --hard "$sized"
run "a lone shard sweeps every package" 0 "mutation: shard 1/1 sweeps 5 of 5 package(s)" --shard 1/1 --partial "$tmp/one"
run "the merge of a lone shard's own directory updates the baseline" 0 "merging 1 shard(s) of the full sweep" \
	--merge "$tmp/one" --goos linux --update
if cmp -s quality/mutation-baseline-linux.json "$tmp/merged.json"; then
	echo "ok    the merge of a lone shard writes what one run over every package writes"
else
	echo "FAIL  the merged baseline of a lone shard differs from one run's"
	failures=1
fi
git reset -q --hard "$sized"
run "the merge refuses the shards of another system" 1 "the shards ran on linux, not on darwin" \
	--merge "$tmp/parts" --goos darwin --update
run "the merge with --changed refuses the shards of a full sweep" 1 "the shards made the full selection, and this merge takes the changed one" \
	--changed --merge "$tmp/parts" --goos linux --update

mkdir "$tmp/missing"
cp -R "$tmp/parts/p1" "$tmp/parts/p3" "$tmp/missing/"
run "a missing shard fails the merge" 1 "shard(s) 2 of 3 are missing" --merge "$tmp/missing" --goos linux --update
mkdir "$tmp/twice"
cp -R "$tmp/parts/p1" "$tmp/parts/p2" "$tmp/parts/p3" "$tmp/twice/"
cp -R "$tmp/parts/p1" "$tmp/twice/p4"
run "a shard given twice fails the merge" 1 "the shards are [1, 1, 2, 3], not each of 1 to 3 once" \
	--merge "$tmp/twice" --goos linux --update
mkdir "$tmp/short"
cp -R "$tmp/parts/p1" "$tmp/parts/p2" "$tmp/parts/p3" "$tmp/short/"
grep -v '^internal/d ' "$tmp/parts/p3/index" >"$tmp/short/p3/index"
run "a shard without a result for one of its packages fails the merge" 1 "has results for" \
	--merge "$tmp/short" --goos linux --update
# edit_plans DIR PYTHON copies every shard to DIR and runs PYTHON on each
# plan, which it holds as p, with the shard's directory as d.
edit_plans() {
	mkdir "$1"
	cp -R "$tmp/parts/p1" "$tmp/parts/p2" "$tmp/parts/p3" "$1/"
	python3 -I -c '
import json, os, shutil, sys
for part in sorted(os.listdir(sys.argv[1])):
    d = os.path.join(sys.argv[1], part)
    with open(os.path.join(d, "plan.json")) as f:
        p = json.load(f)
    exec(sys.argv[2])
    with open(os.path.join(d, "plan.json"), "w") as f:
        json.dump(p, f)
' "$1" "$2"
}
edit_plans "$tmp/mixed" 'p["removed"] = ["internal/zz"] if p["shard"] == 2 else p["removed"]'
run "shards with another selection fail the merge" 1 "made another selection or split than" \
	--merge "$tmp/mixed" --goos linux --update
edit_plans "$tmp/lost" '
p["assignment"][2].remove("internal/d")
if p["shard"] == 3:
    lines = [l for l in open(os.path.join(d, "index")) if not l.startswith("internal/d ")]
    open(os.path.join(d, "index"), "w").writelines(lines)'
run "a split that loses a package fails the merge" 1 "the split does not hold every package exactly once" \
	--merge "$tmp/lost" --goos linux --update
edit_plans "$tmp/extra" 'p["assignment"].append([])'
run "a split into more shards than the count fails the merge" 1 "the split does not hold every package exactly once" \
	--merge "$tmp/extra" --goos linux --update
edit_plans "$tmp/double" '
p["packages"].append("internal/d")
p["assignment"][0].append("internal/d")
if p["shard"] == 1:
    shutil.copy(os.path.join(os.path.dirname(d), "p3", "reports", "internal_d.json"), os.path.join(d, "reports"))
    with open(os.path.join(d, "index"), "a") as f:
        f.write("internal/d reports/internal_d.json\n")'
run "a split that puts a package in two shards fails the merge" 1 "the split does not hold every package exactly once" \
	--merge "$tmp/double" --goos linux --update
# point_index DIR PATH copies every shard to DIR and has shard 3 name PATH
# as the report of internal/c.
point_index() {
	edit_plans "$1" "
if p['shard'] == 3:
    lines = [l if not l.startswith('internal/c ') else 'internal/c $2\n' for l in open(os.path.join(d, 'index'))]
    open(os.path.join(d, 'index'), 'w').writelines(lines)"
}
point_index "$tmp/outside" ../p1/reports/internal_a.json
run "a report outside the shard's reports fails the merge" 1 "names '../p1/reports/internal_a.json', which is not a report of the shard" \
	--merge "$tmp/outside" --goos linux --update
point_index "$tmp/absent" reports/none.json
run "a report that does not exist fails the merge" 1 "names 'reports/none.json', which is not a report of the shard" \
	--merge "$tmp/absent" --goos linux --update
edit_plans "$tmp/linked" '
if p["shard"] == 3:
    report = os.path.join(d, "reports", "internal_c.json")
    os.rename(report, os.path.join(d, "internal_c.json"))
    os.symlink(os.path.join(d, "internal_c.json"), report)'
run "a report that is a link fails the merge" 1 "names 'reports/internal_c.json', which is not a report of the shard" \
	--merge "$tmp/linked" --goos linux --update
git commit -q --allow-empty -m later
run "shards of another commit fail the merge" 1 "the shards swept $sized, not HEAD" --merge "$tmp/parts" --goos linux --update
if cmp -s quality/mutation-baseline-linux.json <(git show "$base:quality/mutation-baseline-linux.json"); then
	echo "ok    a refused merge leaves the baseline as it is"
else
	echo "FAIL  a refused merge changed the baseline"
	failures=1
fi
git reset -q --hard "$sized"

git update-ref refs/remotes/origin/master "$sized"
mkdir docs
echo notes >docs/notes.md
git add -A
git commit -q -m docs
for i in 1 2; do
	run "shard $i of 2 of a change without Go code writes an empty result" 0 "no Go package changed" \
		--changed --shard "$i/2" --partial "$tmp/empty/p$i"
done
run "the merge of empty shards passes" 0 "no Go package changed" --changed --merge "$tmp/empty" --goos linux --update
run "the merge without --changed refuses the shards of a --changed run" 1 "the shards made the changed selection, and this merge takes the full one" \
	--merge "$tmp/empty" --goos linux --update
run "a shard number above the count is refused" 2 "--shard takes I/N" --shard 3/2 --partial "$tmp/never"
run "a shard does not update" 2 "a shard compares nothing" --update --shard 1/2 --partial "$tmp/never"
run "a shard does not take package names" 2 "a shard selects with --changed or sweeps every package" --shard 1/2 --partial "$tmp/never" internal/a
run "a merge needs the shards' system" 2 "--merge takes --goos GOOS" --merge "$tmp/empty" --update
run "--goos goes only with --merge" 2 "--goos only goes with --merge" --goos linux --update

exit "$failures"
