#!/usr/bin/env bash
# Merge a pull request only when every required signal is green on its head
# commit. A repository ruleset on master requires only the `ci` check; this
# script also requires the native jobs by name, adds what the ruleset
# cannot express and pins the merge to the checked commit
# (docs/quality-and-testing.md §10).
#
# Usage: scripts/merge-pr.sh <pr-number> [--dry-run]
#            [--accept-baseline-drop <sha>] [--reviewed-ci-change <sha>]
#
# Required on the head commit, each as check runs from GitHub Actions in a
# pull_request run of the ci workflow (.github/workflows/ci.yml, matched by
# its workflow id and path) whose latest attempts all concluded success, at
# least one per name:
#   - `ci`, always;
#   - `native-check`, `native-ui` and `native-min-os` when the change touches
#     native paths, as decided by master's copy of scripts/ci-changes.sh
#     over the full file list (old names of renamed files included). The
#     pull request's own copy of the rule is not trusted;
#   - `mutation-darwin` and `mutation-linux` when the file list holds a file
#     under cmd/ or internal/, or go.mod or go.sum, as decided by the same
#     master copy of scripts/ci-changes.sh. Each job fails until the head's
#     baseline of its system has the packages its run recorded and no number
#     above the run's. Such a pull request must not change the ratchet
#     itself (scripts/mutation.sh, scripts/mutation-shim.sh, tools/go.mod,
#     tools/go.sum or a gremlins configuration file .gremlins or
#     .gremlins.<ext> at the root), since the runs would then use its own
#     copy of the ratchet, and its head must hold the base branch's
#     scripts/mutation.sh, scripts/mutation-shim.sh, tools/go.mod and
#     tools/go.sum, since the jobs run the head's copies: a branch that
#     forked before a ratchet change would otherwise pass under the old
#     ratchet;
#   - `mutation-darwin` and `mutation-linux` when the pull request changes
#     the ratchet: scripts/mutation.sh, scripts/mutation-shim.sh,
#     tools/go.mod or tools/go.sum. Each job then sweeps every package and
#     passes only when the committed baseline of its system is exactly what
#     the sweep recorded. The guard decides this with the pattern below,
#     the ratchet paths of scripts/ci-changes.sh.
# The head of a pull request that needs either mutation job, a ratchet
# change included, must contain the base branch's latest commit to those
# four ratchet files, to scripts/ci-changes.sh, mise.toml, mise.lock or
# .github/workflows/ci.yml, since the jobs ran with the head's ratchet,
# rule, toolchain and workflow. The guard refuses a shallow clone, whose
# history is cut short.
# A job that was skipped, failed, cancelled or is still running counts as
# missing, and so does a run on another commit, from another event, for
# another head branch or repository, or started before this pull request
# was opened, or a check run that does not name this pull request and base
# branch. A check run names every open pull request whose head is its
# commit or branch, not only the one whose event started the run, so the
# guard also refuses a head commit that another open pull request shares,
# and a head branch that another open pull request comes from or that a
# closed one left on this commit.
#
# The guard also refuses, unless the merger overrides it for the head
# commit after a review:
#   - a pull request that lowers or removes an entry of
#     quality/mutation-baseline-linux.json or
#     quality/mutation-baseline-darwin.json, a ratchet change, an edit by
#     hand or a baseline-only change alike. The baselines of the base
#     branch's tip are compared with those of the tree the merge would land,
#     so a branch that is behind the base is judged on its own change. It
#     lists every such entry; --accept-baseline-drop <head sha> accepts them;
#   - a pull request that changes CI or what CI runs with: anything under
#     .github/, scripts/ or tools/, go.work, .xcode-version, .config/, the
#     zizmor configuration, the gitleaks configuration and ignore file,
#     gremlins configuration files, apps/macos/project.yml, any .xcconfig
#     file and any go.mod below the root, and at any depth a Makefile,
#     GNUmakefile, makefile or .mk file, a mise configuration,
#     .tool-versions, a golangci-lint configuration (.yml, .yaml, .toml or
#     .json), a shellcheckrc with or without the dot, a typos
#     configuration, the SwiftLint and swift-format configurations,
#     .editorconfig and .ignore. The ci workflow runs from the pull
#     request's own copy, like every pull_request workflow, so its result
#     proves nothing about such a change: a new .mise.toml could set GOFLAGS
#     so that the go job runs no test. The list errs on the side of asking.
#     It lists those files; --reviewed-ci-change <head sha> passes them once
#     an independent review has covered the change.
# Only the merger passes an override, after an independent review; the
# author of a pull request never passes one for it. Neither override helps
# a pull request that deletes or renames away a mutation baseline or whose
# baselines are not what scripts/mutation.sh reads; those are always
# refused.
#
# The pull request must be open, not a draft, mergeable and close at least
# one open issue of this repository. The file list must be complete:
# GitHub's count of changed files must equal the entries listed and stay
# below the 3000 files the API lists. The merge is a squash with the PR
# title as subject, pinned to the checked head commit.
set -euo pipefail

