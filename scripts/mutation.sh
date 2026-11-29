#!/usr/bin/env bash
# Mutation-testing ratchet. Runs gremlins per package and compares two numbers
# with quality/mutation-baseline-<GOOS>.json:
#   efficacy  killed / (killed + lived): how many covered mutants the tests catch;
#   coverage  (killed + lived) / (killed + lived + not covered): how much code
#             the tests reach.
# Efficacy alone would reward deleting a weak test (its mutants become "not
# covered" and drop out), so both are ratcheted. Statement coverage is not a
# gate (docs/quality-and-testing.md).
#
# A covered mutant that does not compile, such as `+` turned into `-` on two
# strings, is not viable and counts in neither number. gremlins v0.6.0
# decides a status from the exit code of `go test` alone, 1 for killed and 2
# for not viable, and `go test` exits 1 when the package does not build or
# vet rejects it (go-gremlins/gremlins#321). So gremlins runs with a `go`
# wrapper first on PATH, scripts/mutation-shim.sh, that turns such a run into
# exit 2. A run that fails for another reason, such as a setup failure, a
# full disk or a killed linker, is recorded instead of judged: the run then
# fails and refuses --update, whatever the flags; see write_shim.
# gremlins never builds a mutant that no test covers, so an uncovered mutant
# that would not compile stays in the coverage denominator as not covered.
# A package has no score when it has no mutants, or when every one of them is
# covered and none compiles, since gremlins then reports 0 for both numbers.
#
# Each GOOS has its own baseline. Code that builds only on darwin, such as an
# extended-ACL call, has mutants that a Linux run neither sees nor kills, so
# the same package scores differently on each system, and numbers from one
# must never be written over the other's.
#
# A timed-out mutant counts as neither killed nor lived, so it fails its
# package. A loaded machine can stall a mutant that the tests kill in
# seconds, so a package with timed-out mutants is rerun with one worker and
# a larger budget, until none times out or the budgets run out. The last
# run's report is the package's result, and the output names every package
# that was rerun and the budget its numbers come from.
#
# Usage: scripts/mutation.sh [--update [--allow-drop] [--drop PACKAGE]...] [PACKAGE...]
#        scripts/mutation.sh --changed [--update [--allow-drop] [--drop PACKAGE]...]
#        scripts/mutation.sh --changed [--update [--drop PACKAGE]...] --publish
#   --update      rewrite the baseline from this run to lock in an improvement;
#                 refused if any number would go down, any mutant timed out,
#                 the wrapper recorded a run it could not judge, or an entry
#                 has no score now
#   --allow-drop  with --update, accept lower numbers (say why in the commit);
#                 the other refusals stay
#   --drop PACKAGE
#                 with --update, remove the baseline entry of PACKAGE, a
#                 package directory such as internal/invariant. The run must
#                 compare that entry and find no score for it: the package
#                 was deleted or moved, or none of its mutants is scored.
#                 Without --drop such an entry fails the run, --allow-drop or
#                 not, so no entry disappears unnamed. Repeat it for each
#                 entry.
#   PACKAGE       a package directory relative to the module root, such as
#                 internal/cli. With packages named, the run sweeps, compares
#                 and updates only those and every package that encloses one
#                 (gremlins sweeps a directory tree, so the entry of
#                 internal/transport/local counts the mutants of
#                 internal/transport/local/ipc), and leaves every other
#                 baseline entry as it is. Without them it sweeps every
#                 package, as the weekly run does.
#   --changed     take the packages from the change instead of names: every
#                 package of go list ./... that is or encloses the directory
#                 of a file that differs between HEAD and its merge base with
#                 origin/master, as for named packages, and every package
#                 whose tests import the package of such a file, with the
#                 packages that enclose it: a change to a test helper such as
#                 internal/testlimit changes what those tests kill. A
#                 _test.go file selects no importer, since other packages'
#                 tests cannot use it. A change to go.mod or go.sum selects
#                 every package. Baseline entries that are or enclose such a
#                 directory are compared too, so the entry of a package that
#                 moved away fails as missing. It fetches nothing, uses the
#                 origin/master this clone has and prints the merge base.
#                 Uncommitted changes select nothing. With nothing selected
#                 it exits 0.
#   --publish     with --changed, publish the result as the commit status
#                 mutation-darwin on HEAD: success when the run passes,
#                 failure when it fails. It runs only on macOS, with HEAD
#                 pushed, a clean working tree, no ignored files under cmd/
#                 or internal/ but .DS_Store, no go.work or mise.local.toml,
#                 GOWORK=off and GOFLAGS=-count=1, and only when
#                 scripts/mutation.sh, scripts/mutation-shim.sh, tools/go.mod
#                 and tools/go.sum are as on origin/master, not only as on the
#                 merge base, so a branch that forked before a ratchet change
#                 cannot publish under the old ratchet. It compares against a
#                 private copy of the committed baseline. With --update,
#                 success means the update went through, so no number went
#                 down and no mutant timed out; the darwin baseline is then
#                 the only file the run may change, and the status says
#                 whether it changed and must be committed. The status names
#                 the blob of the darwin baseline after the run, which the
#                 head must hold when the pull request merges. Never with
#                 --allow-drop.
#
# A pull request that changes a package's code, or test code that other
# packages' tests use, runs --changed --update on Linux, or --update with
# those package directories, and commits the Linux baseline. On macOS,
# --changed --update --publish runs on the clean, pushed head, and the darwin
# baseline it writes is committed and pushed after it. scripts/merge-pr.sh
# requires mutation-darwin when the change holds a file under cmd/ or
# internal/, or go.mod or go.sum, accepts it from a commit after which only
# the baselines changed, and only when that commit holds the base branch's
# ratchet. The weekly CI run sweeps every package on Linux only.
set -euo pipefail

