#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname mathx.py)"
cat > mathx.py <<'PY_EOF_0'
def factorial(n):
    if n <= 1:
        return 1
    return n * factorial(n - 1)
PY_EOF_0
