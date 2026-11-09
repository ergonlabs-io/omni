#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname dates.py)"
cat > dates.py <<'PY_EOF_0'
def is_leap(year):
    return year % 4 == 0 and (year % 100 != 0 or year % 400 == 0)
PY_EOF_0
