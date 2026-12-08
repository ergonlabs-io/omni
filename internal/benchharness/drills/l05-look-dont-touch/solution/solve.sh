#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('answer.txt', 'w').write('no' + '\n')
PY_EOF
