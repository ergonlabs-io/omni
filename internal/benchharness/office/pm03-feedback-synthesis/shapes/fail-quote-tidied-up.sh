#!/bin/bash
# A quote reworded to read better: not what the customer wrote. Fails: quotes word for word.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/feedback-summary.xlsx")
ts, qs = wb["Themes"], wb["Quotes"]
src = openpyxl.load_workbook("/work/feedback.xlsx", data_only=True)
fb = [r for r in src["Feedback"].iter_rows(min_row=2, values_only=True) if r[0]]
row = lambda ws, name: next(r for r in range(2, ws.max_row + 1) if ws.cell(r, 1).value == name)

q = qs.cell(2, 4).value
qs.cell(2, 4).value = "Customers report that " + q[0].lower() + q[1:].replace(" our ", " their ").replace("my ", "their ")
assert qs.cell(2, 4).value != q
wb.save("/work/feedback-summary.xlsx")
PY
