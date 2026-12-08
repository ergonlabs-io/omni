#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('answer.txt', 'w').write('7421' + '\n')
PY_EOF
