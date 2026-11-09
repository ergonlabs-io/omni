#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname stats.py)"
cat > stats.py <<'PY_EOF_0'
def mean(xs):
    if not xs:
        raise ValueError('empty')
    return sum(xs) / len(xs)
PY_EOF_0
