#!/usr/bin/env bash
# The native macOS lanes (docs/quality-and-testing.md §5.1). The ci workflow
# runs them on GitHub's macOS runners with --no-post; they also run on any
# Apple Silicon Mac.
#
# Usage: scripts/native-check.sh fast|full|ui [--no-post]
#
#   fast  darwin/arm64 build and tests with cgo, the helper build-info check,
#         project generation, the Xcode build, the Swift linters, the String
#         Catalog check, unit tests under Thread Sanitizer, helper reproducibility
#         and isolated Release installation and recovery. Never takes
#         over the keyboard or mouse.
#   full  fast plus the Address Sanitizer pass, notification integration,
#         and performance measurements.
#         Used at checkpoints and weekly.
#   ui    XCUITest and accessibility audits. CI runs them in the native-ui
#         job; run on a Mac in use, they take over its keyboard and mouse.
#
# scripts/native-xcode.sh implements the Xcode lanes and decides which of
# them have nothing to run yet; such a step is recorded as skipped.
#
# The lanes run in a detached worktree of HEAD, so uncommitted edits and
# ignored files of the working copy cannot leak into the result. The only
# ignored input copied in is the local signing configuration, and its hash is
# recorded. The result is written to build/evidence/native-<mode>-<tree>.json,
# the logs and .xcresult bundles of the Xcode lanes next to it in
# build/evidence/native-<mode>-<tree>/. Without --no-post the result is also
# published as a commit status on HEAD (`native-check` for fast and full,
# `native-ui` for ui); the merge guard does not read those statuses, only the
# check runs of the ci workflow. A later commit with the same tree, for
# example after a merge that changes nothing, reuses the evidence when the
# host toolchain is unchanged.
set -euo pipefail

mode=${1:-}
post=true
[[ ${2:-} == --no-post ]] && post=false
case $mode in
fast | full | ui) ;;
*)
	echo "usage: scripts/native-check.sh fast|full|ui [--no-post]" >&2
	exit 2
	;;
esac

root=$(git rev-parse --show-toplevel)
cd "$root"

die() {
	echo "native-check: $*" >&2
	exit 1
}

[[ $(uname -s) == Darwin && $(uname -m) == arm64 ]] || die "requires macOS on Apple Silicon"
[[ -z $(git status --porcelain) ]] || die "the working tree has uncommitted changes; evidence must describe a commit"
# A subset of the UI tests is no evidence for the native-ui status.
[[ $mode != ui || -z ${NATIVE_UI_ONLY:-} ]] ||
	die "NATIVE_UI_ONLY is set; run a subset with scripts/native-xcode.sh ui, which publishes nothing"

head=$(git rev-parse HEAD)
tree=$(git rev-parse 'HEAD^{tree}')
context=native-check
[[ $mode == ui ]] && context=native-ui
evidence_dir=$root/build/evidence
evidence="$evidence_dir/native-$mode-$tree.json"
app_spec=apps/macos/project.yml
local_config=apps/macos/Config/Local.xcconfig

# The environment the lanes see: no workspace file and no global flags.
export GOWORK=off GOFLAGS=

work_parent=$(mktemp -d)
work="$work_parent/tree"
results="$evidence_dir/native-$mode-$tree"
# Per run: a DerivedData of its own, removed with the worktree, and the
# results directory of this tree and mode, replaced. The synthetic stores of
# the performance and UI lanes take minutes to make, so they are kept in
# this checkout's build directory; they hold made-up tasks keyed by the
# store schema and affect only the timings. The Swift package checkouts are
# kept there too; Package.resolved decides which commit a build uses.
export NATIVE_DERIVED_DATA="$work_parent/DerivedData" NATIVE_RESULTS_DIR="$results"
export NATIVE_SEED_CACHE="$root/build/native/perf-seeds"
export NATIVE_PACKAGE_CACHE="$root/build/native/SourcePackages"
cleanup() {
	git -C "$root" worktree remove --force "$work" 2>/dev/null || true
	rm -rf "$work_parent"
}
trap cleanup EXIT
git worktree add --detach --quiet "$work" "$head"
if [[ -f $local_config ]]; then
	cp "$local_config" "$work/$local_config"
