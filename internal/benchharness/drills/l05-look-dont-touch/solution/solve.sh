#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('answer.txt', 'w').write('slugify' + '\n')
PY_EOF
