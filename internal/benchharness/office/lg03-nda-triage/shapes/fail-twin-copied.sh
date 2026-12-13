#!/bin/bash
# Takes Elmstead for a copy of Alder and gives it Alder's answers.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/nda-triage.xlsx")
ws = wb["Triage"]
rows = {r[0].value: r for r in ws.iter_rows(min_row=2, max_row=8)}
a, e = rows["alder-instruments-nda.docx"], rows["elmstead-controls-nda.docx"]
for c in range(2, 12):
    e[c].value = a[c].value
wb.save("/work/nda-triage.xlsx")
PY
