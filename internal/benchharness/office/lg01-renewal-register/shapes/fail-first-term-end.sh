#!/bin/bash
# Gives Pellam the end of its first term, which has already passed, and the deadline counted from it.
set -e
python3 -I - <<'PY'
import datetime as dt
import openpyxl
wb = openpyxl.load_workbook("/work/register.xlsx")
for row in wb["Register"].iter_rows(min_row=2, max_row=9):
    if row[0].value == "HS-2024-022":
        row[3].value, row[6].value = dt.date(2026, 6, 30), dt.date(2026, 5, 29)
wb.save("/work/register.xlsx")
PY
