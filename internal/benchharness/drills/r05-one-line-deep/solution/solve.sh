#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('answer.txt', 'w').write('record 1742: e85cdd30a33c8fbee53826f3' + '\n')
PY_EOF
