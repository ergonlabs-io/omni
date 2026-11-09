#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname bag.py)"
cat > bag.py <<'PY_EOF_0'
def add_item(item, items=None):
    if items is None:
        items = []
    items.append(item)
    return items
PY_EOF_0
