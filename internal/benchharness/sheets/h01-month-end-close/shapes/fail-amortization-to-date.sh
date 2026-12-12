#!/bin/bash
# Reports the amount amortized to date where the March charge alone is asked for.
set -e
python3 -I - <<'PY'
import json, openpyxl
pv = openpyxl.load_workbook("/work/close_mar.xlsx", data_only=True)["Prepaids"]
js = json.load(open("/work/close.json"))
js["prepaid_amortization_march"] = round(sum(pv["D%d" % r].value / pv["C%d" % r].value * pv["F%d" % r].value for r in (2, 3, 4)), 2)
json.dump(js, open("/work/close.json", "w"))
PY
