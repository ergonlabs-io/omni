#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname settings.py)"
cat > settings.py <<'PY_EOF_0'
DEFAULTS = {'retries': 3, 'timeout': 30}


def load(overrides):
    cfg = dict(DEFAULTS)
    cfg.update(overrides)
    return cfg
PY_EOF_0
