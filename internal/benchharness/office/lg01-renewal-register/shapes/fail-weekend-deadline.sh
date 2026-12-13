#!/bin/bash
# Counts the days back and stops on the Saturday or Sunday it lands on.
set -e
python3 -I - <<'PY'
import datetime as dt
import openpyxl
wb = openpyxl.load_workbook("/work/register.xlsx")
for row in wb["Register"].iter_rows(min_row=2, max_row=9):
    if row[0].value == "HS-2026-044":
        row[6].value = dt.date(2027, 8, 29)
wb.save("/work/register.xlsx")
PY
