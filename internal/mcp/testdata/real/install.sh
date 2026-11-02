#!/bin/sh
# Installs the pinned real MCP servers into a new, empty directory. What it downloads
# is untrusted: every file is checked against a lock, nothing's install script runs,
# and nothing here runs a tool from inside that directory.
#   internal/mcp/testdata/real/install.sh <new-dir>
set -eu

here=$(cd "$(dirname "$0")" && pwd)
dir=$1
mkdir "$dir" # fails if it exists, so nothing left there is trusted
dir=$(cd "$dir" && pwd -P)
cd "$here"

/bin/cp package.json package-lock.json "$dir/"
npm ci --prefix "$dir" --ignore-scripts --no-audit --no-fund --loglevel=error

uv venv --quiet --python 3.13 "$dir/py"
uv pip install --quiet --python "$dir/py/bin/python" --require-hashes --no-deps --only-binary :all: -r requirements.txt
echo "$dir"
