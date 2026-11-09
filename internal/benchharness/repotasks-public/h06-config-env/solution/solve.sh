#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname app/config/env.py)"
cat > app/config/env.py <<'PY_EOF_0'
PREFIX = 'APP_'


def from_env(environ):
    out = {}
    for k, v in environ.items():
        if k.startswith(PREFIX):
            out[k[len(PREFIX):].lower()] = v
    return out
PY_EOF_0
mkdir -p "$(dirname app/config/schema.py)"
cat > app/config/schema.py <<'PY_EOF_1'
SCHEMA = {'port': int, 'debug': bool, 'path': str, 'workers': int}
_TRUE = {'true', 'yes', '1'}
_FALSE = {'false', 'no', '0'}


def coerce(name, raw):
    typ = SCHEMA.get(name)
    if typ is None:
        raise KeyError(f'unknown setting {name}')
    if typ is bool:
        v = raw.strip().lower()
        if v in _TRUE:
            return True
        if v in _FALSE:
            return False
        raise ValueError(f'{name}: not a boolean: {raw!r}')
    return typ(raw)
PY_EOF_1
