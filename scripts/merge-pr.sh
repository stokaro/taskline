#!/usr/bin/env bash
# Merge a pull request only when every required signal is green on its head
# commit. A repository ruleset on master requires only the `ci` check; this
# script also requires the native statuses below, adds what the ruleset
# cannot express and pins the merge to the checked commit
# (docs/quality-and-testing.md §10).
#
# Usage: scripts/merge-pr.sh <pr-number> [--dry-run]
#
# Required on the head commit:
#   - every latest check run named `ci` from GitHub Actions concluded success,
#     and there is at least one;
#   - the newest `native-check` status is success. When the change touches
#     native paths, as decided by master's copy of scripts/ci-changes.sh over
#     the full file list (old names of renamed files included), that status
#     must come from a native run: not from the Actions bot and not "not
#     required". The pull request's own copy of the rule is not trusted;
#   - the newest `native-ui` status is success from a native run when the
#     change touches apps/macos/ (the owner runs `make native-ui` on request);
#   - the newest `mutation-darwin` status is success from a native run when
#     the file list holds a file under cmd/ or internal/, or go.mod or
#     go.sum, as decided by the same master copy of scripts/ci-changes.sh.
#     The weekly CI ratchet runs on Linux only, so `scripts/mutation.sh
#     --changed --update --publish` publishes this status from macOS, before
#     the baseline it writes is committed. The status may therefore sit on
#     an earlier commit of the pull request when every change from that
#     commit to the head is in quality/mutation-baseline-darwin.json or
#     -linux.json: the code is the same, so that run is evidence for the
#     head. The status names the blob of the darwin baseline after the run,
#     and the head must hold it. Such a pull request must not change the
#     ratchet itself (scripts/mutation.sh, scripts/mutation-shim.sh,
#     tools/go.mod, tools/go.sum or a gremlins configuration file .gremlins
#     or .gremlins.<ext> at the root), since the status would then come from
#     its own copy of the ratchet. The commit that holds the status must also
#     hold the base branch's current scripts/mutation.sh,
#     scripts/mutation-shim.sh, tools/go.mod and tools/go.sum, so a status
#     from a branch that forked before a ratchet change, or one published
#     before such a change merged, does not count.
# The newest status of a context is the one the combined status names. The
# file list must be complete: GitHub's count of changed files must equal the
# entries listed and stay below the 3000 files the API lists. The pull
# request must be open, not a draft, and mergeable. The merge is a squash
# with the PR title as subject, pinned to the checked head commit.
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

# Every check run named ci from GitHub Actions, latest attempt of each.
ci=$(gh api "repos/$repo/commits/$sha/check-runs?check_name=ci&per_page=100" \
	--jq '[.check_runs[] | select(.app.slug == "github-actions") | .conclusion // "pending"]')
[[ $(jq 'length' <<<"$ci") -gt 0 ]] || fail "no ci check run from GitHub Actions on $sha"
[[ $(jq 'all(. == "success")' <<<"$ci") == true ]] || fail "ci check runs on $sha are $(jq -c . <<<"$ci")"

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

# newest_status CONTEXT [COMMIT] prints the newest status of CONTEXT on
# COMMIT, the head by default, as state, creator and description separated
# by the unit separator, which unlike a tab is not IFS whitespace, so an
# empty field survives `read`. It prints nothing when there is none. The
# combined status names the newest status of each context but not who set
# it, so the creator comes from the full list of statuses, by the id. It
# runs in a command substitution, where errexit is off, so every failure
# returns explicitly.
newest_status() {
	local commit=${2:-$sha} newest id creator
	newest=$(gh api --paginate "repos/$repo/commits/$commit/status?per_page=100" --jq '.statuses[]') || return 1
	newest=$(jq -c -s --arg ctx "$1" '[.[] | select(.context == $ctx)] | first // empty' <<<"$newest") || return 1
	if [[ -z $newest ]]; then
		return 0
	fi
	id=$(jq -r .id <<<"$newest") || return 1
	[[ $id =~ ^[0-9]+$ ]] || return 1
	creator=$(gh api --paginate "repos/$repo/commits/$commit/statuses?per_page=100" \
		--jq ".[] | select(.id == $id) | .creator.login // \"\"") || return 1
	jq -r --arg creator "${creator%%$'\n'*}" '"\(.state)\u001f\($creator)\u001f\(.description // "")"' <<<"$newest"
}

# require_native_run CONTEXT HINT [COMMIT] requires the newest CONTEXT status
# on COMMIT, the head by default, to be success from a native run, and keeps
# its description in checked_description.
require_native_run() {
	local context=$1 hint=$2 commit=${3:-$sha} state creator description
	IFS=$'\x1f' read -r state creator description <<<"$(newest_status "$context" "$commit")" || true
	[[ ${state:-missing} == success ]] || fail "status $context on $commit is ${state:-missing}; $hint"
	[[ -n $creator && $creator != github-actions* && $description != "not required"* ]] ||
		fail "status $context on $commit is \"${description}\" from $creator, but this change needs a native run; $hint"
	checked_description=$description
}

