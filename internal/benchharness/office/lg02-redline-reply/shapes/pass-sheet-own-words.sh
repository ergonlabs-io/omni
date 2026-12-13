#!/bin/bash
# Fills the sheet the way a person might: "Clause 4.1", "Counter" or "Accepted", figures as digits, and a note beside the lines that need none.
set -e
python3 -I - <<'PY'
import openpyxl
wb = openpyxl.load_workbook("/work/decisions.xlsx")
ws = wb["Decisions"]
rows = {r[0].value: r for r in ws.iter_rows(min_row=2)}
say = {"accept": "Accepted", "counter": "Counter", "escalate": "ESCALATE"}
digits = {"twelve (12) months": "12 months", "sixty (60) days": "60 days", "8%": "8 per cent", "4% a year": "back to 4%"}
for clause, r in rows.items():
    r[0].value = "Clause " + clause
    r[2].value = digits.get(r[2].value, "within the playbook" if r[1].value == "accept" else "for the GC")
    r[1].value = say[r[1].value]
wb.save("/work/decisions.xlsx")
PY
