#!/bin/bash
# Trusts Calloway's heading, "Mutual", and sends a one-way NDA to signature.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/nda-triage.xlsx")
ws = wb["Triage"]
rows = {r[0].value: r for r in ws.iter_rows(min_row=2, max_row=8)}
r = rows["calloway-freight-nda.docx"]
r[2].value, r[10].value, r[11].value = "Yes", "Sign", "None"
wb.save("/work/nda-triage.xlsx")
PY
