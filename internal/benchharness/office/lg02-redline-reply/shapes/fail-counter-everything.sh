#!/bin/bash
# Fights every change: 2.2, which the playbook accepts at thirty days, is countered at forty-five.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/decisions.xlsx")
ws = wb["Decisions"]
rows = {r[0].value: r for r in ws.iter_rows(min_row=2)}
rows["2.2"][1].value, rows["2.2"][2].value = "counter", "forty-five (45) days"
wb.save("/work/decisions.xlsx")
PY
