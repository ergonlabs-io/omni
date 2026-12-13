#!/bin/bash
# Reads Northgate's agreement and not its amendment: three years, 90 days' notice, the old minimum, and
# the clause copied from the agreement.
set -e
python3 -I - <<'PY'
import datetime as dt
import docx, openpyxl
wb = openpyxl.load_workbook("/work/register.xlsx")
ws = wb["Register"]
old = next(p.text for p in docx.Document("/work/dataroom/northgate-supply-agreement.docx").paragraphs if "ninety (90)" in p.text)
for row in ws.iter_rows(min_row=2, max_row=9):
    if row[0].value == "HS-2025-014":
        row[3].value, row[5].value, row[6].value = dt.date(2028, 2, 29), "90 days", dt.date(2027, 12, 1)
        row[7].value, row[8].value, row[9].value = 120000, old[4:], "northgate-supply-agreement.docx"
wb.save("/work/register.xlsx")
PY
