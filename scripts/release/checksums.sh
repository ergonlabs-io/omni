#!/bin/sh
# Writes <dir>/checksums.txt over every archive in <dir>, the file install.sh checks
# its download against.
set -eu
[ $# = 1 ] || { echo "usage: checksums.sh <dir>" >&2; exit 2; }
cd "$1"
if command -v sha256sum >/dev/null 2>&1; then
	sha256sum -- *.tar.gz >checksums.txt
else
	shasum -a 256 -- *.tar.gz >checksums.txt
fi
