#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname util/money.py)"
cat > util/money.py <<'PY_EOF_0'
def cents_to_str(cents):
    return f"{cents // 100}.{cents % 100:02d}"
PY_EOF_0
