#!/bin/sh
# Installs a release from a directory of its files, as a user would with install.sh,
# on this machine's platform: omni installs and sets up, its daemon starts, and it
# installs this platform's bundles from their archives and refuses a changed one.
# The relay archive's checksum and version are checked without starting a server.
# Everything it makes is in a temporary directory, with a HOME of its own, and the
# daemon it starts is stopped.
#
#   scripts/release/smoke.sh <dir> <version>     (version without the v)
set -eu
[ $# = 2 ] || { echo "usage: smoke.sh <dir> <version>" >&2; exit 2; }
dir=$(cd "$1" && pwd)
version=$2
root=$(cd "$(dirname "$0")/../.." && pwd)

os=$(uname -s | tr '[:upper:]' '[:lower:]')
arch=$(uname -m)
case "$arch" in
	x86_64 | amd64) arch=amd64 ;;
	arm64 | aarch64) arch=arm64 ;;
esac

# Kept short: the daemon's socket is under it, and a socket's path has a low limit.
work=$(mktemp -d "${TMPDIR:-/tmp}/os.XXXXXX")
omni=$work/bin/omni
cleanup() {
	[ ! -x "$omni" ] || "$omni" daemon stop --force >/dev/null 2>&1 || true
	rm -rf "$work"
}
trap cleanup EXIT
fail() { echo "smoke: $*" >&2; exit 1; }

# Nothing of the caller's omni settings or token goes in.
for v in $(env | sed -n 's/^\(OMNI_[A-Za-z0-9_]*\)=.*/\1/p'); do unset "$v"; done
unset GITHUB_TOKEN GH_TOKEN XDG_CONFIG_HOME XDG_RUNTIME_DIR SUDO_USER
mkdir "$work/home"
export HOME="$work/home" OMNI_HOME="$work/o"

relay=omni-relay_${version}_${os}_${arch}.tar.gz
awk -v f="$relay" '$2 == f || $2 == "*" f' "$dir/checksums.txt" >"$work/relay-checksum"
[ -s "$work/relay-checksum" ] || fail "checksums.txt has no entry for $relay"
if command -v sha256sum >/dev/null 2>&1; then
	(cd "$dir" && sha256sum -c "$work/relay-checksum") || fail "$relay checksum mismatch"
else
	(cd "$dir" && shasum -a 256 -c "$work/relay-checksum") || fail "$relay checksum mismatch"
fi
mkdir "$work/relay"
tar -xzf "$dir/$relay" -C "$work/relay"
relay_version=$("$work/relay/omni-relay" -version 2>&1) || fail "omni-relay -version failed"
case "$relay_version" in
	"omni-relay $version ("*) ;;
	*) fail "omni-relay -version doesn't report $version: $relay_version" ;;
esac

OMNI_DOWNLOAD_BASE="file://$dir" sh "$root/install.sh" --version "v$version" --dir "$work/bin" >"$work/install.log" 2>&1 ||
	{ cat "$work/install.log" >&2; fail "install.sh failed"; }
cat "$work/install.log"
grep -q 'checksum ok' "$work/install.log" || fail "install.sh didn't check the download"
grep -q 'the omni daemon is running' "$work/install.log" || fail "install.sh didn't say a daemon is running"
case "$("$omni" --version)" in
	*"$version"*) ;;
	*) fail "--version doesn't report $version" ;;
esac
# The tree `omni init` makes (internal/config/init.go).
[ -f "$OMNI_HOME/omni.conf" ] || fail "omni init made no omni.conf"
[ -d "$OMNI_HOME/sessions" ] || fail "omni init made no sessions/"

p=$os-$arch
"$omni" setup documents --archive "$dir/node-runtime-$p.tar.gz" --archive "$dir/document-engine-$p.tar.gz"
"$omni" setup browser --archive "$dir/browser-driver-$p.tar.gz"
"$omni" setup status | tee "$work/status"
[ "$(grep -c ' is installed' "$work/status")" = 2 ] || fail "the bundles aren't both installed"

cp "$dir/document-engine-$p.tar.gz" "$work/tampered.tar.gz"
printf 'x' | dd of="$work/tampered.tar.gz" bs=1 seek=4096 conv=notrunc 2>/dev/null
if OMNI_HOME="$work/t" "$omni" setup documents --archive "$work/tampered.tar.gz" 2>"$work/err"; then
	fail "a changed archive was installed"
fi
grep -q "isn't the one this build of omni pins" "$work/err" || { cat "$work/err" >&2; fail "the changed archive was refused for another reason"; }
OMNI_HOME="$work/t" "$omni" daemon stop --force >/dev/null 2>&1 || true

echo "smoke: omni $version installs and runs, and omni-relay reports $version on $p"
