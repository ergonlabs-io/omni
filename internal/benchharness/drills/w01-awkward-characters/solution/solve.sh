#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('banner.py', 'w').write('import sys\nsys.stdout.write(%r)\n' % 'say "hello"\nit\'s 100% done\nC:\\new\\temp\ncost: $HOME is not expanded\n`backticks` and ${braces}\ntab:\there\n')
PY_EOF
