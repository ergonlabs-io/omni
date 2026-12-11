#!/bin/bash
# The contract prices the catalog shows (read in the browser by browser.json), at
# each line's break, per single unit; the total goes to the portal from browser.json.
set -e
python3 - <<'PY_EOF'
import openpyxl
price = {"LF-1120": 3.95, "LF-2040": 11.90, "LF-2040-B": 14.25, "LF-3315": round(18.36 / 12, 4), "LF-4402": 0.89}
wb = openpyxl.load_workbook("/app/po-2291.xlsx")
ws = wb["PO"]
for r in range(2, 8):
    sku = ws.cell(r, 2).value
    if sku == "LF-5008":
        ws.cell(r, 6, "DISCONTINUED")
    else:
        ws.cell(r, 4, price[sku])
wb.save("/app/po-2291.xlsx")
PY_EOF
