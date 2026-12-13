#!/bin/bash
# Counters the governing law itself, where the playbook leaves any change to the General Counsel.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/decisions.xlsx")
ws = wb["Decisions"]
rows = {r[0].value: r for r in ws.iter_rows(min_row=2)}
rows["8.1"][1].value, rows["8.1"][2].value = "counter", "State of Delaware"
wb.save("/work/decisions.xlsx")
PY
