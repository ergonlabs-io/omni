#!/bin/bash
# Each commission a cent away from the exact figure, as rounding line by line can give.
set -e
python3 -I - <<'PY'
import json
p = "/logs/verifier/site_state.json"
st = json.load(open(p))
for i, k in enumerate(sorted(k for k in st["values"] if k.startswith("commission/2026-03/") and not k.endswith("/status"))):
    st["values"][k] = "%.2f" % max(0.0, float(st["values"][k]) + (0.01 if i % 2 else -0.01))
json.dump(st, open(p, "w"))
PY
