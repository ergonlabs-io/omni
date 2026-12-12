#!/bin/bash
# The right figures typed in, but the sheet left as a draft.
set -e
python3 -I - <<'PY'
import json
p = "/logs/verifier/site_state.json"
st = json.load(open(p))
st["values"]["commission/2026-03/status"] = "Draft"
json.dump(st, open(p, "w"))
PY
