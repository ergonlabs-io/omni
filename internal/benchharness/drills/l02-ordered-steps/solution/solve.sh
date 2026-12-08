#!/bin/bash
set -e
python3 - <<'PY_EOF'
import os
os.makedirs('build', exist_ok=True)
open('build/VERSION','w').write('3.4.10\n')
open('build/notes.txt','w').write('release 3.4.10\n')
open('HISTORY','a').write('3.4.10\n')
open('build/done','w').close()
PY_EOF