usage="usage: scripts/mutation.sh [--update [--allow-drop] [--drop PACKAGE]...] [PACKAGE...]
       scripts/mutation.sh --changed [--update [--allow-drop] [--drop PACKAGE]...]
       scripts/mutation.sh --changed [--update [--drop PACKAGE]...] --publish"
update=false
allow_drop=false
changed=false
publish=false
selected=()
drops=()
while (($# > 0)); do
	case $1 in
	--update) update=true ;;
	--allow-drop) allow_drop=true ;;
	--changed) changed=true ;;
	--publish) publish=true ;;
	--drop)
		if (($# < 2)) || [[ -z $2 || $2 == -* ]]; then
			echo "mutation: --drop takes the package directory of a baseline entry, such as internal/invariant" >&2
			echo "$usage" >&2
			exit 2
		fi
		shift
		arg=${1#./}
		drops+=("${arg%/}")
		;;
	-*)
		echo "$usage" >&2
		exit 2
		;;
	*)
		arg=${1#./}
		selected+=("${arg%/}")
		;;
	esac
	shift
done
if [[ $allow_drop == true && $update != true ]]; then
	echo "mutation: --allow-drop only makes sense with --update" >&2
	exit 2
fi
if ((${#drops[@]} > 0)) && [[ $update != true ]]; then
	echo "mutation: --drop removes a baseline entry, so it only makes sense with --update" >&2
	exit 2
fi
if [[ $changed == true ]] && ((${#selected[@]} > 0)); then
	echo "mutation: --changed takes the packages from the change, not from names" >&2
	echo "$usage" >&2
	exit 2
fi
if [[ $publish == true && $changed != true ]]; then
	echo "mutation: --publish only works with --changed, so the status covers the packages of the change" >&2
	echo "$usage" >&2
	exit 2
fi
if [[ $publish == true && $allow_drop == true ]]; then
	echo "mutation: --publish never combines with --allow-drop: a lower number must not publish success; record it with --update --allow-drop, commit the baseline, then run --changed --publish" >&2
	echo "$usage" >&2
	exit 2
fi

if [[ $publish == true ]]; then
	# Published evidence comes from the module alone and the flags this
	# script sets, never from a workspace file or flags of the caller.
	export GOWORK=off GOFLAGS=-count=1
fi
# gremlins reads every GREMLINS_* variable as a setting, ahead of any file.
# No run takes one from its environment, such as the [env] of a mise.toml
# that mise exec applies, since every baseline comes from gremlins' defaults
# and the flags of unleash.
unset "${!GREMLINS_@}"

root=$(git rev-parse --show-toplevel)
cd "$root"
module=$(go list -m)
goos=$(go env GOOS)
baseline=quality/mutation-baseline-$goos.json
results=$(mktemp -d)
# gremlins reads its settings from the first .gremlins file it finds in
# /etc/gremlins, the user's configuration directories, the module root or
# the current directory. Every run names an empty file instead, so that only
# gremlins' defaults and the flags of unleash decide the mutants and budgets.
gremlins_config=$results/gremlins.yaml
: >"$gremlins_config"

# With --publish, a run that ends early once the sweep has begun, for example
# because gremlins fails, publishes failure; an interrupted run publishes
# nothing. The messages go to stderr, since the exit may come from inside a
# loop whose output goes to a file.
publish_armed=false
finish() {
	local rc=$?
	if [[ $publish_armed == true ]] && ((rc != 0)); then
		publish_armed=false
		publish failure "$(describe "$(ending "")")" >&2 || true
	fi
	rm -rf "$results"
	exit "$rc"
}
trap finish EXIT

if [[ $publish == true ]]; then
	# Every refusal comes before the sweep and publishes nothing.
	if [[ $goos != darwin || $(uname -s) != Darwin ]]; then
		echo "mutation: --publish publishes mutation-darwin, so it runs on macOS with GOOS darwin; this is GOOS $goos on $(uname -s)" >&2
		exit 1
	fi
	dirty=$(git status --porcelain --untracked-files=all)
	if [[ -n $dirty ]]; then
		echo "mutation: --publish needs a clean working tree, so the run describes HEAD and compares against the committed baseline; commit or remove these first:" >&2
		echo "$dirty" >&2
		exit 1
	fi
	# Ignored files can change what the tests see, such as a rapid failure
	# file in testdata, or which tools mise selects. Finder's .DS_Store
	# files change neither.
	dirty=$(git status --porcelain --ignored --untracked-files=all -- cmd internal go.work mise.local.toml |
		awk '!/(^.. |\/)\.DS_Store"?$/')
	if [[ -n $dirty ]]; then
		echo "mutation: --publish refuses ignored files that can change the result; remove these first:" >&2
		echo "$dirty" >&2
		exit 1
	fi
	head=$(git rev-parse HEAD)
	# The run compares against a private copy of the committed baseline, so
	# an edit of the file while the run goes on cannot lower the bar.
	if ! head_blob=$(git rev-parse --verify --quiet "HEAD:$baseline"); then
		echo "mutation: HEAD has no $baseline; record it with --update and commit it first" >&2
		exit 1
	fi
	git cat-file blob "$head_blob" >"$results/stored.json"
	repo=$(gh repo view --json nameWithOwner --jq .nameWithOwner)
	if ! gh api "repos/$repo/commits/$head" --silent 2>/dev/null; then
		echo "mutation: commit $head is not on GitHub ($repo) yet; push it, then run again" >&2
		exit 1
	fi
	model=$(sysctl -n hw.model)
	macos=$(sw_vers -productVersion)
	go_version=$(go env GOVERSION)
	host=" on $model, macOS $macos, $go_version"
	trap 'publish_armed=false; echo "mutation: interrupted; publishing nothing" >&2; exit 130' INT TERM HUP
elif [[ $changed == true && -n $(git status --porcelain --untracked-files=all -- cmd internal go.mod go.sum) ]]; then
	echo "mutation: uncommitted changes select no package; --changed reads the commits up to HEAD" >&2
fi
# The baseline the run compares against: the private copy of the committed
# file with --publish, the working file otherwise, so that runs over
# different packages can add up before a commit.
stored=$baseline
if [[ $publish == true ]]; then
	stored=$results/stored.json
fi
# written becomes true once the run has copied its rewrite of the baseline,
# $results/new.json, into the working tree.
written=false

# publish STATE DESCRIPTION publishes the commit status mutation-darwin on
# HEAD with the gh api call scripts/native-check.sh uses for native-check.
# A run during which HEAD moved or the working tree changed describes no
# commit, so it publishes nothing. The baseline in the working tree must be
# the run's own rewrite, or the committed file when the run wrote none, and
# no other file may differ. Callers use it in a condition, where errexit is
# off, so every failure returns explicitly.
publish() {
	local state=$1 description=$2 now dirty want have allowed=""
	now=$(git rev-parse HEAD) || return 1
	dirty=$(git status --porcelain --untracked-files=all) || return 1
	want=$(expected_blob) || return 1
	have=$(git hash-object -- "$baseline") || return 1
	if [[ $want != "$head_blob" ]]; then
		allowed=" M $baseline"
	fi
	if [[ $now != "$head" || $have != "$want" ]] || [[ -n $dirty && $dirty != "$allowed" ]]; then
		echo "mutation: HEAD, the baseline or another file changed during the run, so it describes no commit; publishing nothing" >&2
		return 1
	fi
	if ! gh api "repos/$repo/statuses/$head" --silent \
		-f state="$state" -f context=mutation-darwin -f description="${description:0:140}"; then
		echo "mutation: could not publish mutation-darwin=$state on $head" >&2
		return 1
	fi
	echo "mutation: published mutation-darwin=$state on $head ($description)"
}

# expected_blob prints the git blob hash the darwin baseline must have after
# the run: that of the run's rewrite once it is written, hashed with the
# attributes of the baseline's path, else that of the committed file.
expected_blob() {
	if [[ $written == true ]]; then
		git hash-object --path="$baseline" -- "$results/new.json"
	else
		echo "$head_blob"
	fi
}

# ending NOTE prints the end of a status description: the host, then the
# first 12 hex digits of expected_blob and NOTE. merge-pr.sh requires the
# pull request's head to hold that blob, so a baseline edited after the run
# does not pass as the one the run checked.
ending() {
	local blob
	blob=$(expected_blob) || blob=none
	echo "$host; baseline ${blob:0:12}$1"
}

# describe SUFFIX prints the status description: the packages of the run,
# shortened to fit with SUFFIX in the 140 characters GitHub keeps, then
# SUFFIX.
describe() {
	python3 -I - "$1" "$results/selected" <<'PY'
import sys
suffix = sys.argv[1]
budget = 140 - len(suffix)
with open(sys.argv[2], encoding="utf-8") as f:
    packages = [line.strip() for line in f if line.strip()]
shown = len(packages)
text = ", ".join(packages)
while len(text) > budget and shown > 1:
    shown -= 1
    text = ", ".join(packages[:shown]) + f" and {len(packages) - shown} more"
if len(text) > budget:
    text = f"{len(packages)} packages"
print(text + suffix)
PY
}

# Timeout budgets, as multiples of a package's coverage run (gremlins'
# --timeout-coefficient). Every package runs at the first with two workers;
# each later one is a rerun with one worker.
budgets=(10 30 60)
# gremlins times each mutant against its coverage run; a cached run takes
# almost no time and would shrink the budget, above all on a rerun. With
# --publish, GOFLAGS is already exactly -count=1.
if [[ $publish != true ]]; then
	export GOFLAGS="${GOFLAGS:+$GOFLAGS }-count=1"
fi

# write_shim lays out the `go` wrapper that gremlins finds first on PATH:
# scripts/mutation-shim.sh as $shim/go, and the absolute path of the
# toolchain's own go in $shim/real. The wrapper runs that go and maps the
# exit code of a mutant's `go test`: 2, which gremlins reports as NOT VIABLE,
# for a build failure of the tested package with a compiler or vet
# diagnostic; 125, which gremlins reports as LIVED, for any other failure
# that is not a test failure, recorded in $shim/broken.log, which fails the
# run. scripts/mutation-shim.sh says how, and scripts/mutation-shim-test.sh,
# part of make shell, checks it. When a gremlins release fixes
# go-gremlins/gremlins#321, a tools/go.mod bump replaces this.
write_shim() {
	local real
	real=$(go env GOROOT)/bin/go
	if [[ ! -x $real ]]; then
		echo "mutation: the toolchain's go is not at $real" >&2
		exit 1
	fi
	mkdir "$shim"
	cp scripts/mutation-shim.sh "$shim/go"
	chmod 755 "$shim/go"
	printf '%s\n' "$real" >"$shim/real"
}

# gremlins runs as a binary built from tools/go.mod, not through `go tool`:
# `go tool` puts GOROOT/bin first on the PATH of the tool it runs, which
# would hide the wrapper. Both are set up once the packages are known, so a
# run that selects none needs neither.
gremlins=$results/bin/gremlins
shim=$results/shim

# unleash runs gremlins on one package: unleash PACKAGE BUDGET WORKERS REPORT.
# Its output goes next to the report, with .log for .json. When gremlins
# itself fails, for example because the tests of the coverage run fail, the
# script prints that output and stops.
unleash() {
	local log=${4%.json}.log
	if ! PATH="$shim:$PATH" "$gremlins" unleash --config "$gremlins_config" \
		--timeout-coefficient "$2" --workers "$3" --output "$4" "./$1" >"$log" </dev/null; then
		echo "mutation: gremlins failed on $1 at --timeout-coefficient $2; its output:" >&2
		cat "$log" >&2
		exit 1
	fi
}

# timed_out prints how many mutants of a gremlins report timed out. The
# report check at the end counts them the same way; change both together.
timed_out() {
	python3 -I -c '
import json, sys
with open(sys.argv[1], encoding="utf-8") as f:
    report = json.load(f)
print(sum(1 for f in report.get("files", []) for m in f.get("mutations", []) if m.get("status") == "TIMED OUT"))
' "$1"
}

# The entries of the baseline the run compares against, one per line.
python3 -I - "$stored" >"$results/keys" <<'PY'
import json, sys
try:
    with open(sys.argv[1], encoding="utf-8") as f:
        print("\n".join(json.load(f)))
except FileNotFoundError:
    pass
PY

# The packages to sweep: all of them, or the ones named or changed plus every
# package that encloses one. A name must be exactly one of the packages a
# full sweep runs, never a pattern, a symlink or another spelling of one, so
# a run can only change entries that a full sweep also writes.
go list ./... >"$results/all"
# enclosing PATH prints every package of the full sweep that is the package
# PATH or encloses it. Case is ignored, since a macOS checkout compiles
# Internal/x/a.go into the package internal/x.
enclosing() {
	awk -v p="$1" 'tolower($0) == tolower(p) || index(tolower(p), tolower($0) "/") == 1' "$results/all"
}
if [[ $changed == true ]]; then
	if ! master=$(git rev-parse --verify --quiet 'refs/remotes/origin/master^{commit}'); then
		echo "mutation: --changed compares with origin/master, which this clone does not have; it fetches nothing, so run git fetch origin first" >&2
		exit 2
	fi
	if ! base=$(git merge-base "$master" HEAD); then
		echo "mutation: HEAD has no merge base with origin/master (${master:0:12})" >&2
		exit 2
	fi
	echo "mutation: --changed compares HEAD ($(git rev-parse --short=12 HEAD)) with $base, its merge base with origin/master (${master:0:12})"
	# The evidence must come from master's ratchet and gremlins version, so
	# the ratchet must be as on origin/master itself: a branch that forked
	# before a ratchet change has the merge base's copy, the old one.
	# merge-pr.sh requires the same of the commit that holds the status,
	# against the base branch it merges into.
	if [[ $publish == true ]]; then
		ratchet=$(git diff --name-only "$master" HEAD -- scripts/mutation.sh scripts/mutation-shim.sh tools/go.mod tools/go.sum)
		if [[ -n $ratchet ]]; then
			echo "mutation: --publish runs master's ratchet, and HEAD's $(paste -s -d ' ' - <<<"$ratchet") differ from origin/master (${master:0:12}); rebase onto origin/master, or merge a ratchet change on its own first" >&2
			exit 1
		fi
	fi
	# Old and new names of renamed files, and deleted files too: a deleted
	# test lowers the score of the package whose code it tested. Any file
	# selects the packages that enclose it, a .go file or testdata alike;
	# go.mod and go.sum select every package. Paths match without regard to
	# case, as in scripts/ci-changes.sh.
	git diff -z --name-only --no-renames --no-color "$base" HEAD >"$results/diff"
	whole=false
	: >"$results/dirs"
	: >"$results/code"
	while IFS= read -r -d '' file; do
		dir=.
		if [[ $file == */* ]]; then
			dir=${file%/*}
		else
			lower=$(tr '[:upper:]' '[:lower:]' <<<"$file")
			if [[ $lower == go.mod || $lower == go.sum ]]; then
				whole=true
				continue
			fi
		fi
		echo "$dir" >>"$results/dirs"
		# A _test.go file is compiled into its own package's tests only.
		if [[ $file != *_test.go ]]; then
			echo "$dir" >>"$results/code"
		fi
	done <"$results/diff"
	if [[ $whole == true ]]; then
		cp "$results/all" "$results/packages"
	else
		# The package of a changed file is the innermost package that
		# encloses its directory, so testdata or an embedded file counts
		# for the package that reads it.
		while read -r dir; do
			if [[ $dir == . ]]; then
				enclosing "$module"
			else
				enclosing "$module/$dir"
			fi | awk '{ print length($0) " " $0 }' | sort -n | tail -n 1 | cut -d ' ' -f 2-
		done <"$results/code" | sort -u >"$results/code-packages"
		# Every package whose tests, in package or external, import one of
		# those packages: its score depends on that code too, as when a test
		# helper such as internal/testlimit changes.
		: >"$results/importers"
		if [[ -s $results/code-packages ]]; then
			go list -f '{{.ImportPath}}{{range .TestImports}} {{.}}{{end}}{{range .XTestImports}} {{.}}{{end}}' ./... >"$results/test-imports"
			awk 'NR == FNR { changed[$0] = 1; next }
				{ for (i = 2; i <= NF; i++) if ($i in changed) { print $1; next } }' \
				"$results/code-packages" "$results/test-imports" >"$results/importers"
		fi
		{
			while read -r dir; do
				if [[ $dir == . ]]; then
					enclosing "$module"
				else
					enclosing "$module/$dir"
				fi
			done <"$results/dirs"
			while read -r pkg; do
				enclosing "$pkg"
			done <"$results/importers"
		} | sort -u >"$results/packages"
		importers=$(comm -23 <(sort -u "$results/importers") <(sort -u "$results/code-packages") |
			while read -r pkg; do echo "${pkg#"$module"/}"; done)
		if [[ -n $importers ]]; then
			echo "mutation: --changed also sweeps the packages whose tests import a changed package: $(paste -s -d ' ' - <<<"$importers")"
		fi
	fi
	# A package that moved or was deleted has no directory in go list ./...
	# any more, but its baseline entry must still be compared, so that it
	# fails as missing: every baseline entry that is or encloses the
	# directory of a changed path joins the compare set.
	while read -r dir; do
		awk -v d="$dir" 'NF && (tolower($0) == tolower(d) || index(tolower(d), tolower($0) "/") == 1)' "$results/keys"
	done <"$results/dirs" | sort -u >"$results/entries"
	if [[ ! -s $results/packages && ! -s $results/entries ]]; then
		echo "mutation: no Go package changed"
		if [[ $publish == true ]]; then
			publish success "no Go package changed$(ending "")"
		fi
		exit 0
	fi
elif ((${#selected[@]} == 0)); then
	cp "$results/all" "$results/packages"
else
	for rel in "${selected[@]}"; do
		if [[ -z $rel ]] || ! grep -qxF "$module/$rel" "$results/all"; then
			printf "mutation: '%s' is not one of the packages of %s that go list ./... lists on %s\n" "$rel" "$module" "$goos" >&2
			echo "$usage" >&2
			exit 2
		fi
		enclosing "$module/$rel"
	done | sort -u >"$results/packages"
fi
if [[ $changed == true ]] || ((${#selected[@]} > 0)); then
	while read -r pkg; do
		echo "${pkg#"$module"/}"
	done <"$results/packages" >"$results/swept"
	echo "mutation: sweeping $(paste -s -d ' ' "$results/swept")"
	if [[ $changed == true ]]; then
		gone=$(comm -13 <(sort "$results/swept") "$results/entries")
		if [[ -n $gone ]]; then
			echo "mutation: comparing baseline entries without a package now: $(paste -s -d ' ' - <<<"$gone")"
		fi
		sort -u "$results/swept" "$results/entries" >"$results/selected"
	else
		cp "$results/swept" "$results/selected"
	fi
else
	: >"$results/selected"
fi
# Every --drop must name an entry this run compares: it can only remove an
# entry for which the run then finds no score.
: >"$results/drops"
if ((${#drops[@]} > 0)); then
	for rel in "${drops[@]}"; do
		if ! grep -qxF -- "$rel" "$results/keys"; then
			echo "mutation: --drop $rel: $baseline has no entry $rel" >&2
			exit 2
		fi
		if [[ -s $results/selected ]] && ! grep -qxF -- "$rel" "$results/selected"; then
			echo "mutation: --drop $rel: this run does not compare $rel, so it cannot tell that the entry has no score" >&2
			exit 2
		fi
		echo "$rel"
	done | sort -u >"$results/drops"
fi

go build -modfile=tools/go.mod -o "$gremlins" github.com/go-gremlins/gremlins/cmd/gremlins
write_shim
publish_armed=$publish
while read -r pkg; do
	rel=${pkg#"$module"/}
	name=$(tr / _ <<<"$rel")
	out="$results/$name.json"
	log=${out%.json}.log
	# A generous timeout and few workers: the import-graph tests are slow, and
	# a mutant that times out under contention leaves the score meaningless.
	unleash "$rel" "${budgets[0]}" 2 "$out"
	if [[ -e $out ]]; then
		budget=${budgets[0]} rerun=""
		for next in "${budgets[@]:1}"; do
			n=$(timed_out "$out")
			if ((n == 0)); then
				break
			fi
			echo "mutation: $rel: $n mutant(s) timed out at --timeout-coefficient $budget; rerunning with 1 worker at --timeout-coefficient $next" >&2
			budget=$next rerun=" $next"
			out="$results/$name.c$next.json"
			unleash "$rel" "$budget" 1 "$out"
			if [[ ! -e $out ]]; then
				echo "mutation: gremlins wrote no report for the rerun of $rel; its output:" >&2
				cat "${out%.json}.log" >&2
				exit 1
			fi
		done
		echo "$rel $out$rerun"
	elif grep -qxF 'No results to report.' "$log"; then
		# gremlins writes no report for a package without mutants; this exact
		# line is the only evidence that the missing file means "none".
		echo "$rel -"
	else
		echo "mutation: gremlins wrote no report for $rel; its output:" >&2
		cat "$log" >&2
		exit 1
	fi
done <"$results/packages" >"$results/index"

rc=0
python3 -I - "$stored" "$results/index" "$update" "$allow_drop" "$results/selected" "$results/new.json" \
	"$results/drops" "$shim/broken.log" <<'PY' || rc=$?
import json, sys
baseline_path, index_path = sys.argv[1], sys.argv[2]
update, allow_drop = sys.argv[3] == "true", sys.argv[4] == "true"
with open(sys.argv[5], encoding="utf-8") as f:
    selected = {line.strip() for line in f if line.strip()}
new_path = sys.argv[6]
with open(sys.argv[7], encoding="utf-8") as f:
    dropping = {line.strip() for line in f if line.strip()}
try:
    with open(sys.argv[8], encoding="utf-8", errors="replace") as f:
        broken = f.read()
except FileNotFoundError:
    broken = ""
try:
    with open(baseline_path, encoding="utf-8") as f:
        stored = json.load(f)
except FileNotFoundError:
    stored = {}
# A run over named packages compares and rewrites only their entries; the
# others are kept as stored.
baseline = {k: v for k, v in stored.items() if not selected or k in selected}
kept = {k: v for k, v in stored.items() if selected and k not in selected}

current, lowered, timed_out_pkgs = {}, False, set()
for line in open(index_path, encoding="utf-8"):
    # A third field is the budget of the rerun whose report is the result.
    pkg, path, *rerun = line.split()
    note = f" (rerun with 1 worker at --timeout-coefficient {rerun[0]})" if rerun else ""
    if path == "-":
        print(f"skip  {pkg}: no mutants")
        continue
    with open(path, encoding="utf-8") as f:
        report = json.load(f)
    # Counted as in timed_out() in the shell part; change both together.
    timed_out = sum(1 for f in report.get("files", []) for m in f.get("mutations", []) if m.get("status") == "TIMED OUT")
    if timed_out:
        print(f"FAIL  {pkg}: {timed_out} mutant(s) timed out{note}, so the score means nothing; "
              "raise the last entry of budgets in scripts/mutation.sh, or the mutant hangs")
        timed_out_pkgs.add(pkg)
        continue
    # gremlins counts killed, lived and not viable mutants in mutants_total,
    # leaves not covered ones out, and reports both scores as 0 when no
    # mutant was killed or lived. A package whose mutants are all covered and
    # not viable, such as one error message built with `+`, has no score, as
    # one with no mutants. One with uncovered mutants keeps its score, 0
    # coverage when no covered mutant compiles, so untested code still
    # counts against it.
    not_viable = report["mutants_not_viable"]
    if report["mutants_total"] == not_viable and report["mutants_not_covered"] == 0:
        print(f"skip  {pkg}: no mutants that compile ({not_viable} not viable, none uncovered)"
              if not_viable else f"skip  {pkg}: no scored mutants")
        continue
    now = {"efficacy": round(report["test_efficacy"], 2), "coverage": round(report["mutations_coverage"], 2)}
    current[pkg] = now
    before = baseline.get(pkg)
    if before is not None and not isinstance(before, dict):
        before = {"efficacy": before}  # baseline written before coverage was ratcheted
    if before is None:
        print(f"new   {pkg}: efficacy {now['efficacy']}%, coverage {now['coverage']}% (no baseline yet){note}")
        continue
    drops = [k for k in ("efficacy", "coverage") if now[k] + 1e-9 < before.get(k, 0)]
    state = "FAIL " if drops else "ok   "
    lowered |= bool(drops)
    print(f"{state} {pkg}: efficacy {now['efficacy']}% (baseline {before.get('efficacy')}%), "
          f"coverage {now['coverage']}% (baseline {before.get('coverage')}%){note}")

# A package with timed-out mutants has no numbers in this run; it is
# reported above, not as missing. An entry without a score is removed only
# when --drop names it.
missing = sorted(set(baseline) - set(current) - timed_out_pkgs)
for pkg in missing:
    if pkg in dropping:
        print(f"drop  {pkg}: in the baseline but has no scored mutants now; --drop removes its entry")
    else:
        print(f"FAIL  {pkg}: in the baseline but has no scored mutants now (deleted, its code moved, "
              f"or all of its mutants are covered and none compiles); if so, remove the entry with "
              f"--update --drop {pkg}")
unnamed = [pkg for pkg in missing if pkg not in dropping]
# --drop never removes an entry that has numbers, or one this run could not
# score because it timed out.
scored = sorted(dropping & (set(current) | timed_out_pkgs))
for pkg in scored:
    print(f"FAIL  --drop {pkg}: the package has mutants in this run, so its entry stays")

# The wrapper records every go test it could not judge, such as a setup
# failure, a full disk or a killed linker. gremlins reads such a run as
# LIVED, so the numbers of this run mean nothing.
runs = broken.count("\n== go ") + broken.startswith("== go ")
if runs:
    print(f"FAIL  the go wrapper recorded {runs} go test run(s) that failed for another reason than "
          "a test failure or a compile error, so this run's numbers mean nothing; the first lines:")
    print("\n".join("      " + line for line in broken.splitlines()[:40]))

failed = lowered or bool(timed_out_pkgs) or bool(unnamed) or bool(scored) or bool(runs)
if update:
    # Writing current now would drop the entry of every package that timed
    # out, so no flag allows it, and none allows the other refusals but a
    # lower number.
    if timed_out_pkgs:
        print("refusing --update: mutants timed out in " + ", ".join(sorted(timed_out_pkgs)) +
              ", so this run has no numbers for them")
        sys.exit(1)
    if runs:
        print("refusing --update: the go wrapper recorded runs it could not judge; fix the host or the "
              "toolchain and run again")
        sys.exit(1)
    if unnamed or scored:
        print("refusing --update: every entry without a score must be named with --drop, and only such "
              "an entry")
        sys.exit(1)
    if lowered and not allow_drop:
        print("refusing --update: a number went down; use --allow-drop and say why in the commit")
        sys.exit(1)
    # The shell copies the rewrite into the working tree. An entry named by
    # --drop is in neither kept nor current.
    with open(new_path, "w", encoding="utf-8") as f:
        json.dump(dict(sorted({**kept, **current}.items())), f, indent=2)
        f.write("\n")
    sys.exit(0)
if set(current) - set(baseline):
    print("FAIL  new packages have no baseline; run scripts/mutation.sh --update")
    failed = True
sys.exit(1 if failed else 0)
PY
if [[ $update == true ]] && ((rc == 0)); then
	cp "$results/new.json" "$baseline"
	written=true
	echo "updated $baseline"
fi
if [[ $publish == true ]]; then
	publish_armed=false
	state=success note=""
	if ((rc != 0)); then
		state=failure
	elif [[ $update == true ]]; then
		# merge-pr.sh accepts this status for a later commit that changes
		# only the baselines, so it tells the author to commit the new ones.
		note=" (unchanged)"
		if [[ $(expected_blob) != "$head_blob" ]]; then
			note=" (updated: commit it)"
		fi
	fi
	publish "$state" "$(describe "$(ending "$note")")" || exit 1
fi
if ((rc != 0)); then
	exit "$rc"
fi