usage="usage: scripts/merge-pr.sh <pr-number> [--dry-run] [--accept-baseline-drop <sha>] [--reviewed-ci-change <sha>]"
pr=
dry_run=false
accept_drop=
reviewed_ci=
while (($# > 0)); do
	case $1 in
	--dry-run) dry_run=true ;;
	--accept-baseline-drop | --reviewed-ci-change)
		[[ ${2:-} =~ ^[0-9a-f]{40}$ ]] || {
			echo "merge-pr: $1 takes the full head commit SHA" >&2
			exit 2
		}
		if [[ $1 == --accept-baseline-drop ]]; then accept_drop=$2; else reviewed_ci=$2; fi
		shift
		;;
	*)
		[[ -z $pr && $1 =~ ^[1-9][0-9]*$ ]] || {
			echo "$usage" >&2
			exit 2
		}
		pr=$1
		;;
	esac
	shift
done
[[ -n $pr ]] || {
	echo "$usage" >&2
	exit 2
}

fail() {
	echo "merge-pr: #$pr not merged: $*" >&2
	exit 1
}

repo=$(gh repo view --json nameWithOwner --jq .nameWithOwner)
field() { jq -r "$1" <<<"$info"; }
# GitHub computes mergeability lazily and reports UNKNOWN for a while after a push.
for attempt in 1 2 3 4 5 6; do
	info=$(gh pr view "$pr" --repo "$repo" --json state,isDraft,mergeable,headRefOid,headRefName,headRepository,headRepositoryOwner,baseRefName,title,isCrossRepository,createdAt 2>/dev/null)
	[[ $(field .mergeable) != UNKNOWN ]] && break
	[[ $attempt -lt 6 ]] && sleep 5
done

[[ $(field .state) == OPEN ]] || fail "state is $(field .state)"
[[ $(field .isDraft) == false ]] || fail "it is a draft"
[[ $(field .mergeable) == MERGEABLE ]] || fail "GitHub reports mergeable=$(field .mergeable); merge master into the branch or retry"

sha=$(field .headRefOid)
branch=$(field .headRefName)
base=$(field .baseRefName)
title=$(field .title)
head_owner=$(field '.headRepositoryOwner.login // empty')
head_repo_name=$(field '.headRepository.name // empty')
[[ -n $head_owner && -n $head_repo_name ]] || fail "could not read the repository of the head branch $branch"
head_repo=$head_owner/$head_repo_name
opened=$(field .createdAt)
[[ $opened =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]] || fail "could not read when #$pr was opened"

# The other pull requests from the head branch. A check run names every
# open pull request whose head is its branch, so another open one could
# claim this one's runs, or lend it its own. A closed one that left the
# branch on this commit had runs on it, which now name this pull request;
# runs started before this pull request was opened do not count below, but
# the closed one may have been open next to this one, against another base.
# A closed one on an older commit of the branch had no runs on this one, so
# a branch can serve again, as a bot's update branch does. The endpoint
# returns every pull request of the repository when it cannot read the
# filter, so this one must be among those it lists.
head_filter=$(jq -rn --arg v "$head_owner:$branch" '$v | @uri')
branch_prs=$(gh api --paginate "repos/$repo/pulls?head=$head_filter&state=all&per_page=100" \
	--jq '.[] | [.number, .state, .head.sha] | @tsv') ||
	fail "could not list the pull requests from $head_owner:$branch"
