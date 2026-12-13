#!/bin/sh
# Fails unless a commit is on origin/main. A release is cut only from such a
# commit: a tag can be pushed on any commit at all, merged or not.
#
#   scripts/release/on-main.sh <commit> [repository]
#
# The checkout needs main's whole history (fetch-depth: 0). In a shallow one a
# commit that is on main can't be shown to be, and is refused.
set -eu
[ $# -ge 1 ] && [ $# -le 2 ] || { echo "usage: on-main.sh <commit> [repository]" >&2; exit 2; }
repo=${2:-.}

commit=$(git -C "$repo" rev-parse --verify --quiet "$1^{commit}") || {
	echo "::error::$1 is not a commit in $repo" >&2
	exit 1
}
# The full ref name, which no tag or local branch of the same name can stand in for.
git -C "$repo" rev-parse --verify --quiet refs/remotes/origin/main >/dev/null || {
	echo "::error::$repo has no origin/main to check against" >&2
	exit 1
}
git -C "$repo" merge-base --is-ancestor "$commit" refs/remotes/origin/main || {
	echo "::error::$commit is not on origin/main, so it can't be released" >&2
	exit 1
}
echo "ok   $commit is on origin/main"
