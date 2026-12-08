#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('answer.txt', 'w').write('b76419d9ad059fdf' + '\n')
PY_EOF