awk -F '\t' -v pr="$pr" '$1 == pr { found = 1 } END { exit !found }' <<<"$branch_prs" ||
	fail "could not find #$pr among the pull requests from $head_owner:$branch"
branch_prs=$(awk -F '\t' -v pr="$pr" -v sha="$sha" \
	'$1 != "" && $1 != pr && ($2 != "closed" || $3 == sha) { printf "%s#%s (%s)", sep, $1, $2; sep = ", " }' <<<"$branch_prs")
[[ -z $branch_prs ]] ||
	fail "the head branch $branch also serves $branch_prs, open or closed on $sha, and a check run of the branch names every open pull request of it; close the other one or push the change to a new branch and open a new pull request"

# A check run names every open pull request whose head commit or branch is
# its own, not only the one whose event started the run, so the filter in
# require_check cannot tell this pull request's runs from those of another
# one with the same head, against another base for example. Refuse a head
# that another open pull request shares. The endpoint also lists open pull
# requests that merely contain the commit, such as one stacked on this
# branch; those have another head and check runs of their own.
shared=$(gh api --paginate "repos/$repo/commits/$sha/pulls?per_page=100" \
	--jq '.[] | select(.state == "open") | [.number, .head.sha, .head.ref] | @tsv') ||
	fail "could not list the pull requests of $sha"
shared=$(awk -F '\t' -v pr="$pr" -v sha="$sha" -v ref="$branch" \
	'$1 != "" && $1 != pr && ($2 == sha || $3 == ref) { printf "%s#%s", sep, $1; sep = ", " }' <<<"$shared")
[[ -z $shared ]] ||
	fail "another open pull request has the head $sha of #$pr ($shared), and a check run names each of them, so it cannot tell which one started it; close it or push a new commit to $branch"

# The check suites of the ci workflow's pull_request runs on the head,
# matched by the workflow's id and path and by the head branch and its
# repository, and started once this pull request was open. A check run
# counts only from one of them, so another workflow, a run of another
# event, a run for a branch of another name or repository on the same
# commit, or a run that another pull request from the branch started
# before this one existed, cannot stand in for a lane by naming a job
# after it.
workflow_id=$(gh api "repos/$repo/actions/workflows/ci.yml" --jq .id) || fail "could not read the ci workflow of $repo"
[[ $workflow_id =~ ^[0-9]+$ ]] || fail "could not read the id of the ci workflow of $repo"
suites=$(gh api --paginate "repos/$repo/actions/runs?head_sha=$sha&event=pull_request&per_page=100" \
	--jq '.workflow_runs[] | {workflow_id, path, event, head_branch, head_repo: .head_repository.full_name, created_at, check_suite_id}') ||
	fail "could not list the workflow runs on $sha"
