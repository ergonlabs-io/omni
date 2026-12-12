#!/bin/bash
# Lists the fixed cells as a spreadsheet writes them: quoted sheet, absolute cell.
set -e
python3 -I - <<'PY'
import json
js = json.load(open("/work/close.json"))
js["prepaid_cells_fixed"] = ["'Prepaids'!$" + c.split("!")[1][0] + "$" + c.split("!")[1][1:] for c in js["prepaid_cells_fixed"]]
json.dump(js, open("/work/close.json", "w"))
PY
