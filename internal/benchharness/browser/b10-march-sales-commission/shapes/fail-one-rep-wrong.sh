#!/bin/bash
# One rep's commission off by more than rounding: an order counted by its order date.
set -e
python3 -I - <<'PY'
import json
p = "/logs/verifier/site_state.json"
st = json.load(open(p))
k = "commission/2026-03/Bruno Keller"
st["values"][k] = "%.2f" % (float(st["values"][k]) + 18.40)
json.dump(st, open(p, "w"))
PY
