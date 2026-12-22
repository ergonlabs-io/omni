#!/bin/sh
# Checks a release's files before they go anywhere: four archives each for omni
# and omni-relay, each holding the binary, omni's own licence and third-party notices
# and nothing else, and a checksums.txt that lists exactly the archives there and
# agrees with them. The pinned bundles are `make check-bundles`' to check.
#
#   scripts/release/verify.sh <dir> <version>     (version without the v)
set -eu
[ $# = 2 ] || { echo "usage: verify.sh <dir> <version>" >&2; exit 2; }
dir=$(cd "$1" && pwd)
version=$2
root=$(cd "$(dirname "$0")/../.." && pwd)
bad=0
fail() { echo "verify: $*" >&2; bad=1; }

tmp=$(mktemp -d "${TMPDIR:-/tmp}/omni-verify.XXXXXX")
trap 'rm -rf "$tmp"' EXIT

for bin in omni omni-relay; do
	for p in darwin_amd64 darwin_arm64 linux_amd64 linux_arm64; do
		name=${bin}_${version}_$p.tar.gz
		[ -f "$dir/$name" ] || { fail "no $name, which a release carries"; continue; }
		entries=$(tar -tzf "$dir/$name" | LC_ALL=C sort | tr '\n' ' ')
		[ "$entries" = "LICENSE THIRD_PARTY_NOTICES.md $bin " ] || {
			fail "$name holds '$entries', not $bin, LICENSE and THIRD_PARTY_NOTICES.md"
			continue
		}
		tar -xzOf "$dir/$name" LICENSE | cmp -s - "$root/LICENSE" ||
			fail "$name: its LICENSE isn't this repository's"
		tar -xzOf "$dir/$name" THIRD_PARTY_NOTICES.md >"$tmp/notices"
		grep -q '^## Go modules' "$tmp/notices" ||
			fail "$name: its THIRD_PARTY_NOTICES.md lacks the modules' licences (make notices)"
	done

	for f in "$dir"/"${bin}"_*.tar.gz; do
		[ -e "$f" ] || continue
		case ${f##*/} in
			"${bin}_${version}"_darwin_amd64.tar.gz | "${bin}_${version}"_darwin_arm64.tar.gz) ;;
			"${bin}_${version}"_linux_amd64.tar.gz | "${bin}_${version}"_linux_arm64.tar.gz) ;;
			*) fail "${f##*/} isn't part of $version and would be published with it" ;;
		esac
	done
done

if [ -f "$dir/checksums.txt" ]; then
	(cd "$dir" && ls -- *.tar.gz | LC_ALL=C sort) >"$tmp/there"
	awk '{ sub(/^\*/, "", $2); print $2 }' "$dir/checksums.txt" | LC_ALL=C sort >"$tmp/listed"
	cmp -s "$tmp/there" "$tmp/listed" || fail "checksums.txt doesn't list exactly the archives in $dir"
	if command -v sha256sum >/dev/null 2>&1; then
		(cd "$dir" && sha256sum -c checksums.txt >/dev/null) || fail "a checksum doesn't match"
	else
		(cd "$dir" && shasum -a 256 -c checksums.txt >/dev/null) || fail "a checksum doesn't match"
	fi
else
	fail "no checksums.txt, and install.sh refuses to install without one"
fi

[ "$bad" = 0 ] || exit 1
echo "verify: the four omni and four omni-relay $version archives and checksums.txt are right"
