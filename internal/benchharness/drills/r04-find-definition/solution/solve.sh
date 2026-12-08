#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('answer.txt', 'w').write('shop/pricing/rules.py' + '\n')
PY_EOF