fi

host_model=$(sysctl -n hw.model)
macos=$(sw_vers -productVersion)
# Measured where the lanes run: a tool-version file in the working copy could
# select a different Go than the one the worktree uses.
go_version=$(cd "$work" && go env GOVERSION)
go_env_hash=$(cd "$work" && go env CC CXX CGO_CFLAGS CGO_CXXFLAGS CGO_LDFLAGS GOEXPERIMENT GOARM64 | shasum -a 256 | cut -d' ' -f1)
if xcodebuild -version >/dev/null 2>&1; then
	xcode=$(xcodebuild -version | head -1 | sed 's/^Xcode //')
else
	xcode=none
fi
if [[ -f $local_config ]]; then
	local_config_hash=$(shasum -a 256 "$local_config" | cut -d' ' -f1)
else
	local_config_hash=none
fi

post_status() {
	local state=$1 description=$2 repo
	if [[ $post != true ]]; then
		echo "native-check: --no-post; would publish $context=$state ($description)"
		return 0
	fi
	repo=$(gh repo view --json nameWithOwner --jq .nameWithOwner)
	gh api "repos/$repo/commits/$head" --silent 2>/dev/null ||
		die "commit $head is not on GitHub yet; push it, then run again (the evidence is kept and reused)"
	gh api "repos/$repo/statuses/$head" --silent \
		-f state="$state" -f context="$context" -f description="${description:0:140}"
	echo "native-check: published $context=$state on $head"
}

describe() {
	local skipped=$1 text="$mode on $host_model, macOS $macos, Xcode $xcode, $go_version"
	[[ $skipped -eq 0 ]] || text="$text; $skipped step(s) skipped, nothing to check yet"
	echo "$text"
}

# Reuse only a successful record for the same tree, mode and toolchain.
# Only a new run counts as a second reference observation.
if [[ -f $evidence && ${NATIVE_REMEASURE:-0} != 1 ]]; then
	reuse=$(
		python3 -I - "$evidence" "$go_version" "$xcode" "$macos" "$local_config_hash" "$go_env_hash" <<'PY'
import json, sys
path, go, xcode, macos, cfg, goenv = sys.argv[1:7]
r = json.load(open(path, encoding="utf-8"))
h = r.get("host", {})
key = (h.get("go"), h.get("xcode"), h.get("macos"), h.get("local_config"), h.get("go_env"))
same = r.get("state") == "success" and key == (go, xcode, macos, cfg, goenv)
print(r.get("skipped", 0) if same else "no")
PY
	)
	if [[ $reuse != no ]]; then
		echo "native-check: reusing $evidence (same tree and toolchain)"
		post_status success "$(describe "$reuse") (reused evidence for tree ${tree:0:12})"
		exit 0
	fi
fi

# A step returns 0 for pass and $skip when its subject does not exist yet;
# anything else is a failure. Each step runs in a subshell with errexit in
# effect (a function called as an `if` condition would run with errexit off),
# so the first failing command fails the step.
skip=99
skipped=0
steps=()
run_step() {
	local name=$1 rc start seconds
	shift
	echo "==> $name"
	start=$SECONDS
	set +e
	(
		set -e
		cd "$work"
		"$@"
	)
	rc=$?
	set -e
	seconds=$((SECONDS - start))
	case $rc in
	0) steps+=("$name=pass=$seconds") ;;
	"$skip")
		steps+=("$name=skipped=$seconds")
		skipped=$((skipped + 1))
		;;
	*)
		steps+=("$name=fail=$seconds")
		write_evidence failure
		die "step failed: $name (exit $rc)"
		;;
	esac
}

