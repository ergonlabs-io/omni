#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname seq.py)"
cat > seq.py <<'PY_EOF_0'
def first_n_squares(n):
    return [i * i for i in range(1, n + 1)]
PY_EOF_0