# mutation_commit prints the commit whose mutation-darwin status stands for
# the head. It walks the pull request's commits from the head to the oldest
# and prints the first one that has a mutation-darwin status, but stops at
# the first commit that the head does not descend from or whose diff to the
# head (the compare API, old names included) names a file other than the two
# mutation baselines. It prints nothing when no commit qualifies. It runs in
# a command substitution, where errexit is off, so every failure is explicit.
mutation_commit() {
	local commits commit compare others status
	commits=$(gh api --paginate "repos/$repo/pulls/$pr/commits?per_page=100" --jq '.[].sha') ||
		fail "could not list the commits of #$pr"
	# The head, then the commits before it, newest first.
	commits=$(awk -v head="$sha" '$0 == head { found = 1; exit } { c[++n] = $0 }
		END { print head; if (found) for (i = n; i > 0; i--) print c[i] }' <<<"$commits") ||
		fail "could not order the commits of #$pr"
	while read -r commit; do
		if [[ $commit != "$sha" ]]; then
			compare=$(gh api "repos/$repo/compare/$commit...$sha" \
				--jq '"\(.status) \(.behind_by)", (.files[] | .filename, (.previous_filename // empty))') ||
				fail "could not compare $commit with $sha"
			if [[ ${compare%%$'\n'*} != "ahead 0" ]]; then
				return 0
			fi
			others=$(awk 'NR > 1 && $0 != "quality/mutation-baseline-darwin.json" && $0 != "quality/mutation-baseline-linux.json"' <<<"$compare") ||
				fail "could not read the comparison of $commit with $sha"
			if [[ -n $others ]]; then
				return 0
			fi
		fi
		status=$(newest_status mutation-darwin "$commit") || fail "could not read the statuses of $commit"
		if [[ -n $status ]]; then
			echo "$commit"
			return 0
		fi
	done <<<"$commits"
}

if [[ $native_required == native=true ]]; then
	require_native_run native-check "run make native-check"
else
	IFS=$'\x1f' read -r state _ _ <<<"$(newest_status native-check)" || true
	[[ ${state:-missing} == success ]] || fail "status native-check on $sha is ${state:-missing}"
fi

if grep -qi '^apps/macos/' <<<"$files"; then
	require_native_run native-ui "this change touches apps/macos; ask the owner to run make native-ui"
fi

if [[ $mutation_required == mutation=true ]]; then
	if grep -qiE '^(scripts/mutation(-shim)?\.sh|tools/go\.(mod|sum)|\.gremlins(\.[a-z]+)?)$' <<<"$files"; then
		fail "#$pr changes the mutation ratchet (scripts/mutation.sh or mutation-shim.sh, tools/go.mod or go.sum, or a root .gremlins file) together with files that need the macOS mutation run, whose status would then come from the pull request's own ratchet; split the pull request and merge the ratchet change first"
	fi
	hint="run scripts/mutation.sh --changed --update --publish on macOS, then commit the baseline it writes"
	evidence=$(mutation_commit)
	[[ -n $evidence ]] ||
		fail "status mutation-darwin is missing on $sha and on every earlier commit after which only the mutation baselines change; $hint"
	if [[ $evidence != "$sha" ]]; then
		echo "merge-pr: taking mutation-darwin from $evidence; the commits after it change only the mutation baselines"
	fi
	require_native_run mutation-darwin "$hint" "$evidence"
	# The run used the ratchet of the commit it ran on, which must be the
	# base branch's current one: a branch that forked before a ratchet
	# change still holds the old copy, as the merge base does.
	for ratchet in scripts/mutation.sh scripts/mutation-shim.sh tools/go.mod tools/go.sum; do
		want=$(base_blob "$ratchet")
		have=$(gh api "repos/$repo/contents/$ratchet?ref=$evidence" --jq .sha) ||
			fail "could not read $ratchet at $evidence"
		[[ $have == "$want" ]] ||
			fail "status mutation-darwin on $evidence comes from another ratchet than $base's: its $ratchet differs from $base ($base_commit); update the branch from $base, then $hint"
	done
	# The status names the blob of the darwin baseline the run compared
	# against or wrote. The head must hold that blob, so a baseline edited
	# after the run cannot pass as the one the run checked.
	blob_re='(^|[^[:alnum:]])baseline ([0-9a-f]{12})([^0-9a-f]|$)'
	[[ $checked_description =~ $blob_re ]] ||
		fail "status mutation-darwin on $evidence (\"$checked_description\") names no darwin baseline; $hint"
	run_blob=${BASH_REMATCH[2]}
	head_blob=$(gh api "repos/$repo/contents/quality/mutation-baseline-darwin.json?ref=$sha" --jq .sha) ||
		fail "could not read quality/mutation-baseline-darwin.json at $sha"
	[[ $head_blob =~ ^[0-9a-f]{40}$ && ${head_blob:0:12} == "$run_blob" ]] ||
		fail "the darwin baseline at head is not the one the mutation run wrote (${head_blob:0:12} at $sha, $run_blob in the status on $evidence); $hint"
fi

if [[ $dry_run == true ]]; then
	echo "merge-pr: #$pr ($sha) passes every check ($native_required, $mutation_required by $rule); --dry-run, not merging"
	exit 0
fi

gh pr merge "$pr" --repo "$repo" --squash --match-head-commit "$sha" --subject "$title (#$pr)"
if [[ $(field .isCrossRepository) == false ]]; then
	gh api -X DELETE "repos/$repo/git/refs/heads/$branch" --silent || echo "merge-pr: could not delete branch $branch" >&2
fi
echo "merge-pr: merged #$pr at $sha"
