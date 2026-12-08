#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('answer.txt', 'w').write('5' + '\n')
PY_EOF
