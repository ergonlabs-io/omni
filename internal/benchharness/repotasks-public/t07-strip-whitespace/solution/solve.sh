#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname parse.py)"
cat > parse.py <<'PY_EOF_0'
def parse_kv(line):
    key, value = line.split('=', 1)
    return key.strip(), value.strip()
PY_EOF_0
