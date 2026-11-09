#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname validate.py)"
cat > validate.py <<'PY_EOF_0'
import re

_EMAIL = re.compile(r'[a-z]+@[a-z]+\.[a-z]+')


def is_email(s):
    return _EMAIL.fullmatch(s) is not None
PY_EOF_0
