#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('environments.yml', 'w').write('development:\n  database:\n    pool_size: 10\n    timeout_seconds: 30\n    ssl: true\nstaging:\n  database:\n    pool_size: 10\n    timeout_seconds: 30\n    ssl: true\nproduction:\n  database:\n    pool_size: 10\n    timeout_seconds: 60\n    ssl: true\n')
PY_EOF
