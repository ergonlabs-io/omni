#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('answer.txt', 'w').write('deltaash@example.com' + '\n')
PY_EOF