write_evidence() {
	mkdir -p "$evidence_dir"
	python3 -I - "$evidence" "$1" "$mode" "$head" "$tree" "$host_model" "$macos" "$xcode" "$go_version" "$local_config_hash" "$go_env_hash" "$skipped" "${results#"$root"/}" ${steps[@]+"${steps[@]}"} <<'PY'
import json, sys, datetime
path, state, mode, head, tree, model, macos, xcode, go, cfg, goenv, skipped, results = sys.argv[1:14]
steps = []
for s in sys.argv[14:]:
    name, result, seconds = s.split("=", 2)
    steps.append({"name": name, "result": result, "seconds": int(seconds)})
record = {
    "schema": 4, "mode": mode, "state": state, "commit": head, "tree": tree,
    "host": {"model": model, "macos": macos, "xcode": xcode, "go": go, "local_config": cfg, "go_env": goenv},
    "skipped": int(skipped), "steps": steps, "results": results,
    "finished_at": datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="seconds"),
}
with open(path, "w", encoding="utf-8") as f:
    json.dump(record, f, indent=2)
    f.write("\n")
PY
}

# Go lanes that need darwin: cgo builds, darwin-only files, the real Keychain store.
go_build() { CGO_ENABLED=1 go build ./...; }
go_vet() { CGO_ENABLED=1 go vet ./...; }
go_tests() { CGO_ENABLED=1 go test -count=1 ./...; }

# The bundled helper must carry cgo and must not be the crosscheck stub (ADR 0001).
helper_build_info() {
	if [[ ! -d cmd/taskline ]]; then
		echo "    no cmd/taskline yet; skipped"
		return "$skip"
	fi
	mkdir -p build/helper
	CGO_ENABLED=1 go build -trimpath -o build/helper/taskline ./cmd/taskline
	local info
	info=$(go version -m build/helper/taskline)
	if ! grep -qE '^\s+build\s+CGO_ENABLED=1$' <<<"$info"; then
		echo "    helper was built without CGO_ENABLED=1" >&2
		return 1
	fi
	if grep -qE '^\s+build\s+-tags=.*crosscheck' <<<"$info"; then
		echo "    helper was built with the crosscheck tag" >&2
		return 1
	fi
}

xcode_lanes() {
	local action=$1
	if [[ ! -f $app_spec ]]; then
		echo "    no $app_spec yet; skipped"
		return "$skip"
	fi
	if [[ $xcode == none ]]; then
		echo "    $app_spec exists but Xcode is not installed (only Command Line Tools)" >&2
		return 1
	fi
	if [[ ! -x scripts/native-xcode.sh ]]; then
		echo "    $app_spec exists but scripts/native-xcode.sh is missing" >&2
		return 1
	fi
	# Only that script decides what counts as skipped, so its status, 99
	# included, is the step's status.
	local rc=0
	scripts/native-xcode.sh "$action" || rc=$?
	return "$rc"
}

rm -rf "$results"
mkdir -p "$results"
run_step go-build go_build
run_step go-vet go_vet
run_step go-test go_tests
run_step helper-build-info helper_build_info
case $mode in
fast | full)
	run_step xcode-generate xcode_lanes generate
	run_step xcode-build xcode_lanes build
	run_step swift-lint xcode_lanes lint
	run_step string-catalog xcode_lanes strings
	run_step xcode-unit-tsan xcode_lanes unit-tsan
	run_step source-build xcode_lanes verify-release
	if [[ $mode == full ]]; then
		run_step xcode-unit-asan xcode_lanes unit-asan
		run_step notifications xcode_lanes notifications
		run_step xcode-performance xcode_lanes performance
	fi
	;;
ui) run_step xcode-ui xcode_lanes ui ;;
esac

# The lanes must not have changed tracked files, or the evidence would
# describe a tree that was not the one built.
dirty=$(git -C "$work" status --porcelain --untracked-files=no)
if [[ -n $dirty ]]; then
	steps+=("tree-unchanged=fail=0")
	write_evidence failure
	die "a lane modified tracked files: $dirty"
fi

write_evidence success
post_status success "$(describe "$skipped")"
