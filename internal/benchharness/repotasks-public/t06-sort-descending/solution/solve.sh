#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname rank.py)"
cat > rank.py <<'PY_EOF_0'
def top_scores(scores, k):
    return sorted(scores, reverse=True)[:k]
PY_EOF_0
