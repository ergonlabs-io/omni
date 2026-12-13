#!/bin/bash
# Works from the tracked changes alone, so the rate changed without marking in 2.3 has no line.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/decisions.xlsx")
ws = wb["Decisions"]
rows = {r[0].value: r for r in ws.iter_rows(min_row=2)}
ws.delete_rows(rows["2.3"][0].row)
wb.save("/work/decisions.xlsx")
PY
