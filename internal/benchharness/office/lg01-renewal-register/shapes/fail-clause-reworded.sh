#!/bin/bash
# Gives the notice clause in its own words: every fact right, but not the document's wording.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/register.xlsx")
for row in wb["Register"].iter_rows(min_row=2, max_row=9):
    if row[0].value == "HS-2026-031":
        row[8].value = ("The agreement renews automatically for one (1) year periods unless a party gives written notice "
                        "of non-renewal at least sixty (60) days before the current term ends.")
wb.save("/work/register.xlsx")
PY
