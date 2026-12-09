#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('answer.txt', 'w').write('conf/beta.yaml\nconf/delta.yaml' + '\n')
PY_EOF
