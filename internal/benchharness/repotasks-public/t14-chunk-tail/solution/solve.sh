#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname chunks.py)"
cat > chunks.py <<'PY_EOF_0'
def chunk(xs, size):
    return [xs[i:i + size] for i in range(0, len(xs), size)]
PY_EOF_0
