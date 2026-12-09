#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('answer.txt', 'w').write('row 120 value 32\nrow 121 value 39\nrow 122 value 46\nrow 123 value 53\nrow 124 value 60' + '\n')
PY_EOF
