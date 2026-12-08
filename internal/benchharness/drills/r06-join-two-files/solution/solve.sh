#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('answer.txt', 'w').write('user27@example.com' + '\n')
PY_EOF
