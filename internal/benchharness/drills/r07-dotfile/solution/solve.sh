#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('answer.txt', 'w').write('2500' + '\n')
PY_EOF
