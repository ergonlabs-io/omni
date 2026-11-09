#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname headers.py)"
cat > headers.py <<'PY_EOF_0'
def get_header(headers, name):
    for k, v in headers.items():
        if k.lower() == name.lower():
            return v
    return None
PY_EOF_0