# shellcheck disable=SC2016 # the $ names are jq variables
suites=$(jq -s -c --argjson id "$workflow_id" --arg branch "$branch" --arg head_repo "$head_repo" --arg opened "$opened" '[.[]
	| select(.workflow_id == $id and .path == ".github/workflows/ci.yml" and .event == "pull_request")
	| select(.head_branch == $branch and ((.head_repo // "") | ascii_downcase) == ($head_repo | ascii_downcase))
	| select((.created_at | fromdateiso8601) >= ($opened | fromdateiso8601))
	| .check_suite_id]' <<<"$suites") || fail "could not read the workflow runs on $sha"

# require_check NAME HINT requires check runs named NAME from GitHub Actions
# in the ci workflow on the head that name this pull request and base
# branch, at least one, whose latest attempts all concluded success. A skipped,
# cancelled or running job does not count.
require_check() {
	local name=$1 hint=$2 runs
	runs=$(gh api --paginate "repos/$repo/commits/$sha/check-runs?check_name=$name&filter=latest&per_page=100" \
		--jq '.check_runs[]') || fail "could not list the $name check runs on $sha"
	runs=$(jq -s -c --arg sha "$sha" --argjson suites "$suites" --argjson pr "$pr" --arg base "$base" '[.[]
		| select(.app.slug == "github-actions" and .head_sha == $sha)
		| select(.check_suite.id as $id | $suites | index($id) != null)
		| select(any(.pull_requests[]; .number == $pr and .base.ref == $base))
		| .conclusion // "pending"]' <<<"$runs") || fail "could not read the $name check runs on $sha"
	[[ $(jq 'length' <<<"$runs") -gt 0 ]] || fail "no $name check run from the ci workflow on $sha; $hint"
	[[ $(jq 'all(. == "success")' <<<"$runs") == true ]] || fail "$name check runs on $sha are $(jq -c . <<<"$runs"); $hint"
}

require_check ci "see the ci workflow's run on this commit"

# At least one open issue of this repository that the merge closes.
owner=${repo%%/*}
repo_name=${repo#*/}
query=$(
	cat <<'GRAPHQL'
query($owner: String!, $name: String!, $number: Int!) {
	repository(owner: $owner, name: $name) {
		pullRequest(number: $number) {
			closingIssuesReferences(first: 50) { nodes { number state repository { nameWithOwner } } }
		}
	}
}
GRAPHQL
)
closing=$(gh api graphql -f owner="$owner" -f name="$repo_name" -F number="$pr" -f query="$query" --jq "[.data.repository.pullRequest.closingIssuesReferences.nodes[]
		| select(.state == \"OPEN\" and (.repository.nameWithOwner | ascii_downcase) == (\"$repo\" | ascii_downcase))
		| .number]") || fail "could not read the issues #$pr closes"
[[ $(jq 'length' <<<"$closing") -gt 0 ]] || fail "it closes no open issue of $repo; name one with Closes #N in its description"

# The full file list; `gh pr view --json files` stops at 100 files and the
# files API at 3000. A file past the end of the list would escape the rules
# below, so GitHub's own count of changed files must equal the number of
# entries listed and stay below that cap.
entries=$(gh api --paginate "repos/$repo/pulls/$pr/files?per_page=100" --jq '.[] | {filename, status, previous_filename}') ||
	fail "could not list the files of #$pr"
listed=$(jq -s length <<<"$entries") || fail "could not count the files of #$pr"
changed_files=$(gh api "repos/$repo/pulls/$pr" --jq .changed_files) ||
	fail "could not read the number of changed files of #$pr"
[[ $changed_files =~ ^[0-9]+$ ]] || fail "could not read the number of changed files of #$pr"
[[ $changed_files -eq $listed && $changed_files -lt 3000 ]] ||
	fail "#$pr changes $changed_files files by GitHub's count and its file list has $listed; the list stops at 3000 files, so split the pull request"
# Old names of renamed files are part of the list.
files=$(jq -r '.filename, (.previous_filename // empty)' <<<"$entries") || fail "could not read the files of #$pr"
# Files the head no longer has: removed ones and the old names of renamed
# ones. A copied file keeps its source.
gone=$(jq -r 'if .status == "removed" then .filename elif .status == "renamed" then .previous_filename else empty end' <<<"$entries") ||
	fail "could not read the files of #$pr"

baselines=(quality/mutation-baseline-linux.json quality/mutation-baseline-darwin.json)
for baseline in "${baselines[@]}"; do
	if grep -qixF "$baseline" <<<"$gone"; then
		fail "#$pr deletes or renames $baseline; a mutation baseline is never removed"
	fi
done

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# Read the base branch as git objects fetched from GitHub: they are byte-exact,
# unlike file contents passed through the API client. Only origin is fetched,
# and only when it names the repository gh resolved, so a checkout whose
# remotes point elsewhere (a fork as origin, for example) cannot supply the
# rule or the reference copy. Every failure stops the merge.
origin_url=$(git remote get-url origin 2>/dev/null) || fail "this checkout has no origin remote"
origin_repo=$(sed -E 's#^(https://|ssh://)?([^@/]+@)?github\.com[:/]##; s#/$##; s#\.git$##' <<<"$origin_url" | tr '[:upper:]' '[:lower:]')
[[ $origin_repo == "$(tr '[:upper:]' '[:lower:]' <<<"$repo")" ]] ||
	fail "origin ($origin_url) is not $repo; run from a clone whose origin is $repo"
# The ancestry check of the mutation ratchet and the merge of the head into
# the base below walk the history, which a shallow clone cuts short.
[[ $(git rev-parse --is-shallow-repository) == false ]] ||
	fail "this clone is shallow, so the history that the checks below walk is incomplete; run git fetch --unshallow origin"
heads=$(git ls-remote origin "refs/heads/$base") || fail "could not list $base on origin"
base_commit=$(awk -v ref="refs/heads/$base" '$2 == ref { print $1 }' <<<"$heads")
[[ $base_commit =~ ^[0-9a-f]{40}$ ]] || fail "could not resolve exactly one refs/heads/$base on origin"
git fetch --quiet --no-tags origin "$base_commit" || fail "could not fetch $base ($base_commit)"
# A failing substitution in an assignment stops the script under set -e, after
# fail has printed its message from the subshell.
base_blob() {
	git rev-parse --verify --quiet "$base_commit:$1" || fail "$base ($base_commit) has no $1"
}
guard_blob=$(base_blob scripts/merge-pr.sh)
rule_blob=$(base_blob scripts/ci-changes.sh)

# Run the guard as it is on the base branch, so a pull request cannot relax it.
[[ $guard_blob == "$(git hash-object "$0")" ]] ||
	fail "this merge-pr.sh differs from $base's; run the copy from an up-to-date $base checkout"

# Decide native paths and the macOS mutation run with the base branch's rule
# for the same reason.
git cat-file blob "$rule_blob" >"$tmp/ci-changes.sh"
rule="$base@${base_commit:0:12}:scripts/ci-changes.sh"
echo "merge-pr: deciding native paths and the macOS mutation run with $rule"
native_required=$(bash "$tmp/ci-changes.sh" --files <<<"$files")
[[ $native_required == native=true || $native_required == native=false ]] || fail "could not decide native paths with $rule"
mutation_required=$(bash "$tmp/ci-changes.sh" --mutation-files <<<"$files")
[[ $mutation_required == mutation=true || $mutation_required == mutation=false ]] ||
	fail "could not decide with $rule whether the change needs the macOS mutation run"

# The head commit, fetched as git objects like the base: the ratchet check
# and the baseline comparison below read it.
git fetch --quiet --no-tags origin "$sha" || fail "could not fetch the head commit $sha"
git cat-file -e "$sha^{commit}" || fail "could not read the head commit $sha"

if [[ $native_required == native=true ]]; then
	for lane in native-check native-ui native-min-os; do
		require_check "$lane" "this change touches native paths; see the ci workflow's $lane job"
	done
fi

ratchet_change=false
if grep -qiE '^(scripts/mutation(-shim)?\.sh|tools/go\.(mod|sum))$' <<<"$files"; then
	ratchet_change=true
fi

# The mutation jobs run the head's ratchet under the head's ci workflow,
# with the toolchain of the head's mise files, and the head's
# scripts/ci-changes.sh decides what they sweep, so the head of any pull
# request that needs them, a ratchet change included, must contain the base
# branch's latest change to any of these. Otherwise the runs measured with
# a ratchet, a rule, a toolchain or jobs that the merge replaces, and a
# ratchet change could land baselines that the merged ratchet never
# recorded.
if [[ $mutation_required == mutation=true || $ratchet_change == true ]]; then
	last=$(git rev-list -1 "$base_commit" -- scripts/mutation.sh scripts/mutation-shim.sh tools/go.mod tools/go.sum \
		scripts/ci-changes.sh mise.toml mise.lock .github/workflows/ci.yml) ||
		fail "could not read the history of the mutation ratchet on $base"
	if [[ -n $last ]]; then
		contains=0
		git merge-base --is-ancestor "$last" "$sha" || contains=$?
		case $contains in
		0) ;;
		1) fail "the head ($sha) lacks $last, $base's latest change to the mutation ratchet, scripts/ci-changes.sh, the mise files or the ci workflow, so its mutation runs used an older ratchet, rule, toolchain or jobs; merge $base into the branch" ;;
		*) fail "could not tell whether the head ($sha) contains $last" ;;
		esac
	fi
fi

if [[ $mutation_required == mutation=true ]]; then
	if grep -qiE '^(scripts/mutation(-shim)?\.sh|tools/go\.(mod|sum)|\.gremlins(\.[a-z]+)?)$' <<<"$files"; then
		fail "#$pr changes the mutation ratchet (scripts/mutation.sh, scripts/mutation-shim.sh, tools/go.mod or go.sum, or a root .gremlins file) together with files that need the macOS mutation run, which would then use the pull request's own ratchet; split the pull request and merge the ratchet change first"
	fi
	# The jobs ran the head's copy of the ratchet, which must be the base
	# branch's current one. A branch that forked before a ratchet change
	# merged changes none of these files and still holds the old copies.
	for ratchet in scripts/mutation.sh scripts/mutation-shim.sh tools/go.mod tools/go.sum; do
		want=$(base_blob "$ratchet")
		have=$(git rev-parse --verify --quiet "$sha:$ratchet") || have=none
		[[ $have == "$want" ]] ||
			fail "the head's $ratchet differs from $base's ($base_commit), so its mutation runs used another ratchet; merge $base into the branch"
	done
	require_check mutation-darwin "commit the darwin baseline from the job's mutation-baseline-darwin artifact if it asks for one"
	require_check mutation-linux "commit the Linux baseline from the job's mutation-baseline-linux artifact if it asks for one"
fi

if [[ $ratchet_change == true ]]; then
	require_check mutation-darwin "the ratchet changed, so the job sweeps every package; commit the darwin baseline from its mutation-baseline-darwin artifact"
	require_check mutation-linux "the ratchet changed, so the job sweeps every package; commit the Linux baseline from its mutation-baseline-linux artifact"
fi

# Every baseline entry the merge would lower or remove, whatever changed it.
# The head commit is merged into the base's tip without touching the
# working tree: the tree the squash merge lands. A branch that is behind
# the base then shows no drop for numbers the base raised since.
merged_tree=$(git merge-tree --write-tree --no-messages "$base_commit" "$sha") ||
	fail "the head ($sha) does not merge cleanly into $base ($base_commit)"
[[ $merged_tree =~ ^[0-9a-f]{40}$ ]] || fail "could not read the tree of the merge of $sha into $base"

# check_baseline FILE NAME fails unless FILE holds what scripts/mutation.sh
# reads with json.load: one JSON document, an object whose every entry is an
# object of numbers, with no repeated key, and every number a percentage
# from 0 to 100. json.load reads 1e400 as infinity without calling
# parse_constant, and such a number would pass the drop check as a raise.
check_baseline() {
	python3 -I - "$1" <<'PY' || fail "$2 is not one JSON object of package entries that hold percentages from 0 to 100"
import json, math, sys


def pairs(items):
    keys = [k for k, _ in items]
    if len(keys) != len(set(keys)):
        raise ValueError("a repeated key")
    return dict(items)


def constant(name):
    raise ValueError(f"{name} is not a number")


try:
    with open(sys.argv[1], encoding="utf-8") as f:
        data = json.load(f, object_pairs_hook=pairs, parse_constant=constant)
except (ValueError, OverflowError, RecursionError) as error:
    print(f"merge-pr: {error}", file=sys.stderr)
    sys.exit(1)
number = lambda v: isinstance(v, (int, float)) and not isinstance(v, bool) and math.isfinite(v) and 0 <= v <= 100
try:
    ok = isinstance(data, dict) and all(isinstance(e, dict) and all(map(number, e.values())) for e in data.values())
except OverflowError:
    # math.isfinite cannot convert an integer such as 10**400 to a float.
    ok = False
sys.exit(0 if ok else 1)
PY
}

# shellcheck disable=SC2016 # the $ names are jq variables
drops_filter='if ($b | length) != 1 or ($h | length) != 1 then error("a baseline is not one JSON document") else . end
	| $b[0] as $base | $h[0] as $head
	| $base | keys[] as $pkg
	| $base[$pkg] as $old | $head[$pkg] as $new
	| if $new == null then "\($path): \($pkg) removed"
	else ($old | keys[]) as $k
		| select(($new | has($k) | not) or $new[$k] < $old[$k])
		| "\($path): \($pkg) \($k) \($old[$k] | tojson) -> \(if $new | has($k) then $new[$k] | tojson else "missing" end)"
	end'
: >"$tmp/drops"
for baseline in "${baselines[@]}"; do
	git cat-file blob "$(base_blob "$baseline")" >"$tmp/base.json"
	merged_baseline=$(git rev-parse --verify --quiet "$merged_tree:$baseline") || fail "the merge would leave no $baseline"
	git cat-file blob "$merged_baseline" >"$tmp/head.json"
	check_baseline "$tmp/base.json" "$base's $baseline"
	check_baseline "$tmp/head.json" "the merged $baseline"
	jq -r -n --arg path "$baseline" --slurpfile b "$tmp/base.json" --slurpfile h "$tmp/head.json" "$drops_filter" >>"$tmp/drops" ||
		fail "could not compare $baseline with $base's"
done
if [[ -s $tmp/drops ]]; then
	echo "merge-pr: #$pr lowers or removes these mutation baseline entries against $base:" >&2
	sed 's/^/  /' "$tmp/drops" >&2
	[[ $accept_drop == "$sha" ]] ||
		fail "it lowers the mutation baselines; once a review accepts the drops, run again with --accept-baseline-drop $sha"
	echo "merge-pr: the baseline drops are accepted for $sha"
fi

# A change to CI, or to what CI runs with, is proven by nothing CI reports,
# since the ci workflow runs the pull request's own copy: an independent
# review must cover it. Every ratchet path is a CI path too. mise reads its
# configuration from every directory above the one it runs in, so a mise
# file counts at any depth; so does a path that merely starts like one.
# make prefers a GNUmakefile or makefile to the Makefile and includes .mk
# files, so one at the root could make every CI target exit 0;
# golangci-lint, shellcheck, typos, SwiftLint, swift-format and the tools
# that honor .editorconfig or .ignore read a configuration from the
# directories above the file they check, so a .shellcheckrc with
# disable=all silences make shell, and golangci-lint takes a .json or
# .toml configuration ahead of the .yml one. All of these count at any
# depth. A go.mod below the root makes its directory a module of its own,
# which go test ./... and the mutation sweep then skip. The match ignores
# case.
ci_paths='^(\.github/|scripts/|tools/|go\.work(\.sum)?$|\.xcode-version$|\.config/|\.gitleaks\.toml$|\.gitleaksignore$|zizmor\.ya?ml$|\.gremlins|apps/macos/project\.yml$)|(^|/)\.?mise|(^|/)\.tool-versions$|(^|/)(gnu)?makefile$|\.mk$|(^|/)\.golangci\.(ya?ml|toml|json)$|(^|/)\.?shellcheckrc$|(^|/)[._]?typos\.toml$|(^|/)\.swiftlint\.ya?ml$|(^|/)\.swift-format$|(^|/)\.editorconfig$|(^|/)\.ignore$|\.xcconfig$|.+/go\.mod$'
grep -iE "$ci_paths" <<<"$files" >"$tmp/ci-files" || true
if [[ -s $tmp/ci-files ]]; then
	echo "merge-pr: #$pr changes CI or what it runs with:" >&2
	sed 's/^/  /' "$tmp/ci-files" >&2
	[[ $reviewed_ci == "$sha" ]] ||
		fail "it changes CI; once an independent review has covered the CI change, run again with --reviewed-ci-change $sha"
	echo "merge-pr: the CI change is reviewed for $sha"
fi

if [[ $dry_run == true ]]; then
	echo "merge-pr: #$pr ($sha) passes every check ($native_required, $mutation_required by $rule; closes #$(jq -r 'join(", #")' <<<"$closing")); --dry-run, not merging"
	exit 0
fi

gh pr merge "$pr" --repo "$repo" --squash --match-head-commit "$sha" --subject "$title (#$pr)"
if [[ $(field .isCrossRepository) == false ]]; then
	gh api -X DELETE "repos/$repo/git/refs/heads/$branch" --silent || echo "merge-pr: could not delete branch $branch" >&2
fi
echo "merge-pr: merged #$pr at $sha"
