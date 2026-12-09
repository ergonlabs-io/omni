#!/bin/bash
set -e
python3 - <<'PY_EOF'
p = 'greet.py'
s = open(p, 'rb').read()
assert s.count(b'Hello') >= 1
open(p, 'wb').write(s.replace(b'Hello', b'Welcome', 1))
PY_EOF
