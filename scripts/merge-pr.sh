#!/usr/bin/env bash
# Merge a pull request only when every required signal is green on its head
# commit. A repository ruleset on master requires only the `ci` check; this
# script also requires the native jobs by name, adds what the ruleset
# cannot express and pins the merge to the checked commit
# (docs/quality-and-testing.md §10).
#
# Usage: scripts/merge-pr.sh <pr-number> [--dry-run]
#
# Required on the head commit, each as check runs from GitHub Actions in
# the ci workflow (.github/workflows/ci.yml) whose latest attempts all
# concluded success, at least one per name:
#   - `ci`, always;
#   - `native-check`, `native-ui` and `native-min-os` when the change touches
#     native paths, as decided by master's copy of scripts/ci-changes.sh
#     over the full file list (old names of renamed files included). The
#     pull request's own copy of the rule is not trusted;
#   - `mutation-darwin` when the file list holds a file under cmd/ or
#     internal/, or go.mod or go.sum, as decided by the same master copy of
#     scripts/ci-changes.sh. That job fails until the darwin baseline its
#     run wrote is committed, so its success on the head means the head
#     holds that baseline. Such a pull request must not change the ratchet
#     itself (scripts/mutation.sh, scripts/mutation-shim.sh, tools/go.mod,
#     tools/go.sum or a gremlins configuration file .gremlins or
#     .gremlins.<ext> at the root),
#     since the run would then use its own copy of the ratchet, and its head
#     must hold the base branch's scripts/mutation.sh,
#     scripts/mutation-shim.sh, tools/go.mod and tools/go.sum, since the job
#     runs the head's copies: a branch that forked before a ratchet change
#     would otherwise pass under the old ratchet;
#   - `mutation-darwin`, and changes to both quality/mutation-baseline-linux.json
#     and quality/mutation-baseline-darwin.json, when the pull request
#     changes the ratchet: scripts/mutation.sh, scripts/mutation-shim.sh,
#     tools/go.mod or tools/go.sum.
#     The job then sweeps every package and records the whole darwin
#     baseline again, so the head's darwin baseline is the one that sweep
#     wrote, and the Linux one is recorded on Linux. The guard decides this
#     with the pattern below, the ratchet paths of scripts/ci-changes.sh.
# A job that was skipped, failed, cancelled or is still running counts as
# missing, and so does a run on another commit. The ci workflow runs from
# the pull request's own copy, like every pull_request workflow, so a
# change to it needs review like any other code. The pull request must be
# open, not a draft, mergeable and close at least one open issue of this
# repository. The file list must be complete: GitHub's count of changed
# files must equal the entries listed and stay below the 3000 files the API
# lists. The merge is a squash with the PR title as subject, pinned to the
# checked head commit.
set -euo pipefail

pr=${1:?usage: scripts/merge-pr.sh <pr-number> [--dry-run]}
dry_run=false
[[ ${2:-} == --dry-run ]] && dry_run=true

fail() {
	echo "merge-pr: #$pr not merged: $*" >&2
	exit 1
}

repo=$(gh repo view --json nameWithOwner --jq .nameWithOwner)
field() { jq -r "$1" <<<"$info"; }
# GitHub computes mergeability lazily and reports UNKNOWN for a while after a push.
for attempt in 1 2 3 4 5 6; do
	info=$(gh pr view "$pr" --repo "$repo" --json state,isDraft,mergeable,headRefOid,headRefName,baseRefName,title,isCrossRepository 2>/dev/null)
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

# The check suites of the ci workflow's runs on the head. A check run counts
# only from one of them, so another workflow cannot stand in for a lane by
# naming a job after it.
suites=$(gh api --paginate "repos/$repo/actions/runs?head_sha=$sha&per_page=100" \
	--jq '.workflow_runs[] | select(.path == ".github/workflows/ci.yml" or (.path | startswith(".github/workflows/ci.yml@"))) | .check_suite_id') ||
	fail "could not list the workflow runs on $sha"
suites=$(jq -s -c . <<<"$suites") || fail "could not read the workflow runs on $sha"

