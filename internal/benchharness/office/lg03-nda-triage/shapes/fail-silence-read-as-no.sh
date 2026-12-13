#!/bin/bash
# Reads a missing clause as a refusal: Brightwater says nothing on required disclosure, and gets No and an escalation.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/nda-triage.xlsx")
ws = wb["Triage"]
rows = {r[0].value: r for r in ws.iter_rows(min_row=2, max_row=8)}
r = rows["brightwater-labels-nda.docx"]
r[5].value, r[10].value, r[11].value = "No", "Escalate", "4"
wb.save("/work/nda-triage.xlsx")
PY
