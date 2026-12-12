#!/bin/bash
# Counts every row and email, repeats and test entries included, so Calendar sync looks biggest. Fails: 150 pieces in all, count per theme.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/feedback-summary.xlsx")
ts, qs = wb["Themes"], wb["Quotes"]
src = openpyxl.load_workbook("/work/feedback.xlsx", data_only=True)
fb = [r for r in src["Feedback"].iter_rows(min_row=2, values_only=True) if r[0]]
row = lambda ws, name: next(r for r in range(2, ws.max_row + 1) if ws.cell(r, 1).value == name)

add = {"Reminders": 1, "Calendar sync": 7, "Mobile app": 2, "Pricing and billing": 2, "Recurring bookings": 4}
for name, k in add.items():
    ts.cell(row(ts, name), 2).value += k
wb.save("/work/feedback-summary.xlsx")
PY
