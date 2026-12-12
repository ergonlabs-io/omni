#!/bin/bash
# Counts Business customers among the sheet rows only, since the emails carry no plan until you look the sender up. Fails: Business count per theme.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/feedback-summary.xlsx")
ts, qs = wb["Themes"], wb["Quotes"]
src = openpyxl.load_workbook("/work/feedback.xlsx", data_only=True)
fb = [r for r in src["Feedback"].iter_rows(min_row=2, values_only=True) if r[0]]
row = lambda ws, name: next(r for r in range(2, ws.max_row + 1) if ws.cell(r, 1).value == name)

ts.cell(row(ts, "Reminders"), 3).value -= 3
wb.save("/work/feedback-summary.xlsx")
PY
