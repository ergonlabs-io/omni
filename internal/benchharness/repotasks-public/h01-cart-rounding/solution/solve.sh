#!/bin/bash
set -e
cd /app
mkdir -p "$(dirname shop/discounts.py)"
cat > shop/discounts.py <<'PY_EOF_0'
def percent_off(subtotal_cents, percent):
    return (subtotal_cents * percent + 50) // 100
PY_EOF_0
