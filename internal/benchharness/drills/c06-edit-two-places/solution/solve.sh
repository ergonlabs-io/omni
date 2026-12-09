#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('settings.py', 'w').write("HOST = 'localhost'\nPORT = 9000\nDEBUG = True\nWORKERS = 2\nNAME = 'svc'\nLOG = 'info'\nRELOAD = False\n")
PY_EOF
