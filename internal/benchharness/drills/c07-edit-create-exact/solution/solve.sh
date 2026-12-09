#!/bin/bash
set -e
python3 - <<'PY_EOF'
open('exact.txt', 'w').write('PATTERN = r"^\\d+\\s*\\"x\\"$"\n\tindented with a tab\ncost = "$5 `now` ${later}"\nunicode: café ✓\n')
PY_EOF
