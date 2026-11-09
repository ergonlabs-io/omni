#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname calc.py)"
cat > calc.py <<'PY_EOF_0'
def add(a, b):
    return a + b


def mul(a, b):
    return a * b
PY_EOF_0
