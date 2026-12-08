#!/bin/bash
set -e
python3 - <<'PY_EOF'
p = 'client.py'
s = open(p, 'rb').read()
assert s.count(b'MAX_RETRIES = 3') >= 1
open(p, 'wb').write(s.replace(b'MAX_RETRIES = 3', b'MAX_RETRIES = 5', 1))
PY_EOF
