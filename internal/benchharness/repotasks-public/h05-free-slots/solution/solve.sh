#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname schedule/intervals.py)"
cat > schedule/intervals.py <<'PY_EOF_0'
def merge(intervals):
    out = []
    for s, e in sorted(intervals):
        if out and s <= out[-1][1]:
            out[-1] = (out[-1][0], max(out[-1][1], e))
        else:
            out.append((s, e))
    return out
PY_EOF_0
