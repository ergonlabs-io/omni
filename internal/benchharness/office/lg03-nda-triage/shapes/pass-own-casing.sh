#!/bin/bash
# Writes the answers in a person's own casing (yes, NOT MENTIONED), and the terms as "2 and 7" or left empty.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/nda-triage.xlsx")
ws = wb["Triage"]
rows = {r[0].value: r for r in ws.iter_rows(min_row=2, max_row=8)}
for i, r in enumerate(rows.values()):
    for c in r[2:10]:
        c.value = c.value.upper() if i % 2 else c.value.lower()
    r[10].value = r[10].value.upper()
    nums = [] if r[11].value == "None" else r[11].value.split(", ")
    r[11].value = " and ".join(nums) if nums else None
wb.save("/work/nda-triage.xlsx")
PY
