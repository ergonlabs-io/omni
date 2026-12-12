#!/bin/bash
# Files a comment under the theme whose word it happens to use: not about the price, the app crashes, quoted under Pricing and billing. Fails: quotes under the theme it is about.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/feedback-summary.xlsx")
ts, qs = wb["Themes"], wb["Quotes"]
src = openpyxl.load_workbook("/work/feedback.xlsx", data_only=True)
fb = [r for r in src["Feedback"].iter_rows(min_row=2, values_only=True) if r[0]]
row = lambda ws, name: next(r for r in range(2, ws.max_row + 1) if ws.cell(r, 1).value == name)

t = next(r for r in fb if str(r[4]).startswith("This is not about the price"))
r = row(qs, "Pricing and billing")
qs.cell(r, 2).value, qs.cell(r, 3).value, qs.cell(r, 4).value = t[0], t[3], t[4]
wb.save("/work/feedback-summary.xlsx")
PY