# require_check NAME HINT requires check runs named NAME from GitHub Actions
# in the ci workflow on the head, at least one, whose latest attempts all
# concluded success. A skipped, cancelled or running job does not count.
require_check() {
	local name=$1 hint=$2 runs
	runs=$(gh api --paginate "repos/$repo/commits/$sha/check-runs?check_name=$name&filter=latest&per_page=100" \
		--jq '.check_runs[]') || fail "could not list the $name check runs on $sha"
	runs=$(jq -s -c --arg sha "$sha" --argjson suites "$suites" '[.[]
		| select(.app.slug == "github-actions" and .head_sha == $sha)
		| select(.check_suite.id as $id | $suites | index($id) != null)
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
closing=$(gh api graphql -F owner="$owner" -F name="$repo_name" -F number="$pr" -f query="$query" --jq "[.data.repository.pullRequest.closingIssuesReferences.nodes[]
		| select(.state == \"OPEN\" and (.repository.nameWithOwner | ascii_downcase) == (\"$repo\" | ascii_downcase))
		| .number]") || fail "could not read the issues #$pr closes"
[[ $(jq 'length' <<<"$closing") -gt 0 ]] || fail "it closes no open issue of $repo; name one with Closes #N in its description"

# The full file list; `gh pr view --json files` stops at 100 files and the
# files API at 3000. A file past the end of the list would escape the rules
# below, so GitHub's own count of changed files must equal the number of
# entries listed and stay below that cap.
entries=$(gh api --paginate "repos/$repo/pulls/$pr/files?per_page=100" --jq '.[] | [.filename, (.previous_filename // empty)]') ||
	fail "could not list the files of #$pr"
listed=$(jq -s length <<<"$entries") || fail "could not count the files of #$pr"
changed_files=$(gh api "repos/$repo/pulls/$pr" --jq .changed_files) ||
	fail "could not read the number of changed files of #$pr"
[[ $changed_files =~ ^[0-9]+$ ]] || fail "could not read the number of changed files of #$pr"
[[ $changed_files -eq $listed && $changed_files -lt 3000 ]] ||
	fail "#$pr changes $changed_files files by GitHub's count and its file list has $listed; the list stops at 3000 files, so split the pull request"
# Old names of renamed files are part of the list.
files=$(jq -r '.[]' <<<"$entries") || fail "could not read the files of #$pr"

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

if [[ $native_required == native=true ]]; then
	for lane in native-check native-ui native-min-os; do
		require_check "$lane" "this change touches native paths; see the ci workflow's $lane job"
	done
fi

if [[ $mutation_required == mutation=true ]]; then
	if grep -qiE '^(scripts/mutation(-shim)?\.sh|tools/go\.(mod|sum)|\.gremlins(\.[a-z]+)?)$' <<<"$files"; then
		fail "#$pr changes the mutation ratchet (scripts/mutation.sh, scripts/mutation-shim.sh, tools/go.mod or go.sum, or a root .gremlins file) together with files that need the macOS mutation run, which would then use the pull request's own ratchet; split the pull request and merge the ratchet change first"
	fi
	# The job ran the head's copy of the ratchet, which must be the base
	# branch's current one. A branch that forked before a ratchet change
	# merged changes none of these files and still holds the old copies.
	git fetch --quiet --no-tags origin "$sha" || fail "could not fetch the head commit $sha"
	for ratchet in scripts/mutation.sh scripts/mutation-shim.sh tools/go.mod tools/go.sum; do
		want=$(base_blob "$ratchet")
		have=$(git rev-parse --verify --quiet "$sha:$ratchet") || have=none
		[[ $have == "$want" ]] ||
			fail "the head's $ratchet differs from $base's ($base_commit), so its mutation-darwin run used another ratchet; merge $base into the branch"
	done
	require_check mutation-darwin "commit the darwin baseline from the job's mutation-baseline-darwin artifact if it asks for one"
fi

if grep -qiE '^(scripts/mutation(-shim)?\.sh|tools/go\.(mod|sum))$' <<<"$files"; then
	for baseline in quality/mutation-baseline-linux.json quality/mutation-baseline-darwin.json; do
		grep -qixF "$baseline" <<<"$files" ||
			fail "#$pr changes the mutation ratchet (scripts/mutation.sh, scripts/mutation-shim.sh, tools/go.mod or tools/go.sum) but not $baseline; a ratchet change records both baselines again: the Linux one with scripts/mutation.sh --update on Linux, the darwin one from the mutation-darwin job's artifact"
	done
	require_check mutation-darwin "the ratchet changed, so the job sweeps every package; commit the darwin baseline from its mutation-baseline-darwin artifact"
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
