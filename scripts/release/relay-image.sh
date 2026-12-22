#!/bin/sh
# Checks the omni-relay image a release publishes, and pushes it. The image is the OCI
# archive `make relay-image-archive` wrote, so what was checked is what is pushed.
# Check prints the image's digest, which push holds the registry to.
#
#   scripts/release/relay-image.sh check <archive> <version>    (version without the v)
#   scripts/release/relay-image.sh push <archive> <image:tag>
#
# It needs skopeo and jq, and check needs Docker. Push uses the caller's skopeo login.
set -eu
usage() { echo "usage: relay-image.sh check <archive> <version> | push <archive> <image:tag>" >&2; exit 2; }
fail() { echo "relay-image: $*" >&2; exit 1; }
[ $# = 3 ] || usage
archive=$2
[ -f "$archive" ] || fail "no $archive"
tmp=$(mktemp -d "${TMPDIR:-/tmp}/relay-image.XXXXXX")
trap 'rm -rf "$tmp"' EXIT

sha() {
	if command -v sha256sum >/dev/null 2>&1; then sha256sum; else shasum -a 256; fi |
		awk '{ print "sha256:" $1 }'
}
# An image's digest is the hash of its index, byte for byte.
digest() {
	skopeo inspect --raw "$1" >"$tmp/index" || fail "can't read $1"
	sha <"$tmp/index"
}

case "$1" in
check)
	version=$3
	platforms=$(skopeo inspect --raw "oci-archive:$archive" |
		jq -r '[.manifests[]? | .platform.os + "/" + .platform.architecture] | sort | join(" ")')
	[ "$platforms" = "linux/amd64 linux/arm64" ] ||
		fail "the image is for '$platforms', not linux/amd64 and linux/arm64"
	# This machine's platform is the one that can be run without emulation.
	image=omni-relay:release-check
	skopeo copy --quiet "oci-archive:$archive" "docker-daemon:$image"
	got=$(docker run --rm --network none --read-only "$image" -version 2>&1) ||
		fail "omni-relay -version failed in the image: $got"
	case "$got" in
		"omni-relay $version ("*) ;;
		*) fail "the image's omni-relay doesn't report $version: $got" ;;
	esac
	# It has to start on the image's own data directory, as its own user, which -version
	# doesn't show: the relay refuses a directory with the wrong owner or mode. Loopback
	# needs no certificate, and nothing outside the container can reach it.
	name=omni-relay-check-$$
	trap 'docker rm -f -v "$name" >/dev/null 2>&1 || true; rm -rf "$tmp"' EXIT
	docker run -d --name "$name" --network none "$image" \
		-listen 127.0.0.1:8443 -insecure-ws -origin ws://127.0.0.1:8443 >/dev/null
	tries=0
	until docker logs "$name" 2>&1 | grep -q 'relay listening'; do
		tries=$((tries + 1))
		[ "$tries" -lt 15 ] || fail "the relay didn't start in the image: $(docker logs "$name" 2>&1)"
		sleep 1
	done
	docker rm -f -v "$name" >/dev/null
	docker image rm "$image" >/dev/null
	echo "relay-image: $platforms, and omni-relay starts and reports $version" >&2
	digest "oci-archive:$archive"
	;;
push)
	ours=$(digest "oci-archive:$archive")
	# A version that is out is never replaced by other bytes. Pushing the same ones
	# again, as a rerun does, changes nothing. Only the registry saying there is no such
	# tag counts as none: any other error could hide one.
	if skopeo inspect --raw "docker://$3" >"$tmp/there" 2>"$tmp/err"; then
		[ "$(sha <"$tmp/there")" = "$ours" ] || fail "$3 is already a different image"
	else
		grep -qiE 'manifest unknown|name unknown' "$tmp/err" ||
			fail "can't tell whether $3 is already there: $(cat "$tmp/err")"
	fi
	skopeo copy --quiet --all --digestfile "$tmp/pushed" "oci-archive:$archive" "docker://$3"
	[ "$(cat "$tmp/pushed")" = "$ours" ] || fail "pushed $(cat "$tmp/pushed"), not the $ours that was checked"
	echo "relay-image: pushed $3@$ours"
	;;
*) usage ;;
esac
