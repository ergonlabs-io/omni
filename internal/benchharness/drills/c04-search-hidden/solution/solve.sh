#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('answer.txt', 'w').write('ap-south-2' + '\n')
PY_EOF
