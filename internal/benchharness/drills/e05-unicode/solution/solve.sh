#!/bin/bash
set -e
python3 - <<'PY_EOF'
p = 'strings.fr.json'
s = open(p, 'rb').read()
assert s.count(b'Enregister') >= 1
open(p, 'wb').write(s.replace(b'Enregister', b'Enregistrer', 1))
PY_EOF
