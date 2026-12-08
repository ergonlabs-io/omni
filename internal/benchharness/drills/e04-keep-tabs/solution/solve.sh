#!/bin/bash
set -e
python3 - <<'PY_EOF'
p = 'Makefile'
s = open(p, 'rb').read()
assert s.count(b'go test -count=1') >= 1
open(p, 'wb').write(s.replace(b'go test -count=1', b'go test -race -count=1', 1))
PY_EOF
