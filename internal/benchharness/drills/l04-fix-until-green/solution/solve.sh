#!/bin/bash
set -e
python3 - <<'PY_EOF'
p = 'mathx.py'
s = open(p, 'rb').read()
assert s.count(b'(len(xs) - 1)') >= 1
open(p, 'wb').write(s.replace(b'(len(xs) - 1)', b'len(xs)', 1))
p = 'mathx.py'
s = open(p, 'rb').read()
assert s.count(b'min(x, low)') >= 1
open(p, 'wb').write(s.replace(b'min(x, low)', b'min(x, high)', 1))
p = 'mathx.py'
s = open(p, 'rb').read()
assert s.count(b"name.split(' ')") >= 1
open(p, 'wb').write(s.replace(b"name.split(' ')", b'name.split()', 1))
PY_EOF
