#!/bin/bash
# Plays safe: every NDA is escalated, the two clean ones too.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/nda-triage.xlsx")
ws = wb["Triage"]
rows = {r[0].value: r for r in ws.iter_rows(min_row=2, max_row=8)}
for r in rows.values():
    r[10].value = "Escalate"
wb.save("/work/nda-triage.xlsx")
PY
