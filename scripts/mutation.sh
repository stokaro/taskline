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
#        scripts/mutation.sh [--changed] --shard I/N --partial DIR
#        scripts/mutation.sh [--changed] --merge DIR --goos GOOS [--update [--allow-drop] [--drop PACKAGE]...]
#   --update      rewrite the baseline from this run to lock in an improvement;
#                 refused if any number would go down, any mutant timed out,
#                 the wrapper recorded a run it could not judge, or an entry
#                 has no score now and neither flag below removes it
#   --allow-drop  with --update, accept lower numbers (say why in the commit).
#                 In a full sweep, which records the whole baseline again, as
#                 the ci workflow does for a change to the ratchet, it also
#                 removes every entry the sweep finds no score for and prints
#                 each one. The other refusals stay
#   --drop PACKAGE
#                 with --update, remove the baseline entry of PACKAGE, a
#                 package directory such as internal/invariant. The run must
#                 compare that entry and find no score for it: none of its
#                 mutants is scored, or its code was deleted or moved. Use
#                 it with --changed, as in --changed --update --drop
#                 PACKAGE, so that only the changed packages are swept.
#                 Without --drop such an entry fails a run over named or
#                 changed packages, --allow-drop or not, so no entry of a
#                 partial run disappears unnamed, with one exception: a
#                 --changed run removes, and prints, every entry whose
#                 directory holds no package that go list ./... lists at
#                 HEAD, since this system can never score it again. Repeat
#                 it for each entry.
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
#                 whose tests import the package of such a file directly,
#                 with the packages that enclose it: a change to a test
#                 helper such as internal/testlimit changes what those tests
#                 kill. A package whose tests reach that package only
#                 through another one is not added. A _test.go file selects
#                 no importer, since other packages' tests cannot use it. A
#                 change to go.mod or go.sum selects every package. Baseline
#                 entries that are or enclose such a directory are compared
#                 too: an entry whose directory holds no package of go list
#                 ./... at HEAD, because its code was deleted or moved or
#                 builds only on other systems, is removed, and the entry
#                 of a package without a score fails as missing. It fetches
#                 nothing, uses the origin/master this clone has and prints
#                 the merge base. Uncommitted changes select nothing. With
#                 nothing selected it exits 0.
#   --shard I/N   select the packages as a run without it does, with
#                 --changed or every package, split them into N
#                 shards and sweep only shard I, numbered from 1. The split
#                 is the same on every run of the same commit: largest
#                 package first, each to the shard with the fewest lines so
#                 far, a package weighing the lines of the non-test Go files
#                 in its directory tree, since gremlins sweeps the tree. It
#                 compares nothing and writes no baseline: it writes the
#                 selection, the split and this shard's reports to the empty
#                 or missing directory --partial DIR names, and exits 0 once
#                 gremlins has run on every package of the shard
#   --merge DIR   read the partial results that every shard of one run wrote,
#                 each to a directory of its own under DIR, or to DIR itself
#                 for a lone shard, and compare them as one run, with
#                 --update and the other flags as usual. It refuses to merge
#                 unless every shard from 1 to N is there exactly once, all
#                 of them ran on --goos GOOS, made the same selection and
#                 split for the commit at HEAD, with --changed exactly when
#                 the merge has it, and each holds a result for every
#                 package of its shard and nothing else. It runs no go
#                 command, so it needs no toolchain.
#   --goos GOOS   with --merge, the system the shards ran on, such as linux;
#                 the merge compares quality/mutation-baseline-GOOS.json
#
# The ci workflow sweeps a pull request's head in shards on each system,
# with --changed --shard I/N, or --shard I/N alone for a change to the
# ratchet or a manual run of the workflow, and its mutation-darwin and
# mutation-linux jobs merge each system's shards with the same --changed or
# none, --merge and --update. When a baseline changes, the job
# uploads the file as an artifact and fails until that file is committed.
# scripts/merge-pr.sh requires both jobs' check runs on the head commit
# when the change holds a file under cmd/ or internal/, or go.mod or
# go.sum (docs/quality-and-testing.md).
set -euo pipefail

