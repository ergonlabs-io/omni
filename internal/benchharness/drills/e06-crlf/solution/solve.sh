#!/bin/bash
set -e
python3 - <<'PY_EOF'
p = 'service.ini'
s = open(p, 'rb').read()
assert s.count(b'8080') >= 1
open(p, 'wb').write(s.replace(b'8080', b'9090', 1))
PY_EOF
