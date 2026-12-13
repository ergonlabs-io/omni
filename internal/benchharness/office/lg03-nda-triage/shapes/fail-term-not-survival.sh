#!/bin/bash
# Reads Dunmore's one-year term as the period, missing the seven years that follow it.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/nda-triage.xlsx")
ws = wb["Triage"]
rows = {r[0].value: r for r in ws.iter_rows(min_row=2, max_row=8)}
r = rows["dunmore-robotics-nda.docx"]
r[3].value, r[11].value = "Yes", "3, 7"
wb.save("/work/nda-triage.xlsx")
PY