usage="usage: scripts/mutation.sh [--update [--allow-drop] [--drop PACKAGE]...] [PACKAGE...]
       scripts/mutation.sh --changed [--update [--allow-drop] [--drop PACKAGE]...]
       scripts/mutation.sh [--changed] --shard I/N --partial DIR
       scripts/mutation.sh [--changed] --merge DIR --goos GOOS [--update [--allow-drop] [--drop PACKAGE]...]"
update=false
allow_drop=false
changed=false
shard=""
partial=""
merge=""
merge_goos=""
selected=()
drops=()
while (($# > 0)); do
	case $1 in
	--update) update=true ;;
	--allow-drop) allow_drop=true ;;
	--changed) changed=true ;;
	--shard | --partial | --merge | --goos)
		if (($# < 2)) || [[ -z $2 || $2 == -* ]]; then
			echo "mutation: $1 takes a value" >&2
			echo "$usage" >&2
			exit 2
		fi
		case $1 in
		--shard) shard=$2 ;;
		--partial) partial=$2 ;;
		--merge) merge=$2 ;;
		--goos) merge_goos=$2 ;;
		esac
		shift
		;;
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
if [[ -n $shard || -n $partial ]]; then
	if [[ -z $shard || -z $partial ]]; then
		echo "mutation: --shard and --partial go together" >&2
		echo "$usage" >&2
		exit 2
	fi
	shard_index=${shard%%/*} shard_count=${shard#*/}
	if ! [[ $shard =~ ^[1-9][0-9]*/[1-9][0-9]*$ ]] || ((shard_index > shard_count)); then
		echo "mutation: --shard takes I/N with 1 <= I <= N, such as 2/8" >&2
		exit 2
	fi
	if [[ $update == true ]]; then
		echo "mutation: a shard compares nothing; --merge takes --update and its flags" >&2
		exit 2
	fi
	if ((${#selected[@]} > 0)); then
		echo "mutation: a shard selects with --changed or sweeps every package, not named ones" >&2
		echo "$usage" >&2
		exit 2
	fi
	if [[ -e $partial ]] && [[ ! -d $partial || -n $(ls -A "$partial") ]]; then
		echo "mutation: --partial $partial must name an empty or missing directory" >&2
		exit 2
	fi
fi
if [[ -n $merge ]]; then
	if [[ -n $shard ]] || ((${#selected[@]} > 0)); then
		echo "mutation: --merge takes the selection from the shards, not from --shard or names" >&2
		echo "$usage" >&2
		exit 2
	fi
	if ! [[ $merge_goos =~ ^[a-z][a-z0-9]*$ ]]; then
		echo "mutation: --merge takes --goos GOOS, the system the shards ran on, such as linux" >&2
		echo "$usage" >&2
		exit 2
	fi
	if [[ ! -d $merge ]]; then
		echo "mutation: --merge $merge is not a directory" >&2
		exit 2
	fi
elif [[ -n $merge_goos ]]; then
	echo "mutation: --goos only goes with --merge; other runs use the system of go env GOOS" >&2
	echo "$usage" >&2
	exit 2
fi

# gremlins reads every GREMLINS_* variable as a setting, ahead of any file.
# No run takes one from its environment, such as the [env] of a mise.toml
# that mise exec applies, since every baseline comes from gremlins' defaults
# and the flags of unleash.
unset "${!GREMLINS_@}"

# The directories of --partial and --merge are named from where the script
# starts; it then works from the module root.
if [[ -n $partial && $partial != /* ]]; then
	partial=$PWD/$partial
fi
if [[ -n $merge && $merge != /* ]]; then
	merge=$PWD/$merge
fi
root=$(git rev-parse --show-toplevel)
cd "$root"
results=$(mktemp -d)
trap 'rm -rf "$results"' EXIT
if [[ -n $merge ]]; then
	# The shards' results, checked and joined into what one run over all
	# their packages would have produced: the selection, the index of
	# reports and the wrapper's log. A merge compares the commit at HEAD,
	# so the shards must have swept that commit, on the system whose
	# baseline it compares, with the selection its --changed asks for.
	mode=full
	if [[ $changed == true ]]; then
		mode=changed
	fi
	python3 -I - "$merge" "$(git rev-parse HEAD)" "$results" "$merge_goos" "$mode" <<'PY'
import json, os, sys

merge_dir, head, results, goos, mode = sys.argv[1:6]


def fail(message):
    sys.exit(f"mutation: --merge {merge_dir}: {message}")


if os.path.lexists(os.path.join(merge_dir, "plan.json")):
    # A lone shard's result, which actions/download-artifact may extract
    # into the directory itself.
    parts = {".": merge_dir}
else:
    parts = {}
    for name in sorted(os.listdir(merge_dir)):
        part = os.path.join(merge_dir, name)
        if not os.path.isdir(part) or os.path.islink(part):
            fail(f"{name} is not the directory of a partial result")
        parts[name] = part
    if not parts:
        fail("it holds no partial result")
names = sorted(parts)
plans = {}
for name, part in parts.items():
    try:
        with open(os.path.join(part, "plan.json"), encoding="utf-8") as f:
            plans[name] = json.load(f)
    except (OSError, ValueError) as error:
        fail(f"{name} has no readable plan.json: {error}")
first = plans[names[0]]
if not isinstance(first, dict) or first.get("version") != 1:
    fail(f"{names[0]}/plan.json is not a plan this script writes")
same = lambda plan: {k: v for k, v in plan.items() if k != "shard"} if isinstance(plan, dict) else plan
for name, plan in plans.items():
    if same(plan) != same(first):
        fail(f"{name} made another selection or split than {names[0]}")
if first["head"] != head:
    fail(f"the shards swept {first['head']}, not HEAD ({head})")
if first["goos"] != goos:
    fail(f"the shards ran on {first['goos']}, not on {goos}")
if first["mode"] != mode:
    fail(f"the shards made the {first['mode']} selection, and this merge takes the {mode} one; "
         "give the merge --changed exactly when the shards had it")
count = first["shards"]
numbers = sorted(plan["shard"] for plan in plans.values())
missing = sorted(set(range(1, count + 1)) - set(numbers))
if missing:
    fail(f"shard(s) {', '.join(map(str, missing))} of {count} are missing")
if numbers != list(range(1, count + 1)):
    fail(f"the shards are {numbers}, not each of 1 to {count} once")
assignment, packages = first["assignment"], first["packages"]
assigned = [pkg for shard in assignment for pkg in shard]
if len(assignment) != count or sorted(assigned) != sorted(packages) or len(set(assigned)) != len(assigned):
    fail("the split does not hold every package exactly once")
index, broken = [], []
for name, plan in sorted(plans.items(), key=lambda item: item[1]["shard"]):
    part = parts[name]
    seen = []
    try:
        lines = open(os.path.join(part, "index"), encoding="utf-8").read().splitlines()
        broken.append(open(os.path.join(part, "broken.log"), encoding="utf-8", errors="replace").read())
    except OSError as error:
        fail(f"{name} is incomplete: {error}")
    for line in lines:
        fields = line.split()
        if not fields:
            continue
        if len(fields) not in (2, 3):
            fail(f"{name}/index has the line {line!r}")
        pkg, path, *rerun = fields
        if path != "-":
            report = os.path.join(part, path)
            if os.path.dirname(path) != "reports" or not os.path.isfile(report) or os.path.islink(report):
                fail(f"{name}/index names {path!r}, which is not a report of the shard")
            path = report
        index.append(" ".join([pkg, path, *rerun]))
        seen.append(pkg)
    # The split holds every package once, so a shard's list has no
    # repeats, and neither has a list equal to it.
    want = assignment[plan["shard"] - 1]
    if sorted(seen) != sorted(want):
        fail(f"shard {plan['shard']} ({name}) has results for {sorted(seen)}, not for its packages {sorted(want)}")


def write(name, lines):
    with open(os.path.join(results, name), "w", encoding="utf-8") as f:
        f.write("".join(line + "\n" for line in lines))


write("index", index)
write("selected", first["selected"])
write("removed", first["removed"])
with open(os.path.join(results, "broken.log"), "w", encoding="utf-8") as f:
    f.write("".join(broken))
print(f"mutation: merging {count} shard(s) of the {first['mode']} sweep of {head[:12]} on {first['goos']}: "
      f"{len(packages)} package(s)")
PY
	goos=$merge_goos
	if [[ $changed == true && ! -s $results/selected ]]; then
		echo "mutation: no Go package changed"
		exit 0
	fi
else
	module=$(go list -m)
	goos=$(go env GOOS)
fi
baseline=quality/mutation-baseline-$goos.json
# gremlins reads its settings from the first .gremlins file it finds in
# /etc/gremlins, the user's configuration directories, the module root or
# the current directory. Every run names an empty file instead, so that only
# gremlins' defaults and the flags of unleash decide the mutants and budgets.
gremlins_config=$results/gremlins.yaml
: >"$gremlins_config"

if [[ $changed == true && -n $(git status --porcelain --untracked-files=all -- cmd internal go.mod go.sum) ]]; then
	echo "mutation: uncommitted changes select no package; --changed reads the commits up to HEAD" >&2
fi

# Timeout budgets, as multiples of a package's coverage run (gremlins'
# --timeout-coefficient). Every package runs at the first with two workers;
# each later one is a rerun with one worker.
budgets=(10 30 60)
# gremlins times each mutant against its coverage run; a cached run takes
# almost no time and would shrink the budget, above all on a rerun.
export GOFLAGS="${GOFLAGS:+$GOFLAGS }-count=1"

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

# summary PACKAGE REPORT SECONDS prints the result of one package as it
# finishes, so that a long sweep shows its progress.
summary() {
	python3 -I -c '
import json, sys
with open(sys.argv[2], encoding="utf-8") as f:
    r = json.load(f)
timed_out = sum(1 for f in r.get("files", []) for m in f.get("mutations", []) if m.get("status") == "TIMED OUT")
counts = [r.get(k, "?") for k in ("mutants_killed", "mutants_lived", "mutants_not_covered", "mutants_not_viable")]
print("mutation: %s: efficacy %s%%, coverage %s%%; %s killed, %s lived, %s not covered, %s not viable, %s timed out (%ss)"
      % (sys.argv[1], round(r.get("test_efficacy", 0), 2), round(r.get("mutations_coverage", 0), 2), *counts, timed_out, sys.argv[3]))
' "$1" "$2" "$3" >&2
}

# The entries of the baseline the run compares against, one per line.
python3 -I - "$baseline" >"$results/keys" <<'PY'
import json, sys
try:
    with open(sys.argv[1], encoding="utf-8") as f:
        print("\n".join(json.load(f)))
except FileNotFoundError:
    pass
PY

if [[ -z $merge ]]; then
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
		# any more, but its baseline entry must still be compared, so that the
		# run removes it: every baseline entry that is or encloses the
		# directory of a changed path joins the compare set.
		while read -r dir; do
			awk -v d="$dir" 'NF && (tolower($0) == tolower(d) || index(tolower(d), tolower($0) "/") == 1)' "$results/keys"
		done <"$results/dirs" | sort -u >"$results/entries"
		if [[ ! -s $results/packages && ! -s $results/entries ]]; then
			echo "mutation: no Go package changed"
			# A shard still writes its empty result, so that the merge finds
			# every shard.
			if [[ -z $shard ]]; then
				exit 0
			fi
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
			# Such an entry has no package of go list ./... in its directory
			# at HEAD: the package was deleted or moved, or builds only on
			# other systems. This system can never score it again, and the
			# ci workflow cannot pass --drop, so the run removes the entry and
			# prints it; scripts/merge-pr.sh lists every removal for
			# --accept-baseline-drop. The entry of a package without a score
			# is swept, and fails as missing until --drop names it.
			sed '/^$/d' <<<"$gone" >"$results/removed"
			sort -u "$results/swept" "$results/entries" >"$results/selected"
		else
			cp "$results/swept" "$results/selected"
		fi
	else
		: >"$results/selected"
	fi
	if [[ ! -e $results/removed ]]; then
		: >"$results/removed"
	fi
	if [[ -n $shard ]]; then
		# The split, the same on every shard of a run since each makes the
		# same selection from the same commit: largest package first, each
		# to the shard with the fewest lines so far. A package weighs the
		# lines of the non-test Go files in its directory tree, outside
		# testdata and the directories go ignores, since gremlins sweeps
		# the tree.
		mode=full
		if [[ $changed == true ]]; then
			mode=changed
		fi
		python3 -I - "$module" "$results" "$shard_index" "$shard_count" "$goos" "$(git rev-parse HEAD)" "$mode" <<'PY'
import json, os, sys

module, results = sys.argv[1:3]
index, count = int(sys.argv[3]), int(sys.argv[4])
goos, head, mode = sys.argv[5:8]


def lines(name):
    with open(os.path.join(results, name), encoding="utf-8") as f:
        return [line.strip() for line in f if line.strip()]


def weight(rel):
    total = 0
    for top, dirs, files in os.walk(rel):
        dirs[:] = [d for d in dirs if d != "testdata" and not d.startswith((".", "_"))]
        for name in files:
            if name.endswith(".go") and not name.endswith("_test.go"):
                with open(os.path.join(top, name), "rb") as f:
                    total += sum(1 for _ in f)
    return max(total, 1)


rel = {pkg: pkg[len(module) + 1:] if pkg.startswith(module + "/") else pkg for pkg in lines("packages")}
weights = {r: weight(r) for r in rel.values()}
assignment, loads = [[] for _ in range(count)], [0] * count
for r in sorted(weights, key=lambda r: (-weights[r], r)):
    shard = min(range(count), key=lambda k: (loads[k], k))
    assignment[shard].append(r)
    loads[shard] += weights[r]
assignment = [sorted(shard) for shard in assignment]
plan = {
    "version": 1, "goos": goos, "module": module, "head": head, "mode": mode,
    "shards": count, "shard": index, "packages": sorted(weights), "weights": weights,
    "selected": lines("selected"), "removed": lines("removed"), "assignment": assignment,
}
with open(os.path.join(results, "plan.json"), "w", encoding="utf-8") as f:
    json.dump(plan, f, indent=1, sort_keys=True)
    f.write("\n")
mine = assignment[index - 1]
with open(os.path.join(results, "packages"), "w", encoding="utf-8") as f:
    f.write("".join(pkg + "\n" for pkg, r in sorted(rel.items()) if r in mine))
print(f"mutation: shard {index}/{count} sweeps {len(mine)} of {len(weights)} package(s), "
      f"{loads[index - 1]} of {sum(weights.values())} lines: {' '.join(mine)}")
PY
	fi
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

broken_log=$shim/broken.log
if [[ -n $merge ]]; then
	broken_log=$results/broken.log
else
	# A shard or a --changed run may have no package to sweep, and then
	# needs neither gremlins nor the wrapper.
	if [[ -s $results/packages ]]; then
		go build -modfile=tools/go.mod -o "$gremlins" github.com/go-gremlins/gremlins/cmd/gremlins
		write_shim
	fi
	while read -r pkg; do
		rel=${pkg#"$module"/}
		name=$(tr / _ <<<"$rel")
		out="$results/$name.json"
		log=${out%.json}.log
		# A generous timeout and few workers: the import-graph tests are slow, and
		# a mutant that times out under contention leaves the score meaningless.
		started=$SECONDS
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
			summary "$rel" "$out" $((SECONDS - started))
		elif grep -qxF 'No results to report.' "$log"; then
			# gremlins writes no report for a package without mutants; this exact
			# line is the only evidence that the missing file means "none".
			echo "$rel -"
			echo "mutation: $rel: no mutants ($((SECONDS - started))s)" >&2
		else
			echo "mutation: gremlins wrote no report for $rel; its output:" >&2
			cat "$log" >&2
			exit 1
		fi
	done <"$results/packages" >"$results/index"
	if [[ -n $shard ]]; then
		# The shard's result, for --merge: its plan, an index of its
		# packages with the reports named relative to the directory, and
		# the wrapper's log, empty when nothing was recorded.
		mkdir -p "$partial/reports"
		cp "$results/plan.json" "$partial/plan.json"
		while read -r rel path rerun; do
			if [[ $path == - ]]; then
				echo "$rel -"
			else
				cp "$path" "$partial/reports/"
				echo "$rel reports/${path##*/}${rerun:+ $rerun}"
			fi
		done <"$results/index" >"$partial/index"
		if [[ -e $broken_log ]]; then
			cp "$broken_log" "$partial/broken.log"
		else
			: >"$partial/broken.log"
		fi
		echo "mutation: shard $shard wrote its result to $partial"
		exit 0
	fi
fi

rc=0
python3 -I - "$baseline" "$results/index" "$update" "$allow_drop" "$results/selected" "$results/new.json" \
	"$results/drops" "$broken_log" "$results/removed" "$changed" <<'PY' || rc=$?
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
with open(sys.argv[9], encoding="utf-8") as f:
    removed = {line.strip() for line in f if line.strip()}
changed = sys.argv[10] == "true"
try:
    with open(baseline_path, encoding="utf-8") as f:
        stored = json.load(f)
except FileNotFoundError:
    stored = {}
# A run over named packages compares and rewrites only their entries; the
# others are kept as stored. A full sweep compares every entry.
full = not selected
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
# reported above, not as missing. An entry without a score is removed when
# --drop names it, when a --changed run finds no package in its directory
# at HEAD, or by a full sweep with --update --allow-drop, which records
# the whole baseline again and has no list of packages to name it in. Such
# a sweep comes with a ratchet change, which commits both baselines, so
# every removed entry is in the reviewed diff, and scripts/merge-pr.sh
# lists every removal for --accept-baseline-drop.
rerecord = full and update and allow_drop
missing = sorted(set(baseline) - set(current) - timed_out_pkgs)
for pkg in missing:
    if pkg in dropping:
        print(f"drop  {pkg}: in the baseline but has no scored mutants now; --drop removes its entry")
    elif pkg in removed:
        print(f"drop  {pkg}: in the baseline but go list ./... lists no package in its directory at HEAD; "
              "--changed removes its entry")
    elif rerecord:
        print(f"drop  {pkg}: in the baseline but has no scored mutants now; the full sweep with "
              f"--update --allow-drop records the baseline again without it")
    else:
        again = (f"--changed --update --drop {pkg}" if changed else
                 f"--update --drop {pkg} and the same packages" if selected else f"--update --drop {pkg}")
        print(f"FAIL  {pkg}: in the baseline but has no scored mutants now (deleted, its code moved, or all of its "
              f"mutants are covered and none compiles); if so, remove the entry by running again with {again}")
unnamed = [] if rerecord else [pkg for pkg in missing if pkg not in dropping and pkg not in removed]
# --drop never removes an entry that has numbers, or one this run could not
# score because it timed out.
scored = sorted(dropping & (set(current) | timed_out_pkgs))
for pkg in scored:
    print(f"FAIL  --drop {pkg}: the package has mutants in this run, so its entry stays")

# The wrapper records every go test it could not judge, such as a setup
# failure, a full disk or a killed linker. gremlins reads such a run as
# LIVED, so the numbers of this run mean nothing. Anything in the log
# counts, whatever its shape, so a record cut short still fails the run.
broken_run = bool(broken.strip())
if broken_run:
    runs = max(broken.count("\n== go ") + broken.startswith("== go "), 1)
    print(f"FAIL  the go wrapper recorded {runs} go test run(s) that failed for another reason than "
          "a test failure or a compile error, so this run's numbers mean nothing; the first lines:")
    print("\n".join("      " + line for line in broken.splitlines()[:40]))

failed = lowered or bool(timed_out_pkgs) or bool(unnamed) or bool(scored) or broken_run
if update:
    # Writing current now would drop the entry of every package that timed
    # out, so no flag allows it, and none allows the other refusals but a
    # lower number.
    if timed_out_pkgs:
        print("refusing --update: mutants timed out in " + ", ".join(sorted(timed_out_pkgs)) +
              ", so this run has no numbers for them")
        sys.exit(1)
    if broken_run:
        print("refusing --update: the go wrapper recorded runs it could not judge; fix the host or the "
              "toolchain and run again")
        sys.exit(1)
    if unnamed or scored:
        print("refusing --update: every entry without a score must be named with --drop, and only such "
              "an entry, unless a full sweep runs with --allow-drop")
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
	echo "updated $baseline"
fi
if ((rc != 0)); then
	exit "$rc"
fi
